/*
 * df: how much room is left on the disk.
 * 9front's hjfs can say, but prints it over whatever is on the screen.
 * This reads the disk, never writes, and counts the free blocks itself.
 * What was written in the last few seconds may not be counted yet.
 *
 * Copyright (c) 2026 0x64616e6e <daniel@este.systems>. MIT license.
 */
#include <u.h>
#include <libc.h>

enum {
	/* from hjfs's dat.h */
	Block = 4096,
	Magic = 0x6E0DE51C,
	Perblock = (Block-1)/3,	/* counts in a block of them, 3 bytes each */
	Nread = 64,
};

uvlong
get(uchar *p, int n)
{
	uvlong v;

	for(v = 0; n > 0; n--)
		v = v<<8 | p[n-1];
	return v;
}

char*
size(uvlong blocks)
{
	double mb;

	mb = blocks*(Block/1048576.0);
	return mb >= 1024 ? smprint("%.1f GB", mb/1024) : smprint("%.0f MB", mb);
}

int
df(char *f)
{
	static uchar b[Nread*Block];
	uvlong total, free, q, end;
	uchar *p;
	int fd, i, j, n;

	if((fd = open(f, OREAD)) < 0)
		return 0;
	/* each block begins with a byte that says what it is */
	if(pread(fd, b, Block, 0) != Block || get(b+1, 4) != Magic){
		close(fd);
		return 0;
	}
	total = get(b+5, 8);
	q = get(b+13, 8);
	end = get(b+21, 8);
	free = 0;
	for(; q < end; q += n){
		n = end-q < Nread ? end-q : Nread;
		if(pread(fd, b, n*Block, q*Block) != n*Block){
			fprint(2, "df: can't read %s: %r\n", f);
			close(fd);
			return 1;
		}
		for(i = 0; i < n; i++)
			for(p = b+i*Block+1, j = 0; j < Perblock; j++, p += 3)
				if(p[0] == 0 && p[1] == 0 && p[2] == 0)
					free++;
	}
	close(fd);
	if(total == 0 || free > total){
		fprint(2, "df: %s makes no sense to me\n", f);
		return 1;
	}
	print("%-16s %9s free of %s (%d%% used)\n", f, size(free), size(total),
		(int)((total-free)*100/total));
	return 1;
}

void
main(int, char**)
{
	Dir *d, *e;
	char *s, *f;
	int fd, n, m, i, j, found;

	found = 0;
	if((fd = open("/dev", OREAD)) < 0)
		sysfatal("can't read /dev: %r");
	n = dirreadall(fd, &d);
	close(fd);
	for(i = 0; i < n; i++){
		if(strncmp(d[i].name, "sd", 2) != 0 || !(d[i].mode & DMDIR))
			continue;
		s = smprint("/dev/%s", d[i].name);
		if((fd = open(s, OREAD)) < 0)
			continue;
		m = dirreadall(fd, &e);
		close(fd);
		for(j = 0; j < m; j++)
			if(strncmp(e[j].name, "fs", 2) == 0){
				f = smprint("%s/%s", s, e[j].name);
				found |= df(f);
			}
	}
	if(!found)
		sysfatal("no hjfs disk that you can read; I don't know other kinds");
	exits(nil);
}
