#include <lean/lean.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

void lean_initialize_runtime_module(void);
lean_object* lean_string_to_utf8(lean_object* s);

static long rss_kb(void) {
	FILE* f = fopen("/proc/self/status", "r");
	char line[256];
	long kb = -1;
	while (fgets(line, sizeof line, f))
		if (strncmp(line, "VmRSS:", 6) == 0) kb = atol(line + 6);
	fclose(f);
	return kb;
}

// usage: utf8 <mode: consumed|caller_dec> <iterations>
// consumed: treats lean_string_to_utf8 as taking the string owned, as the compiled Codec does (the
// string is not released after the call). caller_dec: releases the string after the call.
int main(int argc, char** argv) {
	int caller_dec = strcmp(argv[1], "caller_dec") == 0;
	long iters = atol(argv[2]);
	lean_initialize_runtime_module();
	lean_io_mark_end_initialization();
	long before = rss_kb();
	for (long i = 0; i < iters; i++) {
		lean_object* s = lean_mk_string("LEG-7/a/1/implementer/1 and some more text to make it longer");
		lean_object* b = lean_string_to_utf8(s);
		lean_dec(b);
		if (caller_dec) lean_dec(s);
	}
	long after = rss_kb();
	printf("%-10s x %ld: rss %ld -> %ld kB, %.0f B per call\n", argv[1], iters, before, after, (after - before) * 1024.0 / (double)iters);
	return 0;
}
