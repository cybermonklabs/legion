#include <lean/lean.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

void lean_initialize_runtime_module(void);

static long rss_kb(void) {
	FILE* f = fopen("/proc/self/status", "r");
	char line[256];
	long kb = -1;
	while (fgets(line, sizeof line, f))
		if (strncmp(line, "VmRSS:", 6) == 0) kb = atol(line + 6);
	fclose(f);
	return kb;
}

// A List UInt8 of n elements, as Wire.put builds it.
static lean_object* list(size_t n) {
	lean_object* l = lean_box(0);
	for (size_t i = 0; i < n; i++) {
		lean_object* c = lean_alloc_ctor(1, 2, 0);
		lean_ctor_set(c, 0, lean_box(i & 0xff));
		lean_ctor_set(c, 1, l);
		l = c;
	}
	return l;
}

// usage: mk <mode: list|array_mk|byte_array_mk|byte_array_data> <n> <iterations>
// Each mode builds its input, calls the runtime function named, and drops the result.
int main(int argc, char** argv) {
	const char* mode = argv[1];
	size_t n = (size_t)atol(argv[2]);
	long iters = atol(argv[3]);
	lean_initialize_runtime_module();
	lean_io_mark_end_initialization();
	long before = rss_kb();
	for (long i = 0; i < iters; i++) {
		lean_object* l = list(n);
		if (strcmp(mode, "list") == 0) { lean_dec(l); continue; }
		lean_object* a = lean_array_mk(l);
		if (strcmp(mode, "array_mk") == 0) { lean_dec(a); continue; }
		lean_object* b = lean_byte_array_mk(a);
		if (strcmp(mode, "byte_array_mk") == 0) { lean_dec(b); continue; }
		lean_object* d = lean_byte_array_data(b);
		lean_dec(d);
	}
	long after = rss_kb();
	printf("%-16s n=%zu x %ld: rss %ld -> %ld kB, %.0f B per call\n", mode, n, iters, before, after,
	       (after - before) * 1024.0 / (double)iters);
	return 0;
}
