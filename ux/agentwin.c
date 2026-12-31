/*
 * agentwin: the agent in a 9/UX window.
 *
 *	agentwin [folder]
 *
 * The rc script agent does the work, as it does in a terminal: it keeps
 * the conversation, builds the box and runs approved commands in it.
 * This program shows what agent prints, sends it what's typed, and has
 * the buttons that answer a command by writing its approve file.
 * front.rc is agent's side of it; its lines come here on file 3.
 */
#include <u.h>
#include <libc.h>
#include <draw.h>
#include <thread.h>
#include <ux.h>

enum {
	Stack	= 16*1024,
	Pad	= 10,
	Row	= 20,
	Lineh	= 13,
	Wait	= 1000,	/* ms before a question can be answered */
};

enum { Off, Idle, Busy, Ask };		/* what agent is doing */
enum { Nothing, Restart, Quit };	/* what to do when it exits */

static char *models[] = { "deepseek", "deepseek-think", "fake-tool" };
static char *modelnames[] = { "DeepSeek", "DeepSeek, thinking", "Practice (free)" };

static char *projects[] = { "Play", "Agent", "9/UX", "9front" };
static char *folders[] = { nil, "%s/src/agent", "%s/9ux", "/sys/src" };
enum { Box, Workshop, Open };		/* what commands can reach: see agent */
static char *levels[] = { "box", "workshop", "open" };
static char *levelnames[] = { "Box", "Workshop", "No box" };
/* the last budget is your own, from Settings; 0 is no limit */
enum { Own = 3 };
static char ownbudget[16] = "10000000";
static char ownname[24] = "10M tokens";
static char *budgets[] = { "100000", "500000", "2000000", ownbudget };
static char *budgetnames[] = { "100k tokens", "500k tokens", "2M tokens", ownname };

static Uxwin	*win;
static Uxctl	*project, *access_, *net, *budget, *keys;
static Uxctl	*model, *new, *stop, *sendb, *what, *status, *used;
static Uxctl	*logview, *talk;
static Uxctl	*question, *cmdview, *cmd, *hint, *yes, *yesall, *no;

static char	*folder;	/* Play's */
static char	*home;
static char	*conv;		/* the conversation's folder in /mnt/llm */
static char	*call;		/* the call being asked about */
static int	state;
static int	then;
static int	asked;		/* counts questions */
static int	cardh;		/* the question's height: fits the command, within reason */
enum { Cmds, Web };			/* what is asked about: commands, web requests */
static int	all[2];		/* accept these without asking, in this conversation */
static int	always[2];	/* start every conversation that way */
static int	sent;		/* something was said in this conversation */
static int	newkeys;	/* keys were saved, which a conversation learns at its start */
static int	web;		/* the call being asked about: Cmds or Web */
static int	readable;	/* the command being asked about is on screen */
static int	pid = -1;
static int	tofd = -1;	/* agent's standard input */
static Channel	*pidc;

static void	start(void);
static int	pick(Uxctl*, int);
static void	setbudget(void);
static void	answer(char*);

static char*
readall(char *name)
{
	char *s;
	long n, m;
	int fd;

	if((fd = open(name, OREAD)) < 0)
		return nil;
	s = nil;
	m = 0;
	for(;;){
		if((s = realloc(s, m+8192+1)) == nil)
			sysfatal("realloc: %r");
		if((n = read(fd, s+m, 8192)) <= 0)
			break;
		m += n;
	}
	close(fd);
	s[m] = 0;
	return s;
}

static void
say(char *s)
{
	/* in red, as front.rc does for notes */
	uxconswrite(talk, "\033[0;31m", 7);
	uxconswrite(talk, s, strlen(s));
	uxconswrite(talk, "\033[0m", 4);
}

static void
layout(void)
{
	Point z;
	int y, b, card;

	z = uxwinsize(win);
	card = state == Ask;
	uxsetrect(model, Rect(Pad, Pad, Pad+150, Pad+Row));
	uxsetrect(new, Rect(Pad+158, Pad, Pad+306, Pad+Row));
	uxsetrect(status, Rect(Pad+316, Pad, z.x-120, Pad+Row));
	uxsetrect(used, Rect(z.x-120, Pad, z.x-Pad, Pad+Row));
	y = Pad+Row+8;
	uxsetrect(project, Rect(Pad, y, Pad+100, y+Row));
	uxsetrect(access_, Rect(Pad+108, y, Pad+224, y+Row));
	uxsetrect(net, Rect(Pad+234, y, Pad+318, y+Row));
	uxsetrect(budget, Rect(Pad+328, y, Pad+456, y+Row));
	uxsetrect(keys, Rect(z.x-Pad-72, y, z.x-Pad, y+Row));
	y += Row+8;
	b = z.y-Pad-Row-8;
	uxsetrect(what, Rect(Pad, z.y-Pad-Row, z.x-Pad-144, z.y-Pad));
	uxsetrect(sendb, Rect(z.x-Pad-136, z.y-Pad-Row, z.x-Pad-72, z.y-Pad));
	uxsetrect(stop, Rect(z.x-Pad-64, z.y-Pad-Row, z.x-Pad, z.y-Pad));
	if(card){
		uxsetrect(question, Rect(Pad, b-cardh, z.x-Pad, b-cardh+Row));
		uxsetrect(cmdview, Rect(Pad, b-cardh+Row+4, z.x-Pad, b-Row-8));
		uxsetrect(hint, Rect(Pad, b-Row, z.x-Pad-256, b));
		uxsetrect(no, Rect(z.x-Pad-248, b-Row, z.x-Pad-160, b));
		uxsetrect(yesall, Rect(z.x-Pad-152, b-Row, z.x-Pad-80, b));
		uxsetrect(yes, Rect(z.x-Pad-72, b-Row, z.x-Pad, b));
		b -= cardh+8;
	}
	uxsetrect(logview, Rect(Pad, y, z.x-Pad, b));
	uxshow(question, card);
	uxshow(cmdview, card);
	uxshow(cmd, card);
	uxshow(hint, card);
	uxshow(no, card);
	uxshow(yesall, card);
	uxshow(yes, card);
}

/* show the end of the conversation, once the window has been laid out */
static void
toend(Uxev*, void*)
{
	uxsetorigin(logview, Pt(0, 1<<24));
}

static void
endproc(void*)
{
	sleep(200);
	uxcall(toend, nil);
}

/* the status line, and Stop, which also ends accepting everything */
static void
setstatus(void)
{
	static char *names[] = { "Stopped", "Ready", "Working", "Waiting for you" };
	char *fmt, buf[64];

	fmt = "%s";
	if(state == Busy || state == Idle){
		if(all[Cmds] && all[Web])
			fmt = "%s, not asking";
		else if(all[Cmds])
			fmt = "%s, commands ok";
		else if(all[Web])
			fmt = "%s, web ok";
	}
	snprint(buf, sizeof buf, fmt, names[state]);
	uxsetvalue(status, buf);
	uxenable(stop, state == Busy || state == Ask || state == Idle && (all[Cmds] || all[Web]));
}

static void
setstate(int s)
{
	state = s;
	setstatus();
	uxenable(sendb, s == Idle || s == Ask);
	uxenable(yes, 0);
	uxenable(yesall, 0);
	uxenable(no, 0);
	layout();
	proccreate(endproc, nil, Stack);
}

static void
tokens(void)
{
	char *name, *s, *p, buf[64];

	name = smprint("%s/usage", conv);
	s = readall(name);
	free(name);
	if(s != nil && (p = strstr(s, "total ")) != nil){
		snprint(buf, sizeof buf, "%d tokens", atoi(p+6));
		uxsetvalue(used, buf);
	}
	free(s);
}

/*
 * The question has been on screen for a moment: show the command's
 * beginning and take answers. The wait is so that a double click on the
 * last question can't answer this one before it's been seen.
 */
static void
ready(Uxev*, void *v)
{
	if(state != Ask || (int)(uintptr)v != asked)
		return;
	uxsetorigin(cmdview, ZP);
	uxenable(yes, readable);
	uxenable(yesall, readable);
	uxenable(no, 1);
}

static void
readyproc(void *v)
{
	sleep(Wait);
	uxcall(ready, v);
}

static void
ask(char *c)
{
	char *name, *s, *p, *tool, *arg, buf[80];
	int n;

	free(call);
	call = strdup(c);
	name = smprint("%s/name", call);
	tool = readall(name);
	free(name);
	if(tool == nil)
		tool = strdup("");
	if((p = strchr(tool, '\n')) != nil)
		*p = 0;
	web = strcmp(tool, "rc") != 0;
	if(all[web] && tool[0] != 0){
		state = Ask;
		free(tool);
		answer("yes\n");
		state = Busy;
		if(conv != nil)
			tokens();
		return;
	}
	arg = strcmp(tool, "search") == 0 ? "query" : strcmp(tool, "fetch") == 0 ? "url" : "command";
	name = smprint("%s/arg/%s", call, arg);
	s = readall(name);
	free(name);
	readable = s != nil;
	if(!readable)
		s = strdup("(can't read the request, so it can't be approved from here)");
	n = 1;
	for(p = s; *p; p++)
		if(*p == '\n' && p[1] != 0)
			n++;
	cardh = 2*Row + 22 + Lineh*(n < 3 ? 3 : n > 11 ? 11 : n);
	if(strcmp(arg, "query") == 0)
		snprint(buf, sizeof buf, "It wants to search the web for:");
	else if(strcmp(arg, "url") == 0)
		snprint(buf, sizeof buf, "It wants to read this web page:");
	else
		snprint(buf, sizeof buf, "It wants to run this, %d line%s:", n, n == 1 ? "" : "s");
	free(tool);
	uxsetlabel(yesall, web ? "Send all" : "Run all");
	uxsetlabel(yes, web ? "Send it" : "Run it");
	uxsetlabel(no, web ? "Don't send" : "Don't run");
	uxsetvalue(question, buf);
	/* a new console each time, so nothing of the last command is left */
	uxdelete(cmd);
	cmd = uxconsole(win, "command", Rect(0, 0, 100, 100));
	uxsetparent(cmd, cmdview);
	uxconsraw(cmd, 1);
	uxconswrite(cmd, s, strlen(s));
	free(s);
	asked++;
	setstate(Ask);
	if(conv != nil)
		tokens();
	proccreate(readyproc, (void*)(uintptr)asked, Stack);
}

/* a line from front.rc */
static void
fromagent(Uxev*, void *v)
{
	char *s;

	s = v;
	if(strncmp(s, "conversation ", 13) == 0){
		free(conv);
		conv = strdup(s+13);
	}else if(tofd < 0){
		;	/* said before it ended, heard after */
	}else if(strcmp(s, "idle") == 0){
		setstate(Idle);
		if(conv != nil)
			tokens();
		uxfocus(what);
	}else if(strcmp(s, "busy") == 0)
		setstate(Busy);
	else if(strncmp(s, "ask ", 4) == 0)
		ask(s+4);
	free(s);
}

static void
lineproc(void *v)
{
	char buf[512];
	int fd, n;

	/* each echo is one write, so one read */
	fd = (int)(uintptr)v;
	while((n = read(fd, buf, sizeof buf-1)) > 0){
		buf[n] = 0;
		if(buf[n-1] == '\n')
			buf[n-1] = 0;
		uxcall(fromagent, strdup(buf));
	}
	close(fd);
}

/* what agent prints; a rune split between two reads waits for its end */
static void
textproc(void *v)
{
	char buf[4096+UTFmax];
	int fd, n, m, k;

	fd = (int)(uintptr)v;
	m = 0;
	while((n = read(fd, buf+m, 4096)) > 0){
		n += m;
		for(k = n; k > 0 && n-k < UTFmax && (buf[k-1]&0xC0) == 0x80; k--)
			;
		if(k > 0 && (buf[k-1]&0x80) != 0 && !fullrune(buf+k-1, n-(k-1)))
			k--;
		else
			k = n;
		uxconswrite(talk, buf, k);
		m = n-k;
		memmove(buf, buf+k, m);
	}
	close(fd);
}

static void
interrupt(void)
{
	if(all[Cmds] || all[Web]){
		all[Cmds] = all[Web] = 0;	/* stopping goes back to asking */
		say("[asking again]\n");
		if(state == Idle)	/* put the prompt back, as front.rc paints it */
			uxconswrite(talk, "\033[0;1;34myou> ", 14);
	}
	if(state == Idle)
		setstate(Idle);
	else if(pid > 0)
		postnote(PNGROUP, pid, "interrupt");
}

/* end agent; an empty write is end of file to its next read */
static void
finish(int next)
{
	then = next;
	if(pid > 0){
		interrupt();
		write(tofd, "", 0);
	}else if(next == Quit)
		uxquit();
	else
		start();
}

static void
exited(Uxev*, void*)
{
	close(tofd);
	tofd = -1;
	pid = -1;
	if(then == Quit){
		uxquit();
		return;
	}
	setstate(Off);
	if(then == Restart){
		uxconsclear(talk);
		uxconswrite(talk, "\033[0m", 4);	/* the old prompt left its color on */
		start();
	}else
		say("\n[ended: New conversation starts another]\n");
}

static void
waitproc(void*)
{
	Waitmsg *w;
	Channel *c;

	c = threadwaitchan();
	while((w = recvp(c)) != nil){
		if(w->pid == pid)
			uxcall(exited, nil);
		free(w);
	}
}

typedef struct Fds Fds;
struct Fds {
	int	in, out, ctl;
	char	*argv[16];
};

static void
runproc(void *v)
{
	Fds *f;
	int fd;

	f = v;
	dup(f->in, 10);
	dup(f->out, 11);
	dup(f->ctl, 12);
	dup(10, 0);
	dup(11, 1);
	dup(11, 2);
	dup(12, 3);
	for(fd = 4; fd < 64; fd++)
		close(fd);
	procexec(pidc, "/bin/agent", f->argv);
	fprint(1, "can't run agent: %r\n");
	sendul(pidc, ~0);
	threadexits("exec");
}

static int
pick(Uxctl *c, int n)
{
	int i;

	i = uxchoice(c);
	return i < 0 || i >= n ? 0 : i;
}

static int
ison(Uxctl *c)
{
	char *s;
	int on;

	s = uxgetvalue(c);
	on = s != nil && strcmp(s, "on") == 0;
	free(s);
	return on;
}

static char*
projectdir(int i)
{
	return folders[i] == nil ? strdup(folder) : smprint(folders[i], home);
}

/* n tokens the short way: 750k, 5M, 1.5M */
static void
shortnum(char *b, int nb, int n)
{
	if(n >= 1000000 && n%100000 == 0)
		snprint(b, nb, n%1000000 ? "%d.%dM" : "%dM", n/1000000, n%1000000/100000);
	else if(n >= 1000 && n%1000 == 0)
		snprint(b, nb, "%dk", n/1000);
	else
		snprint(b, nb, "%d", n);
}

/* what's typed for a budget: 750000, 750k, 1.5M, or 0; -1 if it isn't one */
static int
parsebudget(char *s)
{
	double v;
	char *p;

	while(*s == ' ')
		s++;
	if(*s < '0' || *s > '9')
		return -1;
	v = strtod(s, &p);
	if(*p == 'k' || *p == 'K'){
		v *= 1000;
		p++;
	}else if(*p == 'm' || *p == 'M'){
		v *= 1000000;
		p++;
	}
	while(*p == ' ')
		p++;
	if(*p != 0 || v != 0 && v < 1000 || v > 1e9)
		return -1;
	return v + 0.5;
}

static void
setown(int n)
{
	char b[16];

	snprint(ownbudget, sizeof ownbudget, "%d", n);
	shortnum(b, sizeof b, n);
	if(n == 0)
		strcpy(ownname, "No limit");
	else
		snprint(ownname, sizeof ownname, "%s tokens", b);
	uxsetitems(budget, budgetnames, nelem(budgetnames));
}

/* remembered between runs; no box isn't, so it's always a fresh choice */
static void
savesettings(void)
{
	char *name;
	int fd, l;

	l = pick(access_, nelem(levels));
	name = smprint("%s/lib/agent/settings", home);
	if((fd = create(name, OWRITE, 0600)) >= 0){
		fprint(fd, "%d %d %d %d %d %d %d %s\n", pick(model, nelem(models)), pick(project, nelem(projects)),
			l == Open ? Workshop : l, ison(net), pick(budget, nelem(budgets)),
			always[Cmds], always[Web], ownbudget);
		close(fd);
	}
	free(name);
}

static void
loadsettings(void)
{
	char *name, *s, *f[10];
	int v[8], i, n;

	name = smprint("%s/lib/agent/settings", home);
	s = readall(name);
	free(name);
	memset(v, 0, sizeof v);
	v[7] = -1;
	/* 7 numbers before your own budget was added */
	if(s != nil && ((n = tokenize(s, f, nelem(f))) == 7 || n == 8)){
		for(i = 0; i < n; i++)
			v[i] = atoi(f[i]);
		if(n == 8)
			v[7] = parsebudget(f[7]);
	}
	free(s);
	if(v[7] >= 0)
		setown(v[7]);
	uxsetchoice(model, v[0] >= 0 && v[0] < nelem(models) ? v[0] : 0);
	uxsetchoice(project, v[1] >= 0 && v[1] < nelem(projects) ? v[1] : 0);
	uxsetchoice(access_, v[2] == Workshop ? Workshop : Box);
	uxsetvalue(net, v[3] ? "on" : "off");
	uxsetchoice(budget, v[4] >= 0 && v[4] < nelem(budgets) ? v[4] : 0);
	always[Cmds] = v[5] == 1;
	always[Web] = v[6] == 1;
}

static void
start(void)
{
	int in[2], out[2], ctl[2], i, l;
	char *dir;
	Fds f;

	then = Nothing;
	sent = newkeys = 0;
	all[Cmds] = always[Cmds];
	all[Web] = always[Web];
	if(pipe(in) < 0 || pipe(out) < 0 || pipe(ctl) < 0)
		sysfatal("pipe: %r");
	i = uxchoice(model);
	f.in = in[1];
	f.out = out[1];
	f.ctl = ctl[1];
	l = pick(access_, nelem(levels));
	dir = projectdir(pick(project, nelem(projects)));
	i = i < 0 || i >= nelem(models) ? 0 : i;
	f.argv[0] = "agent";
	f.argv[1] = "-u";
	f.argv[2] = "/sys/lib/agent/front.rc";
	f.argv[3] = "-m";
	f.argv[4] = models[i];
	f.argv[5] = "-b";
	f.argv[6] = budgets[pick(budget, nelem(budgets))];
	f.argv[7] = "-l";
	f.argv[8] = levels[l];
	i = 9;
	if(l == Workshop && ison(net))
		f.argv[i++] = "-n";
	f.argv[i++] = dir;
	f.argv[i] = nil;
	uxenable(net, l == Workshop);
	setstate(Busy);
	procrfork(runproc, &f, Stack, RFNAMEG|RFFDG|RFNOTEG);
	pid = recvul(pidc);
	free(dir);
	close(in[1]);
	close(out[1]);
	close(ctl[1]);
	tofd = in[0];
	proccreate(textproc, (void*)(uintptr)out[0], Stack);
	proccreate(lineproc, (void*)(uintptr)ctl[0], Stack);
	if(pid == ~0){
		pid = -1;
		setstate(Off);
	}
}

/* a new budget counts from the conversation's start, and applies at once */
static void
setbudget(void)
{
	char *name;
	int fd;

	if(conv == nil)
		return;
	name = smprint("%s/ctl", conv);
	if((fd = open(name, OWRITE)) >= 0){
		fprint(fd, "budget %s\n", budgets[pick(budget, nelem(budgets))]);
		close(fd);
	}
	free(name);
}

/* answer the question: yes, no, or no and what to do instead */
static void
answer(char *s)
{
	char *name;
	int fd;

	if(state != Ask || call == nil)
		return;
	name = smprint("%s/approve", call);
	fd = open(name, OWRITE);
	if(fd < 0 || write(fd, s, strlen(s)) < 0)
		say("[can't answer: it may have been answered elsewhere]\n");
	if(fd >= 0)
		close(fd);
	free(name);
	uxenable(yes, 0);
	uxenable(yesall, 0);
	uxenable(no, 0);
}

static void
submit(void)
{
	char *s, *l;

	s = uxgetvalue(what);
	if(s != nil && s[0] != 0 && (state == Idle || state == Ask)){
		if(state == Idle){
			l = smprint("%s\n", s);
			state = Busy;
			sent = 1;
			write(tofd, l, strlen(l));
		}else{
			l = smprint("no %s\n", s);
			answer(l);
		}
		free(l);
		uxsetvalue(what, "");
	}
	free(s);
}

/*
 * Keys. They go to factotum, which llmfs asks for them, and if they're to
 * be remembered also to a file only its owner can read, which 9ux loads.
 */
static char *services[] = { "deepseek", "tavily" };
static Uxwin	*keywin;
static Uxctl	*keyfield[2], *keystate[2], *remember, *now[2], *ever[2], *keysave, *keyforget, *keycancel, *keymsg, *ownfield;

static int
haskey(char *service)
{
	char *s, *w;
	int yes;

	w = smprint("service=%s ", service);
	s = readall("/mnt/factotum/ctl");
	yes = s != nil && strstr(s, w) != nil;
	free(s);
	free(w);
	return yes;
}

static int
factotum(char *fmt, char *service, char *key)
{
	char *s;
	int fd, n;

	if((fd = open("/mnt/factotum/ctl", OWRITE)) < 0)
		return -1;
	s = smprint(fmt, service, key);
	n = write(fd, s, strlen(s));
	memset(s, 0, strlen(s));
	free(s);
	close(fd);
	return n;
}

/* rewrite the file without service's line, and with key's if there is one */
static int
storekey(char *service, char *key)
{
	char *name, *s, *p, *e, *w;
	int fd, ok;

	name = smprint("%s/lib/agent/keys", home);
	w = smprint("service=%s ", service);
	s = readall(name);
	fd = create(name, OWRITE|OTRUNC, 0600);
	ok = fd >= 0;
	for(p = s; ok && p != nil && *p; p = e){
		if((e = strchr(p, '\n')) != nil)
			*e++ = 0;
		else
			e = p+strlen(p);
		if(*p && strstr(p, w) == nil && fprint(fd, "%s\n", p) < 0)
			ok = 0;
	}
	if(ok && key != nil && fprint(fd, "key proto=pass service=%s user=api !password=%s\n", service, key) < 0)
		ok = 0;
	if(fd >= 0)
		close(fd);
	free(s);
	free(w);
	free(name);
	return ok ? 0 : -1;
}

static void
keystates(void)
{
	int i;

	for(i = 0; i < nelem(services); i++)
		uxsetvalue(keystate[i], haskey(services[i]) ? "loaded" : "none");
}

static int
goodkey(char *s)
{
	for(; *s; s++)
		if(*s <= ' ' || *s > '~' || *s == '\'')
			return 0;
	return 1;
}

/* your own budget, if it was changed: 1, or 0 if not, or -1 if it's no number */
static int
saveown(void)
{
	char *s, b[16];
	int n;

	s = uxgetvalue(ownfield);
	n = s == nil || s[0] == 0 ? atoi(ownbudget) : parsebudget(s);
	free(s);
	if(n < 0)
		return -1;
	shortnum(b, sizeof b, n);
	uxsetvalue(ownfield, b);
	if(n == atoi(ownbudget))
		return 0;
	setown(n);
	uxsetchoice(budget, Own);
	savesettings();
	setbudget();
	return 1;
}

static void
savekeys(void)
{
	char *s, *rem;
	int i, n, bad, own;

	own = saveown();
	rem = uxgetvalue(remember);
	n = 0;
	bad = 0;
	for(i = 0; i < nelem(services); i++){
		s = uxgetvalue(keyfield[i]);
		if(s == nil || s[0] == 0){
			free(s);
			continue;
		}
		if(!goodkey(s))
			bad = 1;
		else{
			factotum("delkey proto=pass service=%s user=api", services[i], nil);
			if(factotum("key proto=pass service=%s user=api !password=%s", services[i], s) < 0)
				bad = 2;
			else if(storekey(services[i], strcmp(rem, "on") == 0 ? s : nil) < 0)
				bad = 3;
			else
				n++;
			newkeys = 1;
		}
		memset(s, 0, strlen(s));
		free(s);
		uxsetvalue(keyfield[i], "");
	}
	free(rem);
	keystates();
	uxsetvalue(keymsg, bad == 1 ? "That key has spaces or odd characters in it." :
		bad == 2 ? "Factotum didn't take the key." :
		bad == 3 ? "Loaded, but it couldn't be saved for next time." :
		own < 0 ? "The budget should be a number like 750k or 5M, up to 1000M." :
		n == 0 && own > 0 ? "Budget saved, and in use now." :
		n == 0 ? "Nothing new to save." :
		sent ? "Saved. New Conversation uses it." : "Saved.");
}

static void
keyev(Uxev *e, void*)
{
	int i;

	if(e->type == UXclose || e->type == UXactivate && e->ctl == keycancel){
		uxwinclose(keywin);
		keywin = nil;
		if(newkeys && !sent)
			finish(Restart);
	}else if(e->type == UXvalue){
		for(i = 0; i < 2; i++){
			if(e->ctl == now[i])
				all[i] = ison(now[i]);
			else if(e->ctl == ever[i]){
				always[i] = ison(ever[i]);
				/* now too; unticking it leaves this conversation alone */
				if(always[i]){
					all[i] = 1;
					uxsetvalue(now[i], "on");
				}
				savesettings();
			}else
				continue;
			setstatus();
			uxsetvalue(keymsg, "Applies from the next request.");
		}
	}else if(e->type == UXsubmit || e->type == UXactivate && e->ctl == keysave)
		savekeys();
	else if(e->type == UXactivate && e->ctl == keyforget){
		for(i = 0; i < nelem(services); i++){
			factotum("delkey proto=pass service=%s user=api", services[i], nil);
			storekey(services[i], nil);
		}
		keystates();
		uxsetvalue(keymsg, "Both keys are gone from this VM.");
	}
}

static void
keydialog(void)
{
	static char *names[] = { "DeepSeek", "Tavily" };
	Rectangle r;
	char id[16];
	int i, y;

	if(keywin != nil){
		uxwinfront(keywin);
		return;
	}
	r = uxwinrect(win);
	keywin = uxdialog("Agent Settings", Rect(r.min.x+60, r.min.y+60, r.min.x+520, r.min.y+398));
	y = 14;
	for(i = 0; i < nelem(services); i++){
		snprint(id, sizeof id, "name%d", i);
		uxlabel(keywin, id, names[i], Rect(14, y, 90, y+Row));
		keyfield[i] = uxtextfield(keywin, services[i], names[i], Rect(94, y, 370, y+Row), UXsecret);
		snprint(id, sizeof id, "state%d", i);
		keystate[i] = uxlabel(keywin, id, "", Rect(380, y, 446, y+Row));
		uxhandler(keyfield[i], keyev, nil);
		y += Row+10;
	}
	remember = uxcheckbox(keywin, "remember", "Remember after a restart", Rect(94, y, 370, y+Row));
	uxsetvalue(remember, "on");
	y += Row+6;
	uxlabelstyle(uxlabel(keywin, "note", "Kept on the VM's disk, unencrypted, readable only by you.", Rect(94, y, 446, y+Row)), UXsmall);
	y += Row+4;
	uxlabel(keywin, "ownt", "Budget", Rect(14, y, 90, y+Row));
	ownfield = uxtextfield(keywin, "own", "Budget", Rect(94, y, 174, y+Row), 0);
	shortnum(id, sizeof id, atoi(ownbudget));
	uxsetvalue(ownfield, id);
	uxhandler(ownfield, keyev, nil);
	uxlabelstyle(uxlabel(keywin, "ownnote", "Tokens for one conversation: 750k, 5M. 0 is no limit.", Rect(182, y, 446, y+Row)), UXsmall);
	y += Row+8;
	uxlabel(keywin, "acceptt", "Accept without asking", Rect(14, y, 446, y+Row));
	y += Row+2;
	for(i = 0; i < 2; i++){
		snprint(id, sizeof id, "accept%d", i);
		uxlabel(keywin, id, i ? "Web" : "Commands", Rect(14, y, 90, y+Row));
		snprint(id, sizeof id, "now%d", i);
		now[i] = uxcheckbox(keywin, id, "This session", Rect(94, y, 220, y+Row));
		uxsetvalue(now[i], all[i] ? "on" : "off");
		snprint(id, sizeof id, "ever%d", i);
		ever[i] = uxcheckbox(keywin, id, "All sessions", Rect(230, y, 370, y+Row));
		uxsetvalue(ever[i], always[i] ? "on" : "off");
		uxhandler(now[i], keyev, nil);
		uxhandler(ever[i], keyev, nil);
		y += Row+2;
	}
	uxlabelstyle(uxlabel(keywin, "note2", "Nobody checks what's accepted. A web page could steer it to send your files out.", Rect(14, y, 446, y+Row)), UXsmall);
	y += Row+4;
	keymsg = uxlabel(keywin, "msg", "", Rect(14, y, 446, y+Row));
	y += Row+10;
	keyforget = uxbutton(keywin, "forget", "Forget Both", Rect(14, y, 114, y+Row));
	keycancel = uxbutton(keywin, "done", "Close", Rect(278, y, 358, y+Row));
	keysave = uxbutton(keywin, "save", "Save", Rect(366, y, 446, y+Row));
	uxhandler(keyforget, keyev, nil);
	uxhandler(keycancel, keyev, nil);
	uxhandler(keysave, keyev, nil);
	uxwinhandler(keywin, keyev, nil);
	uxdefault(keywin, keysave);
	keystates();
	uxfocus(keyfield[0]);
}

/* No box is asked about, every time */
static Uxwin	*openwin;
static Uxctl	*openyes, *openno;
static int	level;		/* the access in use */

static void
changed(void)
{
	level = pick(access_, nelem(levels));
	savesettings();
	finish(Restart);
}

static void
openev(Uxev *e, void*)
{
	if(e->type != UXclose && e->type != UXactivate)
		return;
	uxwinclose(openwin);
	openwin = nil;
	if(e->type == UXactivate && e->ctl == openyes)
		changed();
	else
		uxsetchoice(access_, level);
}

static void
opendialog(void)
{
	static char *lines[] = {
		"Commands will run as you, with nothing held back.",
		"They can read your API keys, use the network, and",
		"change or delete anything in this VM.",
		nil,
	};
	Rectangle r;
	char id[16];
	int i;

	if(openwin != nil)
		return;
	r = uxwinrect(win);
	openwin = uxdialog("No box", Rect(r.min.x+60, r.min.y+80, r.min.x+500, r.min.y+224));
	lines[3] = always[Cmds] ? "Your settings accept every command without asking." : "";
	for(i = 0; i < nelem(lines); i++){
		snprint(id, sizeof id, "line%d", i);
		uxlabel(openwin, id, lines[i], Rect(14, 12+i*Row, 430, 12+(i+1)*Row));
	}
	openyes = uxbutton(openwin, "open", "Use No Box", Rect(206, 106, 316, 106+Row));
	openno = uxbutton(openwin, "keep", "Cancel", Rect(326, 106, 426, 106+Row));
	uxhandler(openyes, openev, nil);
	uxhandler(openno, openev, nil);
	uxwinhandler(openwin, openev, nil);
	uxdefault(openwin, openno);
}

/* fetch and install a new version; what it prints goes in the conversation */
static void
updateproc(void *v)
{
	int fd;

	fd = (int)(uintptr)v;
	dup(fd, 1);
	dup(fd, 2);
	close(fd);
	close(0);
	open("/dev/null", OREAD);
	procexecl(nil, "/bin/agentupdate", "agentupdate", nil);
	fprint(1, "can't run agentupdate: %r\n");
	threadexits("exec");
}

static void
update(void)
{
	int p[2];

	if(pipe(p) < 0)
		return;
	say("\n[updating]\n");
	procrfork(updateproc, (void*)(uintptr)p[1], Stack, RFFDG|RFNOTEG);
	proccreate(textproc, (void*)(uintptr)p[0], Stack);
	sleep(100);	/* until it has its copy */
	close(p[1]);
}

static void
action(char *a)
{
	if(strcmp(a, "quit") == 0 || strcmp(a, "close") == 0)
		finish(Quit);
	else if(strcmp(a, "new") == 0)
		finish(Restart);
	else if(strcmp(a, "stop") == 0)
		interrupt();
	else if(strcmp(a, "keys") == 0)
		keydialog();
	else if(strcmp(a, "update") == 0)
		update();
	else
		uxedit(a);
}

static void
appev(Uxev *e, void*)
{
	if(e->type == UXquit)
		finish(Quit);
	else if(e->type == UXaction)
		action(e->action);
}

static void
winev(Uxev *e, void*)
{
	if(e->type == UXresize)
		layout();
	else if(e->type == UXclose)
		finish(Quit);
}

static void
ctlev(Uxev *e, void*)
{
	if(e->ctl == what && e->type == UXsubmit)
		submit();
	else if(e->type == UXvalue && (e->ctl == model || e->ctl == net))
		changed();
	else if(e->type == UXvalue && e->ctl == project){
		/* 9front's source is outside the box */
		if(pick(project, nelem(projects)) == 3 && level == Box)
			uxsetchoice(access_, Workshop);
		changed();
	}else if(e->type == UXvalue && e->ctl == access_){
		if(pick(access_, nelem(levels)) == Open && level != Open)
			opendialog();
		else if(pick(access_, nelem(levels)) != level){
			if(pick(access_, nelem(levels)) == Box && pick(project, nelem(projects)) == 3)
				uxsetchoice(project, 0);
			changed();
		}
	}else if(e->type == UXvalue && e->ctl == budget){
		savesettings();
		setbudget();
	}
	else if(e->type != UXactivate)
		return;
	else if(e->ctl == sendb)
		submit();
	else if(e->ctl == stop)
		interrupt();
	else if(e->ctl == new)
		finish(Restart);
	else if(e->ctl == keys)
		keydialog();
	else if(e->ctl == yes)
		answer("yes\n");
	else if(e->ctl == yesall && state == Ask){
		all[web] = 1;
		say(web ? "[sending every web request in this conversation until you press Stop]\n" :
			"[running every command in this conversation until you press Stop]\n");
		answer("yes\n");
	}else if(e->ctl == no)
		answer("no\n");
}

static void
menus(void)
{
	Uxmenu *m;

	m = uxmenu("file", "File");
	uxitem(m, "new", "New Conversation", "n");
	uxsep(m, "s1");
	uxitem(m, "quit", "Quit", "q");
	m = uxmenu("edit", "Edit");
	uxitem(m, "copy", "Copy", "c");
	uxitem(m, "paste", "Paste", "v");
	uxitem(m, "selectall", "Select All", "a");
	m = uxmenu("agent", "Agent");
	uxitem(m, "stop", "Stop", ".");
	uxsep(m, "s2");
	uxitem(m, "keys", "Settings...", "k");
	uxitem(m, "update", "Update from Laptop", nil);
}

static void
usage(void)
{
	fprint(2, "usage: %s [folder]\n", argv0);
	threadexitsall("usage");
}

static void
mkdirs(void)
{
	static char *d[] = { "%s/lib", "%s/lib/agent" };
	char *s;
	int i;

	for(i = 0; i < nelem(d); i++){
		s = smprint(d[i], home);
		if(access(s, AEXIST) < 0)
			close(create(s, OREAD, DMDIR|(i ? 0700 : 0775)));
		free(s);
	}
}

void
threadmain(int argc, char *argv[])
{
	Rectangle r;
	Uxctl **h, *ctls[14];
	int i;

	ARGBEGIN{
	default:
		usage();
	}ARGEND
	if(argc > 1)
		usage();
	if((home = getenv("home")) == nil)
		home = "/usr/glenda";
	mkdirs();
	folder = argc == 1 ? argv[0] : smprint("%s/play", home);
	if(access(folder, AEXIST) < 0)
		close(create(folder, OREAD, DMDIR|0775));

	uxinit("agent", "Agent");
	uxapphandler(appev, nil);
	menus();
	win = uxwindow("window", "Agent", Rect(0, 0, 640, 500));
	uxwinhandler(win, winev, nil);

	r = Rect(0, 0, 100, Row);
	model = uxpopup(win, "model", "Model");
	uxsetitems(model, modelnames, nelem(modelnames));
	uxsetchoice(model, 0);
	project = uxpopup(win, "project", "Project");
	uxsetitems(project, projects, nelem(projects));
	access_ = uxpopup(win, "access", "Access");
	uxsetitems(access_, levelnames, nelem(levelnames));
	net = uxcheckbox(win, "net", "Network", r);
	budget = uxpopup(win, "budget", "Budget");
	uxsetitems(budget, budgetnames, nelem(budgetnames));
	keys = uxbutton(win, "keys", "Settings", r);
	new = uxbutton(win, "new", "New conversation", r);
	status = uxlabel(win, "status", "", r);
	used = uxlabel(win, "used", "", r);
	uxlabelstyle(used, UXsmall|UXright);
	logview = uxscrollview(win, "logview", r);
	uxscrollbars(logview, UXvbar, 0);
	talk = uxconsole(win, "log", r);
	uxsetparent(talk, logview);
	uxconsraw(talk, 1);
	uxconsvt(talk, nil);	/* for colors: see front.rc */
	question = uxlabel(win, "question", "", r);
	cmdview = uxscrollview(win, "commandview", r);
	uxscrollbars(cmdview, UXvbar, 0);
	cmd = uxconsole(win, "command", r);
	uxsetparent(cmd, cmdview);
	hint = uxlabel(win, "hint", "Or type below what it should do instead.", r);
	uxlabelstyle(hint, UXsmall);
	no = uxbutton(win, "no", "Don't run", r);
	yesall = uxbutton(win, "yesall", "Run all", r);
	yes = uxbutton(win, "yes", "Run it", r);
	what = uxtextfield(win, "what", "Message", r, 0);
	sendb = uxbutton(win, "send", "Send", r);
	stop = uxbutton(win, "stop", "Stop", r);
	ctls[0] = model; ctls[1] = new; ctls[2] = no; ctls[3] = yes;
	ctls[4] = what; ctls[5] = sendb; ctls[6] = stop; ctls[7] = yesall;
	ctls[8] = project; ctls[9] = access_; ctls[10] = net; ctls[11] = budget;
	ctls[12] = keys; ctls[13] = nil;
	for(h = ctls, i = 0; h[i] != nil; i++)
		uxhandler(h[i], ctlev, nil);

	pidc = chancreate(sizeof(ulong), 0);
	proccreate(waitproc, nil, Stack);
	loadsettings();
	level = pick(access_, nelem(levels));
	start();
	uxfocus(what);
	uxmain();
	threadexitsall(nil);
}
