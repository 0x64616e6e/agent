# Add Shut Down to the desktop's own menu, in 9/UX's rio/uxbar.c.
/mkitem\("rio\.exit"/ && !a {
	print "\t*l = mkitem(\"rio.halt\", \"Shut Down…\", 0);"
	print "\tl = &(*l)->next;"
	a = 1
}
/strcmp\(i->action, "rio\.exit"\) == 0/ && !b {
	print "\tif(strcmp(i->action, \"rio.halt\") == 0){"
	print "\t\tstatic char *av[] = { \"shutdown\", nil };"
	print "\t\tRectangle r;"
	print ""
	print "\t\tr.min = addpt(screen->r.min, Pt((Dx(screen->r)-520)/2, Dy(screen->r)/3));"
	print "\t\tr.max = addpt(r.min, Pt(520, 130));"
	print "\t\tnew(allocwindow(wscreen, r, Refbackup, DNofill), FALSE, FALSE, 0, nil, \"/bin/shutdown\", av);"
	print "\t\treturn;"
	print "\t}"
	b = 1
}
{ print }
END { if(!a || !b) exit "no place for it" }
