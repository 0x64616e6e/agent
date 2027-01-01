/*
 * shell: a window that runs rc and is pleasant to type in.
 *	shell [command arg ...]
 * rc is 9front's own, unchanged. This program is only the window: it
 * serves the files rio would (/dev/cons and so on), so what runs inside
 * can't tell the difference. A program that wants the mouse gets the
 * whole window until it's done.
 *
 * The text is one array of runes. Up to qo it's what was printed and what
 * was sent; from qo on it's what is being typed.
 *
 * Copyright (c) 2026 0x64616e6e <daniel@este.systems>. MIT license.
 */
#include <u.h>
#include <libc.h>
#include <ctype.h>
#include <bio.h>
#include <draw.h>
#include <thread.h>
#include <cursor.h>
#include <mouse.h>
#include <keyboard.h>
#include <fcall.h>
#include <9p.h>

typedef struct Msg Msg;
typedef struct Aux Aux;
typedef struct Names Names;
typedef struct Reply Reply;

/* from the file server to the main thread */
struct Msg { Req *r; Fid *closed; Msg *next; };
/* an open file: text to read, or the start of a character still to come */
struct Aux { char *s; long n; char part[UTFmax]; int npart; };
struct Names { char **s; int n; };
struct Reply { Req *r; char *err; };

enum {
	Pad = 6,
	Maxtext = 2<<20,	/* runes kept; the oldest go first */
	Cutback = Maxtext/8,
	Maxhist = 2000,
	Stack = 32*1024,
	Cout = 0, Cerr, Ctyped, Cnote, Ncolor,
	Eof = 0x04,
	Wheel = 3,
};
#define CTL(c) ((c)-'@')

Rune *t;		/* the text */
uchar *tc;		/* the color of each rune */
int nt, at;
int qo;			/* where output goes, and what's typed begins */
int p, a;		/* cursor, and the selection's other end */
int top;		/* first row shown */
int follow = 1;		/* stay at the end */

Image *back, *white, *black, *hilite, *grey, *color[Ncolor];
Rectangle body;
int nrow, tabw, lh;
Mousectl *mc;
Channel *kbdc, *wake, *pidc, *replies;
int shiftdown, ctldown;

QLock mlock;
Msg *mhead, **mtail = &mhead;

File *fcons, *ferr, *fctl, *fmouse, *fkbd, *ftext, *fwdir;
Req *creads, *mreads, *kreads;	/* waiting for something to read */
char *sent;		/* typed and not read yet */
int nsent;
int raw;		/* keys go straight to the program */
Fid *rawfid, *mousefid, *kbdfid;	/* who has them */
Mouse mq[64];
int nmq, resized;
char *kq[64];
int nkq;

char wdir[1024];
char *home;
int wdirfd = -1;
int rcpid;

char **hist;
int nhist, hpos;	/* hpos: the line shown, nhist if none is */
Rune *hkeep;		/* what was typed before looking back */
int nhkeep;
int histfd = -1;

void*
emalloc(ulong n)
{
	void *v;

	if((v = mallocz(n, 1)) == nil)
		sysfatal("out of memory");
	return v;
}

void*
erealloc(void *v, ulong n)
{
	if((v = realloc(v, n)) == nil && n != 0)
		sysfatal("out of memory");
	return v;
}

char*
estrdup(char *s)
{
	return strcpy(emalloc(strlen(s)+1), s);
}

/* the window went, or was asked to: so does what runs in it, and all of us */
void
leave(void)
{
	if(rcpid > 0)
		postnote(PNGROUP, rcpid, "hangup");
	threadexitsall(nil);
}

int
onnote(void*, char *s)
{
	if(strncmp(s, "sys: write on closed pipe", 25) == 0)
		return 1;
	if(strcmp(s, "interrupt") == 0)
		return 1;
	leave();
	return 0;
}

/*
 * rows
 */
int
isword(Rune r)
{
	return r == '_' || isalpharune(r) || (r >= '0' && r <= '9');
}

int
cw(Rune r)
{
	static uchar w[65536];
	int n;

	if(r == '\r')
		return 0;
	if(r < nelem(w) && w[r] != 0)
		return w[r]-1;
	n = runestringnwidth(font, &r, 1);
	if(r < nelem(w) && n < 255)
		w[r] = n+1;
	return n;
}

int
adv(int x, Rune r)
{
	return r == '\t' ? tabw - x%tabw : cw(r);
}

/* where the row after the one at s starts */
int
nextrow(int s)
{
	int i, x, w;

	x = 0;
	for(i = s; i < nt; i++){
		if(t[i] == '\n')
			return i+1;
		w = adv(x, t[i]);
		if(x+w > Dx(body) && i > s)
			return i;
		x += w;
	}
	return nt;
}

int
last(int s, int n)
{
	return n >= nt && (n == s || t[n-1] != '\n');
}

int
rowof(int q)
{
	int s, n;

	for(s = q; s > 0 && t[s-1] != '\n'; s--)
		;
	for(;;){
		n = nextrow(s);
		if(n > q || last(s, n))
			return s;
		s = n;
	}
}

int
prevrow(int s)
{
	return s == 0 ? 0 : rowof(s-1);
}

int
rowend(int s)
{
	int n;

	n = nextrow(s);
	if(last(s, n))
		return nt;
	return n-1;
}

int
xof(int s, int q)
{
	int x;

	for(x = 0; s < q; s++)
		x += adv(x, t[s]);
	return x;
}

int
posat(int s, int px)
{
	int e, x, w;

	e = rowend(s);
	for(x = 0; s < e; s++){
		w = adv(x, t[s]);
		if(x + w/2 >= px)
			break;
		x += w;
	}
	return s;
}

/* the first row when the last one is at the bottom */
int
endtop(void)
{
	int s, i;

	s = rowof(nt);
	for(i = 1; i < nrow && s > 0; i++)
		s = prevrow(s);
	return s;
}

void
scroll(int n)
{
	int e;

	for(; n < 0; n++)
		top = prevrow(top);
	for(; n > 0; n--)
		top = nextrow(top);
	e = endtop();
	if(top >= e)
		top = e;
	follow = top == e;
}

/* keep the cursor in sight */
void
show(void)
{
	int s, i;

	if(p >= qo){
		follow = 1;
		return;
	}
	follow = 0;
	top = rowof(top);
	s = rowof(p);
	if(s < top){
		top = s;
		return;
	}
	for(i = 1; i < nrow && s > 0; i++)
		s = prevrow(s);
	if(top < s)
		top = s;
}

/*
 * changing the text
 */
void
del(int q0, int q1)
{
	int *m[] = { &p, &a, &qo, &top }, i, n;

	n = q1-q0;
	if(n <= 0)
		return;
	memmove(t+q0, t+q1, (nt-q1)*sizeof(Rune));
	memmove(tc+q0, tc+q1, nt-q1);
	nt -= n;
	for(i = 0; i < nelem(m); i++)
		if(*m[i] >= q1)
			*m[i] -= n;
		else if(*m[i] > q0)
			*m[i] = q0;
}

/* put runes at q; what was at q, and any mark there, comes after them */
void
ins(int q, Rune *r, int n, int c)
{
	int *m[] = { &p, &a, &qo, &top }, i, sel;

	if(n <= 0)
		return;
	if(nt+n > at){
		at = nt+n + 4096 + nt/4;
		t = erealloc(t, at*sizeof(Rune));
		tc = erealloc(tc, at);
	}
	memmove(t+q+n, t+q, (nt-q)*sizeof(Rune));
	memmove(tc+q+n, tc+q, nt-q);
	memmove(t+q, r, n*sizeof(Rune));
	memset(tc+q, c, n);
	nt += n;
	sel = p != a;
	for(i = 0; i < nelem(m); i++)
		if(*m[i] > q || (*m[i] == q && m[i] != &top && !(sel && i < 2)))
			*m[i] += n;
}

/* typed text goes at the cursor, in place of the selection */
void
type(Rune *r, int n)
{
	int lo, hi, q, o;

	lo = p < a ? p : a;
	hi = p < a ? a : p;
	if(lo < qo)
		p = a = nt;	/* what was printed can't be changed */
	else if(hi > lo){
		del(lo, hi);
		p = a = lo;
	}
	q = p;
	o = qo;
	ins(q, r, n, Ctyped);
	qo = o;
	p = a = q+n;
	follow = 1;
}

void
output(Rune *r, int n, int c)
{
	int i, k, sel;

	for(i = 0; i < n; i = k){
		if(r[i] == '\b'){
			if(qo > 0 && t[qo-1] != '\n')
				del(qo-1, qo);
			k = i+1;
			continue;
		}
		for(k = i; k < n && r[k] != '\b'; k++)
			;
		sel = p != a;
		ins(qo, r+i, k-i, c);
		if(sel && (p < a ? p : a) >= qo-(k-i)){
			/* a selection in what's being typed moves along */
			p += p == qo-(k-i) ? k-i : 0;
			a += a == qo-(k-i) ? k-i : 0;
		}
	}
	if(nt > Maxtext){
		for(i = nt-Maxtext+Cutback; i < qo && t[i-1] != '\n'; i++)
			;
		del(0, i < qo ? i : qo);
	}
}

void
note(char *s)
{
	Rune *r;
	int n, q;

	/* above the line being typed, which begins with rc's prompt */
	for(q = qo; q > 0 && t[q-1] != '\n'; q--)
		;
	r = emalloc((strlen(s)+1)*sizeof(Rune));
	for(n = 0; *s; n++)
		s += chartorune(&r[n], s);
	ins(q, r, n, Cnote);
	free(r);
}

/*
 * the clipboard is /dev/snarf
 */
void
copy(void)
{
	Biobuf *b;
	int i, lo, hi;

	lo = p < a ? p : a;
	hi = p < a ? a : p;
	if(lo == hi || (b = Bopen("/dev/snarf", OWRITE)) == nil)
		return;
	for(i = lo; i < hi; i++)
		Bputrune(b, t[i]);
	Bterm(b);
}

Rune*
readrunes(char *f, int *np)
{
	Biobuf *b;
	Rune *r;
	long c;
	int n;

	*np = 0;
	if((b = Bopen(f, OREAD)) == nil)
		return nil;
	r = nil;
	for(n = 0; n < Maxtext/2 && (c = Bgetrune(b)) >= 0;){
		if(c == 0 || c == '\r')
			continue;
		if(n%1024 == 0)
			r = erealloc(r, (n+1024)*sizeof(Rune));
		r[n++] = c;
	}
	Bterm(b);
	*np = n;
	return r;
}

/*
 * what's sent, to whatever reads /dev/cons
 */
void
sendbytes(char *s, int n)
{
	sent = erealloc(sent, nsent+n+1);
	memmove(sent+nsent, s, n);
	nsent += n;
}

void
interrupt(void)
{
	nsent = 0;
	qo = p = a = nt;
	follow = 1;
	if(rcpid > 0)
		postnote(PNGROUP, rcpid, "interrupt");
}

/* rc is waiting for a program, so what's typed isn't a command */
int
running(void)
{
	char b[128], f[64];
	int fd, n;

	snprint(f, sizeof f, "/proc/%d/status", rcpid);
	if((fd = open(f, OREAD)) < 0)
		return 0;
	n = read(fd, b, sizeof b-1);
	close(fd);
	if(n < 0)
		return 0;
	b[n] = 0;
	return strstr(b, "Await") != nil;
}

void
addhist(char *s)
{
	hist = erealloc(hist, (nhist+1)*sizeof(char*));
	hist[nhist++] = estrdup(s);
}

void
readhist(void)
{
	Biobuf *b;
	char *s, *f;
	int i;

	if(home == nil)
		return;
	f = smprint("%s/lib/shell.history", home);
	if((b = Bopen(f, OREAD)) != nil){
		while((s = Brdstr(b, '\n', 1)) != nil){
			if(*s != 0)
				addhist(s);
			free(s);
		}
		Bterm(b);
	}
	if(nhist > Maxhist && (b = Bopen(f, OWRITE)) != nil){
		for(i = nhist-Maxhist/2; i < nhist; i++)
			Bprint(b, "%s\n", hist[i]);
		Bterm(b);
	}
	if((histfd = open(f, OWRITE|OCEXEC)) < 0)
		histfd = create(f, OWRITE|OCEXEC, DMAPPEND|0600);
	hpos = nhist;
	free(f);
}

void
sendline(void)
{
	char *s, *l, *e;
	int n, cmd;
	Rune nl;

	p = a = nt;
	nl = '\n';
	type(&nl, 1);
	cmd = !running();
	s = smprint("%.*S", nt-qo, t+qo);
	if(s == nil)
		return;
	n = strlen(s);
	sendbytes(s, n);
	/* a line that starts with a space is not remembered */
	if(cmd)
		for(l = s; (e = strchr(l, '\n')) != nil; l = e+1){
			*e = 0;
			if(*l == 0 || *l == ' ' || (nhist > 0 && strcmp(hist[nhist-1], l) == 0))
				continue;
			addhist(l);
			if(histfd >= 0){
				seek(histfd, 0, 2);
				fprint(histfd, "%s\n", l);
			}
		}
	free(s);
	hpos = nhist;
	qo = p = a = nt;
	follow = 1;
}

void
setline(Rune *r, int n)
{
	del(qo, nt);
	p = a = nt;
	type(r, n);
}

/* d: -1 for the line before, 1 for the one after */
void
lookback(int d)
{
	char *k;
	Rune *r;
	int i, n;

	if(hpos > nhist)
		hpos = nhist;
	if(hpos == nhist){
		if(d > 0)
			return;
		free(hkeep);
		nhkeep = nt-qo;
		hkeep = emalloc((nhkeep+1)*sizeof(Rune));
		memmove(hkeep, t+qo, nhkeep*sizeof(Rune));
	}
	k = smprint("%.*S", nhkeep, hkeep);
	for(i = hpos+d; i >= 0 && i < nhist; i += d)
		if(strncmp(hist[i], k, strlen(k)) == 0
		&& (hpos == nhist || strcmp(hist[i], hist[hpos]) != 0))
			break;
	free(k);
	if(i < 0)
		return;
	if(i >= nhist){
		hpos = nhist;
		setline(hkeep, nhkeep);
		return;
	}
	hpos = i;
	r = runesmprint("%s", hist[i]);
	for(n = 0; r[n] != 0; n++)
		;
	setline(r, n);
	free(r);
}

/*
 * completion
 */
char *builtins[] = {
	"builtin", "cd", "eval", "exec", "exit", "finit", "flag", "rfork",
	"shift", "wait", "whatis", "for", "if", "switch", "while", nil
};

int
namecmp(void *x, void *y)
{
	return strcmp(*(char**)x, *(char**)y);
}

void
addname(Names *l, char *s, char *end)
{
	int i, n;

	n = strlen(s);
	for(i = 0; i < l->n; i++)
		if(strncmp(l->s[i], s, n) == 0 && strcmp(l->s[i]+n, end) == 0)
			return;
	l->s = erealloc(l->s, (l->n+1)*sizeof(char*));
	l->s[l->n++] = smprint("%s%s", s, end);
}

/* the names in a folder that start with s */
void
look(Names *l, char *d, char *s, int programs)
{
	Dir *e;
	int fd, i, n, k;

	if((fd = open(d, OREAD)) < 0)
		return;
	k = strlen(s);
	while((n = dirread(fd, &e)) > 0){
		for(i = 0; i < n; i++){
			if(strncmp(e[i].name, s, k) != 0)
				continue;
			if(programs && !(e[i].mode & (DMDIR|0111)))
				continue;
			addname(l, e[i].name, e[i].mode & DMDIR ? "/" : " ");
		}
		free(e);
	}
	close(fd);
}

int
special(char *s)
{
	return *s == 0 || strpbrk(s, " \t#;&|^$=`'{}()<>*?[]\\") != nil;
}

/* names in columns */
void
list(Names *l)
{
	Fmt f;
	int i, w, m, cols, rows, r, c, x;
	char *s;

	m = 0;
	for(i = 0; i < l->n; i++)
		if((w = stringwidth(font, l->s[i])) > m)
			m = w;
	m = (m/tabw+1)*tabw;
	cols = Dx(body)/m;
	if(cols < 1)
		cols = 1;
	rows = (l->n+cols-1)/cols;
	fmtstrinit(&f);
	for(r = 0; r < rows; r++){
		if(r == nrow*2){
			fmtprint(&f, "… %d names\n", l->n);
			break;
		}
		for(c = 0; c < cols && (i = c*rows+r) < l->n; c++){
			fmtprint(&f, "%s", l->s[i]);
			if((c+1)*rows+r < l->n)
				for(x = stringwidth(font, l->s[i]); x < m; x = (x/tabw+1)*tabw)
					fmtprint(&f, "\t");
		}
		fmtprint(&f, "\n");
	}
	s = fmtstrflush(&f);
	note(s);
	free(s);
}

void
complete1(void)
{
	Names l;
	char *w, *sl, *file, *d, *nw, *q, *s;
	int i, n, ws, inq, cmd, quoted;
	Rune *r, prev;

	if(p != a || p < qo)
		p = a = nt;
	/* the word before the cursor, and what's before that */
	inq = 0;
	ws = qo;
	quoted = 0;
	prev = 0;
	for(i = qo; i < p; i++){
		if(t[i] == '\''){
			inq = !inq;
			quoted = 1;
		}else if(!inq && utfrune(" \t\n;|&{}()<>=`", t[i]) != nil){
			if(ws < i)
				prev = 'x';
			if(t[i] != ' ' && t[i] != '\t')
				prev = t[i];
			ws = i+1;
			quoted = 0;
		}
	}
	cmd = prev == 0 || utfrune("\n;|&{`", prev) != nil;
	w = emalloc((p-ws)*UTFmax+2);
	n = 0;
	for(i = ws; i < p; i++)
		if(t[i] != '\'' || (i > ws+1 && t[i-1] == '\'' && i+1 < p))
			n += runetochar(w+n, &t[i]);
	w[n] = 0;
	if(!quoted && home != nil && strncmp(w, "~/", 2) == 0){
		s = smprint("%s%s", home, w+1);
		free(w);
		w = s;
	}
	if(!quoted && home != nil && strncmp(w, "$home/", 6) == 0){
		s = smprint("%s%s", home, w+5);
		free(w);
		w = s;
	}
	if(!quoted && strpbrk(w, "$*?[^") != nil){
		free(w);
		return;
	}

	sl = strrchr(w, '/');
	file = sl != nil ? sl+1 : w;
	n = file-w;
	memset(&l, 0, sizeof l);
	if(cmd && w[0] != '/' && w[0] != '.'){
		d = smprint("/bin/%.*s", n, w);
		look(&l, d, file, 1);
		free(d);
		if(n == 0)
			for(i = 0; builtins[i] != nil; i++)
				if(strncmp(builtins[i], file, strlen(file)) == 0)
					addname(&l, builtins[i], " ");
	}
	if(!cmd || w[0] == '/' || w[0] == '.' || n > 0 || l.n == 0){
		d = w[0] == '/' ? smprint("%.*s", n, w) : smprint("%s/%.*s", wdir, n, w);
		look(&l, d, file, 0);
		free(d);
	}
	if(l.n == 0){
		free(w);
		return;
	}
	qsort(l.s, l.n, sizeof(char*), namecmp);

	/* as much as they have in common */
	nw = estrdup(l.s[0]);
	for(i = 1; i < l.n; i++){
		for(q = nw, s = l.s[i]; *q && *q == *s; q++, s++)
			;
		*q = 0;
	}
	while(*nw != 0 && fullrune(nw, strlen(nw)) == 0)
		nw[strlen(nw)-1] = 0;
	n = strlen(nw);
	if(l.n > 1 && n <= strlen(file))
		list(&l);
	else{
		int end;

		end = l.n == 1 ? nw[n-1] : 0;
		if(end == ' ')
			nw[n-1] = 0;
		s = smprint("%.*s%s", (int)(file-w), w, nw);
		if(special(s) || quoted){
			q = smprint("%q", s);
			if(q[0] != '\''){
				free(q);
				q = smprint("'%s'", s);
			}
			/* more is to come: leave the quote open */
			if(end != ' ')
				q[strlen(q)-1] = 0;
			free(s);
			s = q;
		}
		q = smprint("%s%s", s, end == ' ' ? " " : "");
		free(s);
		r = runesmprint("%s", q);
		for(n = 0; r[n] != 0; n++)
			;
		a = ws;
		type(r, n);
		free(r);
		free(q);
	}
	for(i = 0; i < l.n; i++)
		free(l.s[i]);
	free(l.s);
	free(nw);
	free(w);
}

/*
 * keys
 */
void
move(int q, int extend)
{
	p = q;
	if(!extend)
		a = p;
	show();
}

int
wordleft(int q, int lo)
{
	while(q > lo && !isword(t[q-1]))
		q--;
	while(q > lo && isword(t[q-1]))
		q--;
	return q;
}

int
wordright(int q)
{
	while(q < nt && !isword(t[q]))
		q++;
	while(q < nt && isword(t[q]))
		q++;
	return q;
}

void
key(Rune k, int shift, int ctl)
{
	char b[UTFmax+1];
	Rune *r;
	int n, s, lo, hi;

	if(k >= Kscrolloneup && k <= Kscrollonedown && mousefid == nil){
		scroll(k == Kscrolloneup ? -Wheel : Wheel);
		return;
	}
	if(raw){
		if(mousefid == nil && (k == CTL('C') || k == Kdel)){
			interrupt();
			return;
		}
		n = runetochar(b, &k);
		sendbytes(b, n);
		return;
	}
	if(k == '\r')
		k = '\n';
	lo = p < a ? p : a;
	hi = p < a ? a : p;
	switch(k){
	case CTL('C'):
		if(p != a){
			copy();
			a = p;
		}else
			interrupt();
		return;
	case CTL('X'):
		copy();
		if(p != a && lo >= qo)
			type(nil, 0);
		return;
	case CTL('V'):
		if((r = readrunes("/dev/snarf", &n)) != nil){
			/* a line that came with its end waits for Enter all the same */
			if(n > 0 && r[n-1] == '\n')
				n--;
			type(r, n);
			free(r);
		}
		return;
	case CTL('D'):
		if(nt == qo || running()){
			b[0] = Eof;
			if(nt > qo){
				char *u;

				u = smprint("%.*S", nt-qo, t+qo);
				sendbytes(u, strlen(u));
				free(u);
				qo = p = a = nt;
			}
			sendbytes(b, 1);
		}
		return;
	case CTL('L'):
		for(s = qo; s > 0 && t[s-1] != '\n'; s--)
			;
		del(0, s);
		follow = 1;
		return;
	case CTL('U'):
		if(p < qo)
			p = nt;
		a = qo;
		type(nil, 0);
		return;
	case CTL('W'):
		if(p < qo)
			p = nt;
		for(n = p; n > qo && (t[n-1] == ' ' || t[n-1] == '/'); n--)
			;
		while(n > qo && t[n-1] != ' ' && t[n-1] != '/')
			n--;
		a = n;
		type(nil, 0);
		return;
	case '\t':
	case CTL('F'):
	case Kins:
		complete1();
		return;
	case '\n':
		sendline();
		return;
	case Kesc:
		move(nt, 0);
		return;
	case Kup:
	case Kdown:
		if(shift){
			s = rowof(p);
			n = xof(s, p);
			if(k == Kup)
				s = prevrow(s);
			else if(!last(s, nextrow(s)))
				s = nextrow(s);
			move(posat(s, n), 1);
		}else
			lookback(k == Kup ? -1 : 1);
		return;
	case Kpgup:
		scroll(-(nrow-1));
		return;
	case Kpgdown:
		scroll(nrow-1);
		return;
	case Kleft:
		if(p != a && !shift)
			move(lo, 0);
		else if(ctl)
			move(wordleft(p, !shift && p >= qo ? qo : 0), shift);
		else
			move(p > 0 && (shift || p != qo) ? p-1 : p, shift);
		return;
	case Kright:
		if(p != a && !shift)
			move(hi, 0);
		else if(ctl)
			move(wordright(p), shift);
		else
			move(p < nt ? p+1 : nt, shift);
		return;
	case Khome:
		if(ctl){
			top = 0;
			follow = 0;
			scroll(0);
			return;
		}
		/* fall through */
	case CTL('A'):
		move(p >= qo ? qo : rowof(p), shift);
		return;
	case Kend:
	case CTL('E'):
		move(ctl && k == Kend || p >= qo ? nt : rowend(rowof(p)), shift);
		return;
	case Kbs:
		if(p == a){
			if(p == qo)
				return;
			if(p > qo)
				a = p-1;
		}
		type(nil, 0);
		return;
	case Kdel:
		/* Plan 9's key for stopping a program, when there's nothing to delete */
		if(p == a){
			if(p < qo || p == nt){
				interrupt();
				return;
			}
			a = p+1;
		}
		type(nil, 0);
		return;
	}
	if(k < ' ' || (k >= KF && k < 0xF900))
		return;
	hpos = nhist;
	type(&k, 1);
}

void
keymsg(char *s)
{
	Rune r;

	switch(*s){
	case 'k':
	case 'K':
		shiftdown = utfrune(s+1, Kshift) != nil;
		ctldown = utfrune(s+1, Kctl) != nil;
		break;
	}
	if(kbdfid != nil){
		if(nkq < nelem(kq))
			kq[nkq++] = estrdup(s);
		return;
	}
	if(*s == 'c'){
		chartorune(&r, s+1);
		if(ctldown && r < Runeself && isalpha(r))
			r = CTL(toupper(r));
		if(r != 0)
			key(r, shiftdown, ctldown);
	}
}

/*
 * the files programs see in /dev. The server only passes requests on;
 * the main thread, which has the text, answers them.
 */
void
post(Req *r, Fid *closed)
{
	Msg *m;

	m = emalloc(sizeof *m);
	m->r = r;
	m->closed = closed;
	qlock(&mlock);
	*mtail = m;
	mtail = &m->next;
	qunlock(&mlock);
	nbsendul(wake, 1);
}

/*
 * Only procs started from the server's can write to what it serves on,
 * so answers go through this one.
 */
void
replyproc(void*)
{
	Reply y;

	threadsetname("reply");
	while(recv(replies, &y) > 0)
		respond(y.r, y.err);
}

void
fsstart(Srv*)
{
	proccreate(replyproc, nil, Stack);
}

void
reply(Req *r, char *err)
{
	Reply y;

	y.r = r;
	y.err = err;
	send(replies, &y);
}

void
fsreq(Req *r)
{
	post(r, nil);
}

void
fsclosed(Fid *f)
{
	Aux *x;

	if(f == mousefid || f == kbdfid || f == rawfid)
		post(nil, f);
	if((x = f->aux) != nil){
		free(x->s);
		free(x);
	}
}

void
queue(Req **l, Req *r)
{
	r->aux = nil;
	while(*l != nil)
		l = (Req**)&(*l)->aux;
	*l = r;
}

int
unqueue(Req **l, Req *r)
{
	for(; *l != nil; l = (Req**)&(*l)->aux)
		if(*l == r){
			*l = r->aux;
			return 1;
		}
	return 0;
}

/* answer reads that something has come for */
void
feed(void)
{
	Req *r;
	int n, i;
	char b[64];

	while((r = creads) != nil && nsent > 0){
		creads = r->aux;
		n = 0;
		if(!raw && sent[0] == Eof)
			i = 1;
		else{
			while(n < nsent && n < r->ifcall.count && (raw || sent[n] != Eof))
				if(sent[n++] == '\n' && !raw)
					break;
			i = n;
		}
		memmove(r->ofcall.data, sent, n);
		r->ofcall.count = n;
		nsent -= i;
		memmove(sent, sent+i, nsent);
		reply(r, nil);
	}
	while((r = mreads) != nil && nmq > 0){
		mreads = r->aux;
		snprint(b, sizeof b, "%c%11d %11d %11d %11lud ", resized ? 'r' : 'm',
			mq[0].xy.x, mq[0].xy.y, mq[0].buttons, mq[0].msec);
		resized = 0;
		memmove(mq, mq+1, --nmq*sizeof mq[0]);
		r->ofcall.count = strlen(b) < r->ifcall.count ? strlen(b) : r->ifcall.count;
		memmove(r->ofcall.data, b, r->ofcall.count);
		reply(r, nil);
	}
	while((r = kreads) != nil && nkq > 0){
		kreads = r->aux;
		r->ofcall.count = 0;
		while(nkq > 0 && r->ofcall.count+(n = strlen(kq[0])+1) <= r->ifcall.count){
			memmove(r->ofcall.data+r->ofcall.count, kq[0], n);
			r->ofcall.count += n;
			free(kq[0]);
			memmove(kq, kq+1, --nkq*sizeof kq[0]);
		}
		reply(r, nil);
	}
}

void
label(void)
{
	char *s;
	int fd, n;

	n = home != nil ? strlen(home) : 0;
	if(n > 0 && strncmp(wdir, home, n) == 0 && (wdir[n] == 0 || wdir[n] == '/'))
		s = smprint("Shell: ~%s", wdir+n);
	else
		s = smprint("Shell: %s", wdir);
	if((fd = open("/dev/label", OWRITE)) >= 0){
		write(fd, s, strlen(s));
		close(fd);
	}
	free(s);
}

void
gotdir(char *s, int n)
{
	if(n <= 0 || n >= sizeof wdir)
		return;
	memmove(wdir, s, n);
	wdir[n] = 0;
	if(wdir[n-1] == '\n')
		wdir[n-1] = 0;
	/* rio starts programs from the window's menu there */
	if(wdirfd >= 0)
		pwrite(wdirfd, wdir, strlen(wdir), 0);
	label();
}

void
conswrite(Req *r)
{
	Aux *x;
	Rune *b;
	char *s, *e, *buf;
	int n, c;

	if((x = r->fid->aux) == nil)
		x = r->fid->aux = emalloc(sizeof *x);
	n = x->npart+r->ifcall.count;
	buf = emalloc(n+1);
	memmove(buf, x->part, x->npart);
	memmove(buf+x->npart, r->ifcall.data, r->ifcall.count);
	b = emalloc((n+1)*sizeof(Rune));
	n = 0;
	e = buf+x->npart+r->ifcall.count;
	for(s = buf; s < e && fullrune(s, e-s);){
		s += chartorune(&b[n], s);
		if(b[n] != 0 && b[n] != '\r')
			n++;
	}
	x->npart = e-s;
	memmove(x->part, s, x->npart);
	/* a prompt or a question goes the same way as errors, but doesn't end its line */
	c = r->fid->file == ferr && n > 0 && b[n-1] == '\n' ? Cerr : Cout;
	output(b, n, c);
	free(b);
	free(buf);
	r->ofcall.count = r->ifcall.count;
	reply(r, nil);
}

void
request(Req *r)
{
	File *f;
	Aux *x;
	char *d;
	int n;

	if(r->ifcall.type == Tflush){
		if(unqueue(&creads, r->oldreq) || unqueue(&mreads, r->oldreq) || unqueue(&kreads, r->oldreq))
			reply(r->oldreq, "interrupted");
		reply(r, nil);
		return;
	}
	f = r->fid->file;
	switch(r->ifcall.type){
	case Topen:
		if(f == fmouse){
			if(mousefid != nil){
				reply(r, "file in use");
				return;
			}
			mousefid = r->fid;
			nmq = resized = 0;
		}else if(f == fkbd){
			if(kbdfid != nil){
				reply(r, "file in use");
				return;
			}
			kbdfid = r->fid;
		}
		reply(r, nil);
		return;
	case Tread:
		if(f == fcons || f == ferr)
			queue(&creads, r);
		else if(f == fmouse)
			queue(&mreads, r);
		else if(f == fkbd)
			queue(&kreads, r);
		else if(f == fwdir){
			readstr(r, wdir);
			reply(r, nil);
		}else if(f == ftext){
			if((x = r->fid->aux) == nil)
				x = r->fid->aux = emalloc(sizeof *x);
			if(x->s == nil || r->ifcall.offset == 0){
				free(x->s);
				x->s = smprint("%.*S", nt, t);
				x->n = x->s != nil ? strlen(x->s) : 0;
			}
			readbuf(r, x->s, x->n);
			reply(r, nil);
		}else
			reply(r, "can't read this");
		return;
	case Twrite:
		d = r->ifcall.data;
		n = r->ifcall.count;
		if(f == fcons || f == ferr || f == ftext){
			conswrite(r);
			return;
		}
		if(f == fctl){
			if(n >= 5 && strncmp(d, "rawon", 5) == 0){
				raw = 1;
				rawfid = r->fid;
			}else if(n >= 6 && strncmp(d, "rawoff", 6) == 0)
				raw = 0;
		}else if(f == fwdir)
			gotdir(d, n);
		else if(f == fmouse)
			write(mc->mfd, d, n);
		else{
			reply(r, "can't write this");
			return;
		}
		r->ofcall.count = n;
		reply(r, nil);
		return;
	}
	reply(r, "not supported");
}

void
window(void)
{
	if(getwindow(display, Refnone) < 0)
		leave();
}

void
closed(Fid *f)
{
	if(f == rawfid){
		rawfid = nil;
		raw = 0;
	}
	if(f == kbdfid){
		kbdfid = nil;
		while(nkq > 0)
			free(kq[--nkq]);
	}
	if(f == mousefid){
		mousefid = nil;
		nmq = 0;
		setcursor(mc, nil);
		window();
		label();
	}
}

void
requests(void)
{
	Msg *m, *n;

	qlock(&mlock);
	m = mhead;
	mhead = nil;
	mtail = &mhead;
	qunlock(&mlock);
	for(; m != nil; m = n){
		n = m->next;
		if(m->r != nil)
			request(m->r);
		else
			closed(m->closed);
		free(m);
	}
}

Srv fs = {
	.start = fsstart,
	.open = fsreq,
	.read = fsreq,
	.write = fsreq,
	.flush = fsreq,
	.destroyfid = fsclosed,
};

void
serve(void)
{
	char *u;
	File *d;

	u = getuser();
	fs.tree = alloctree(u, u, DMDIR|0555, nil);
	d = fs.tree->root;
	fcons = createfile(d, "cons", u, 0666, nil);
	ferr = createfile(d, "conserr", u, 0666, nil);
	fctl = createfile(d, "consctl", u, 0666, nil);
	fmouse = createfile(d, "mouse", u, 0666, nil);
	fkbd = createfile(d, "kbd", u, 0666, nil);
	ftext = createfile(d, "text", u, 0666, nil);
	fwdir = createfile(d, "wdir", u, 0666, nil);
	threadpostmountsrv(&fs, nil, "/dev", MBEFORE);
}

/*
 * drawing
 */
void
layout(void)
{
	Rectangle r;

	r = screen->r;
	if(back == nil || !eqrect(back->r, r)){
		freeimage(back);
		if((back = allocimage(display, r, screen->chan, 0, DWhite)) == nil)
			sysfatal("no memory for the window");
	}
	lh = font->height;
	body = Rect(r.min.x+Pad, r.min.y+Pad/2, r.max.x-Pad-4, r.max.y-Pad/2);
	if(Dx(body) < 20)
		body.max.x = body.min.x+20;
	nrow = Dy(body)/lh;
	if(nrow < 1)
		nrow = 1;
}

void
redraw(void)
{
	int s, n, e, i, j, x, w, y, k, lo, hi, cx;
	Rectangle r;

	if(mousefid != nil)
		return;		/* someone else's window for now */
	layout();
	top = follow ? endtop() : rowof(top);
	draw(back, back->r, white, nil, ZP);
	lo = p < a ? p : a;
	hi = p < a ? a : p;
	s = top;
	y = body.min.y;
	for(k = 0; k < nrow; k++, y += lh){
		n = nextrow(s);
		e = last(s, n) ? nt : n;
		x = 0;
		cx = -1;
		for(i = s; i < e; i = j){
			if(i == p)
				cx = x;
			j = i+1;
			if(t[i] == '\n')
				w = 6;
			else if(t[i] == '\t')
				w = adv(x, t[i]);
			else{
				w = cw(t[i]);
				for(; j < e && j-i < 200 && j != p && j != a && tc[j] == tc[i] && t[j] != '\n' && t[j] != '\t'; j++)
					w += cw(t[j]);
			}
			r = Rect(body.min.x+x, y, body.min.x+x+w, y+lh);
			if(i >= lo && i < hi)
				draw(back, r, hilite, nil, ZP);
			if(t[i] != '\n' && t[i] != '\t')
				runestringn(back, r.min, color[tc[i]], ZP, font, t+i, j-i);
			x += w;
		}
		if(p == nt && last(s, n))
			cx = x;
		if(cx >= 0){
			if(cx > Dx(body))
				cx = Dx(body);
			draw(back, Rect(body.min.x+cx-1, y, body.min.x+cx+1, y+lh), black, nil, ZP);
		}
		if(last(s, n))
			break;
		s = n;
	}
	/* how far back this is, if it isn't the end */
	if(!follow && nt > 0){
		r = back->r;
		n = Dy(r)*(s-top)/nt;
		if(n < 12)
			n = 12;
		y = r.min.y + (int)((vlong)(Dy(r)-n)*top/(endtop()+1));
		draw(back, Rect(r.max.x-4, y, r.max.x-1, y+n), grey, nil, ZP);
	}
	draw(screen, screen->r, back, nil, back->r.min);
	flushimage(display, 1);
}

void
mouse(Mouse *m)
{
	static int down, lastp;
	static ulong lastt;
	int s, i, q;

	if(mousefid != nil){
		/* moves with the same buttons can share a place */
		if(nmq > 0 && nmq >= nelem(mq)/2 && mq[nmq-1].buttons == m->buttons)
			nmq--;
		if(nmq < nelem(mq))
			mq[nmq++] = *m;
		down = 0;
		return;
	}
	if(m->buttons & (8|16)){
		scroll(m->buttons & 8 ? -Wheel : Wheel);
		return;
	}
	if(!(m->buttons & 1)){
		down = 0;
		return;
	}
	if(down == 2)
		return;
	s = top;
	if(down && m->xy.y < body.min.y)
		s = top = prevrow(top);
	else
		for(i = (m->xy.y-body.min.y)/lh; i > 0; i--){
			q = nextrow(s);
			if(last(s, q))
				break;
			s = q;
		}
	q = posat(s, m->xy.x-body.min.x);
	if(down){
		p = q;
		if(p != a && (m->xy.y < body.min.y || m->xy.y > body.max.y))
			show();
		return;
	}
	down = 1;
	if(q == lastp && m->msec-lastt < 400 && !shiftdown){
		/* twice: a word, or a whole file name */
		for(a = q; a > 0 && t[a-1] > ' ' && utfrune("'\"`;|&(){}<>", t[a-1]) == nil; a--)
			;
		for(p = q; p < nt && t[p] > ' ' && utfrune("'\"`;|&(){}<>", t[p]) == nil; p++)
			;
		down = 2;
	}else{
		p = q;
		if(!shiftdown)
			a = p;
		/* stay where we are while something is being selected */
		if(p < qo)
			follow = 0;
	}
	lastp = q;
	lastt = m->msec;
}

/*
 * the other procs
 */
void
kbdproc(void *v)
{
	char b[512], *s;
	int fd, n;

	threadsetname("kbd");
	threadnotify(onnote, 1);
	fd = (int)(uintptr)v;
	while((n = read(fd, b, sizeof b-1)) > 0){
		b[n] = 0;
		for(s = b; s < b+n; s += strlen(s)+1)
			sendp(kbdc, estrdup(s));
	}
	/* the window has gone */
	leave();
}

void
runproc(void *v)
{
	char **argv;

	argv = v;
	/* its own notes, so that stopping what runs in here doesn't stop us */
	rfork(RFNOTEG|RFENVG|RFFDG);
	close(0);
	close(1);
	close(2);
	if(open("/dev/cons", OREAD) != 0 || open("/dev/cons", OWRITE) != 1 || open("/dev/conserr", OWRITE) != 2)
		threadexitsall("no console");
	procexec(pidc, argv[0], argv);
	fprint(2, "shell: can't run %s: %r\n", argv[0]);
	threadexits("exec");
}

int touched;	/* so that the reading isn't optimized away */

/*
 * Read all of the program in now. fshalt stops the disk while it's still
 * printing in this window, and what isn't in memory by then can't be had.
 */
void
stayin(void)
{
	char b[1024], f[64], *l, *e;
	uintptr q, end;
	int fd, n;

	snprint(f, sizeof f, "/proc/%d/segment", getpid());
	if((fd = open(f, OREAD)) < 0)
		return;
	n = read(fd, b, sizeof b-1);
	close(fd);
	if(n <= 0)
		return;
	b[n] = 0;
	/* Text   R  start end ... */
	if((l = strstr(b, "Text")) == nil)
		return;
	for(l += 4; *l == ' ' || *l == 'R'; l++)
		;
	q = strtoull(l, &e, 16);
	end = strtoull(e, nil, 16);
	for(; q != 0 && q < end; q += 4096)
		touched += *(char*)q;
}

void
threadmain(int argc, char **argv)
{
	static char *rc[] = { "/bin/rc", "-i", nil };
	Mouse m;
	Waitmsg *w;
	char *s, **cmd;
	int fd, n;
	vlong drawn;
	ulong pid;

	ARGBEGIN{
	default:
		fprint(2, "usage: shell [command arg ...]\n");
		threadexitsall("usage");
	}ARGEND
	quotefmtinstall();
	cmd = rc;
	if(argc > 0){
		cmd = argv;
		if(argv[0][0] != '/' && access(argv[0], AEXEC) < 0)
			argv[0] = smprint("/bin/%s", argv[0]);
	}
	if(getwd(wdir, sizeof wdir) == nil)
		strcpy(wdir, "/");
	home = getenv("home");
	threadnotify(onnote, 1);
	/* a title bar, if this is 9/UX */
	if((fd = open("/dev/ux/ctl", OWRITE)) >= 0){
		fprint(fd, "chrome on");
		close(fd);
	}
	if(initdraw(nil, nil, "shell") < 0)
		sysfatal("can't open the window: %r");
	if((mc = initmouse(nil, screen)) == nil)
		sysfatal("can't open the mouse: %r");
	if((fd = open("/dev/kbd", OREAD|OCEXEC)) < 0)
		sysfatal("can't open the keyboard: %r");
	wdirfd = open("/dev/wdir", OWRITE|OCEXEC);
	kbdc = chancreate(sizeof(char*), 64);
	wake = chancreate(sizeof(ulong), 1);
	replies = chancreate(sizeof(Reply), 64);
	pidc = chancreate(sizeof(ulong), 1);

	white = display->white;
	black = display->black;
	hilite = allocimage(display, Rect(0,0,1,1), screen->chan, 1, 0xB5D5FFFF);
	grey = allocimage(display, Rect(0,0,1,1), screen->chan, 1, 0x909090FF);
	color[Cout] = black;
	color[Cerr] = allocimage(display, Rect(0,0,1,1), screen->chan, 1, 0xB00000FF);
	color[Ctyped] = allocimage(display, Rect(0,0,1,1), screen->chan, 1, 0x0044AAFF);
	color[Cnote] = allocimage(display, Rect(0,0,1,1), screen->chan, 1, 0x707070FF);
	if(hilite == nil || grey == nil || color[Cerr] == nil || color[Ctyped] == nil || color[Cnote] == nil)
		sysfatal("no memory for colors");
	n = 8;
	if((s = getenv("tabstop")) != nil){
		if(atoi(s) > 0)
			n = atoi(s);
		free(s);
	}
	tabw = n*stringwidth(font, "0");
	at = 4096;
	t = emalloc(at*sizeof(Rune));
	tc = emalloc(at);
	readhist();
	stayin();
	layout();
	label();

	proccreate(kbdproc, (void*)(uintptr)fd, Stack);
	serve();

	enum { Akey, Amouse, Asize, Areq, Apid, Aexit, Anow };
	Alt alts[] = {
		{kbdc, &s, CHANRCV},
		{mc->c, &m, CHANRCV},
		{mc->resizec, nil, CHANRCV},
		{wake, nil, CHANRCV},
		{pidc, &pid, CHANRCV},
		{threadwaitchan(), &w, CHANRCV},
		{nil, nil, CHANNOBLK},
	};
	proccreate(runproc, cmd, Stack);
	redraw();
	for(;;){
		/* take everything that's waiting, then draw once */
		alts[Anow].op = CHANEND;
		n = alt(alts);
		alts[Anow].op = CHANNOBLK;
		drawn = nsec();
		do{
			switch(n){
			case Akey:
				keymsg(s);
				free(s);
				break;
			case Amouse:
				mouse(&m);
				break;
			case Asize:
				window();
				resized = 1;
				if(mousefid != nil && nmq == 0)
					mq[nmq++] = mc->Mouse;
				layout();
				break;
			case Areq:
				requests();
				break;
			case Apid:
				rcpid = pid;
				break;
			case Aexit:
				if(w->pid == rcpid)
					threadexitsall(nil);
				free(w);
				break;
			}
			feed();
		}while(nsec()-drawn < 30000000LL && (n = alt(alts)) != Anow && n >= 0);
		redraw();
	}
}
