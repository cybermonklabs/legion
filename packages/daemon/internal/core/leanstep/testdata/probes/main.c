#include <lean/lean.h>
#include <stdio.h>

void lean_initialize_runtime_module(void);
lean_object* initialize_cores_Cores_Daemon_WorkflowLink(uint8_t builtin);
lean_object* cores_daemon_workflow_load(lean_object* bytes);
lean_object* cores_daemon_workflow_step(lean_object* run, lean_object* bytes);

/* The Lean step and runtime alone, linked as the Go binary links them, for their size. */
int main(void) {
	lean_initialize_runtime_module();
	lean_object* res = initialize_cores_Cores_Daemon_WorkflowLink(1);
	lean_dec_ref(res);
	lean_io_mark_end_initialization();
	lean_object* run = cores_daemon_workflow_load(lean_alloc_sarray(1, 0, 0));
	printf("empty run decodes: %d\n", !lean_is_scalar(run));
	if (!lean_is_scalar(run)) {
		lean_object* out = cores_daemon_workflow_step(lean_ctor_get(run, 0), lean_alloc_sarray(1, 0, 0));
		printf("empty event decodes: %d\n", !lean_is_scalar(out));
	}
	return 0;
}
