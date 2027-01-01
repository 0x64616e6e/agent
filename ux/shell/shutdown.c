/*
 * shutdown: ask, then turn the computer off safely.
 * What's unsaved in edit is kept: edit offers it again next time.
 *
 * Copyright (c) 2026 0x64616e6e <daniel@este.systems>. MIT license.
 */
#include <u.h>
#include <libc.h>
#include <draw.h>
#include <event.h>
#include <keyboard.h>

typedef struct Button Button;
struct Button { char *key, *what; Rectangle r; };

Button b[] = { {"Enter", "Shut down"}, {"R", "Restart"}, {"Esc", "Cancel"} };
char *text[] = {
	"Shut down the computer?",
	"",
	"Save your work first. Programs that are running will stop.",
};
Image *bar;

void
eresized(int new)
{
	Rectangle r;
	Point q;
	int i, w, lh;

	if(new && getwindow(display, Refnone) < 0)
		exits("window");
	lh = font->height;
	draw(screen, screen->r, display->white, nil, ZP);
	q = addpt(screen->r.min, Pt(16, 14));
	for(i = 0; i < nelem(text); i++){
		string(screen, q, display->black, ZP, font, text[i]);
		q.y += lh+2;
	}
	q.y = screen->r.max.y-lh-20;
	for(i = 0; i < nelem(b); i++){
		w = stringwidth(font, b[i].key)+8;
		r = Rect(q.x, q.y, q.x+w+stringwidth(font, b[i].what)+14, q.y+lh+8);
		b[i].r = r;
		draw(screen, r, bar, nil, ZP);
		draw(screen, Rect(r.min.x, r.min.y, r.min.x+w, r.max.y), display->black, nil, ZP);
		string(screen, addpt(r.min, Pt(4, 4)), display->white, ZP, font, b[i].key);
		string(screen, addpt(r.min, Pt(w+7, 4)), display->black, ZP, font, b[i].what);
		border(screen, r, 1, display->black, ZP);
		q.x = r.max.x+12;
	}
	flushimage(display, 1);
}

/* have every edit put its unsaved text away, as when its window is closed */
void
keepedits(void)
{
	Dir *d;
	char f[64], s[128];
	int fd, n, i, k, any;

	if((fd = open("/proc", OREAD)) < 0)
		return;
	n = dirreadall(fd, &d);
	close(fd);
	any = 0;
	for(i = 0; i < n; i++){
		snprint(f, sizeof f, "/proc/%s/status", d[i].name);
		if((fd = open(f, OREAD)) < 0)
			continue;
		k = read(fd, s, sizeof s-1);
		close(fd);
		if(k < 28)
			continue;
		s[k] = 0;
		if(strncmp(s, "edit ", 5) != 0)
			continue;
		if(postnote(PNPROC, atoi(d[i].name), "hangup") >= 0)
			any = 1;
	}
	if(any)
		sleep(1500);
}

/* the window; how it ends is the answer */
void
ask(void)
{
	Event e;
	int fd, i, down;

	if((fd = open("/dev/ux/ctl", OWRITE)) >= 0){
		fprint(fd, "chrome on");
		close(fd);
	}
	if(initdraw(nil, nil, "Shut Down") < 0)
		sysfatal("can't open the window: %r");
	bar = allocimage(display, Rect(0,0,1,1), screen->chan, 1, 0xEEEEEEFF);
	if(bar == nil)
		sysfatal("no memory for colors");
	einit(Emouse|Ekeyboard);
	eresized(0);
	down = 1;	/* a button still held from the menu isn't an answer */
	for(;;)
		switch(event(&e)){
		case Ekeyboard:
			switch(e.kbdc){
			case '\n':
			case '\r':
				exits("halt");
			case 'r':
			case 'R':
				exits("restart");
			case Kesc:
			case 'c':
			case 'C':
			case 'q':
			case 'n':
			case Kdel:
				exits(nil);
			}
			break;
		case Emouse:
			if(!(e.mouse.buttons & 1)){
				down = 0;
				break;
			}
			if(down)
				break;
			down = 1;
			for(i = 0; i < nelem(b); i++)
				if(ptinrect(e.mouse.xy, b[i].r)){
					exits(i == 0 ? "halt" : i == 1 ? "restart" : nil);
				}
			break;
		}
}

void
main(int, char**)
{
	Waitmsg *w;
	int restart;

	/*
	 * The question is asked by a process of its own, so that when it's
	 * gone the window shows how the shutting down goes.
	 */
	switch(rfork(RFPROC|RFFDG)){
	case -1:
		sysfatal("rfork: %r");
	case 0:
		ask();
	}
	if((w = wait()) == nil)
		exits("wait");
	restart = strstr(w->msg, "restart") != nil;
	if(!restart && strstr(w->msg, "halt") == nil)
		exits(w->msg);
	keepedits();
	print("Shutting down. This takes a few seconds.\n");
	if(restart)
		execl("/bin/rc", "rc", "/rc/bin/fshalt", "-r", nil);
	else
		execl("/bin/rc", "rc", "/rc/bin/fshalt", nil);
	sysfatal("can't run fshalt: %r");
}
