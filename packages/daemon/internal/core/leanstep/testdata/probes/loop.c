#include <lean/lean.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

static double cpu_us(void) {
	struct timespec ts;
	clock_gettime(CLOCK_THREAD_CPUTIME_ID, &ts);
	return ts.tv_sec * 1e6 + ts.tv_nsec / 1e3;
}

void lean_initialize_runtime_module(void);
lean_object* initialize_cores_Cores_Daemon_WorkflowLink(uint8_t builtin);
lean_object* cores_daemon_workflow_load(lean_object* bytes);
lean_object* cores_daemon_workflow_step(lean_object* run, lean_object* bytes);
lean_object* cores_daemon_workflow_roundtrip(uint32_t kind, lean_object* bytes);

static unsigned char* slurp(const char* path, size_t* n) {
	FILE* f = fopen(path, "rb");
	if (!f) { perror(path); exit(1); }
	fseek(f, 0, SEEK_END);
	*n = (size_t)ftell(f);
	fseek(f, 0, SEEK_SET);
	unsigned char* b = malloc(*n);
	if (fread(b, 1, *n, f) != *n) { perror("read"); exit(1); }
	fclose(f);
	return b;
}

static lean_object* bytes(const unsigned char* p, size_t n) {
	lean_object* b = lean_alloc_sarray(1, n, n);
	memcpy(lean_sarray_cptr(b), p, n);
	return b;
}

static long rss_kb(void) {
	FILE* f = fopen("/proc/self/status", "r");
	char line[256];
	long kb = -1;
	while (fgets(line, sizeof line, f))
		if (strncmp(line, "VmRSS:", 6) == 0) kb = atol(line + 6);
	fclose(f);
	return kb;
}

// usage: loop <dir> <mode: load|step|rtrun|rtevent> <iterations>
int main(int argc, char** argv) {
	char path[4096];
	size_t nr, ne;
	snprintf(path, sizeof path, "%s/run.bin", argv[1]);
	unsigned char* run = slurp(path, &nr);
	snprintf(path, sizeof path, "%s/ev.bin", argv[1]);
	unsigned char* ev = slurp(path, &ne);
	const char* mode = argv[2];
	long iters = atol(argv[3]);
	lean_initialize_runtime_module();
	lean_object* res = initialize_cores_Cores_Daemon_WorkflowLink(1);
	lean_dec_ref(res);
	lean_io_mark_end_initialization();
	long before = rss_kb();
	double began = cpu_us();
	for (long i = 0; i < iters; i++) {
		if (strcmp(mode, "rtrun") == 0 || strcmp(mode, "rtevent") == 0) {
			lean_object* o = strcmp(mode, "rtrun") == 0 ? cores_daemon_workflow_roundtrip(3, bytes(run, nr))
			                                            : cores_daemon_workflow_roundtrip(1, bytes(ev, ne));
			if (lean_is_scalar(o)) { puts("does not decode"); return 1; }
			lean_dec(o);
			continue;
		}
		lean_object* loaded = cores_daemon_workflow_load(bytes(run, nr));
		if (lean_is_scalar(loaded)) { puts("run does not decode"); return 1; }
		if (strcmp(mode, "load") == 0) { lean_dec(loaded); continue; }
		lean_object* st = lean_ctor_get(loaded, 0);
		lean_inc(st);
		lean_dec(loaded);
		lean_object* r = cores_daemon_workflow_step(st, bytes(ev, ne));
		if (lean_is_scalar(r)) { puts("event does not decode"); return 1; }
		lean_dec(r);
	}
	double took = cpu_us() - began;
	long after = rss_kb();
	printf("%-8s x %ld (run %zu B, event %zu B): rss %ld -> %ld kB, %.0f B per call, %.1f us CPU per call\n", mode, iters, nr, ne, before,
	       after, (after - before) * 1024.0 / (double)iters, took / (double)iters);
	return 0;
}
