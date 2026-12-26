package daemon
func stopSelectedTaskBeforeLaunch(t *testing.T) {
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats})
	r := newOwnerStepsRig(t, proof, board, 1, config.Project{}, func(r *ownerStepsRig) {
		r.cfg.DispatchTokenBroker = true
	})
	const task = "document"
	artifact := r.document("plan.md", ":::plan_task{#document role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the typed plan = %d %s, want 200", status, body)
	}
	view := func() dispatch.WorkflowSnapshot {
		t.Helper()
		var snapshot dispatch.WorkflowSnapshot
		if err := r.personRead("/api/v2/issues/"+r.key+"/workflow", &snapshot); err != nil {
			t.Fatalf("read the selected Dispatch workflow: %v", err)
		}
		return snapshot
	}
	before := view()
	if before.Plan == nil || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != artifact ||
		before.Plan.Version == nil || *before.Plan.Version != 1 || len(before.Tasks) != 1 ||
		before.Tasks[0].ID != task || before.Tasks[0].Attempt != "" || before.Tasks[0].Cancelled {
		t.Fatalf("the selected workflow = %+v, want the document task selected with no attempt", before)
	}
	stop := func(id string) (int, []byte) {
		t.Helper()
		return r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
			GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, Task: id,
		}, false)
	}
	status, body := stop("obsolete")
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusNotFound || refusal.Code != "TASK_NOT_FOUND" {
		t.Fatalf("stop of absent task = %d %s, %v, want TASK_NOT_FOUND", status, body, err)
	}
	after := view()
	if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) {
		t.Fatalf("the refused stop changed the selected plan or its unstarted task: before %+v, after %+v", before, after)
	}
	if status, body := stop(task); status != http.StatusOK {
		t.Fatalf("stop of selected Dispatch task %s (key %s, plan %s, no attempt) = %d %s, want 200",
			task, before.Tasks[0].Key, before.Plan.ID, status, body)
	}
	stopped := view()
	if !reflect.DeepEqual(stopped.Plan, before.Plan) || len(stopped.Tasks) != 1 {
		t.Fatalf("stopping the selected task changed its plan: %+v", stopped)
	}
	slot := stopped.Tasks[0]
	if slot.Key != before.Tasks[0].Key || slot.Attempt != "" || slot.ClosedAt == nil || slot.ReleaseID == "" || slot.Ready || slot.LaunchReady || slot.Cancelled {
		t.Fatalf("stop did not mute exactly the selected unstarted task: %+v", slot)
	}
	if status, body := stop(task); status != http.StatusOK {
		t.Fatalf("repeat stop = %d %s, want 200", status, body)
	}
	if again := view(); !reflect.DeepEqual(stopped.Tasks, again.Tasks) {
		t.Fatalf("repeat stop changed custody: before %+v, after %+v", stopped.Tasks, again.Tasks)
	}
}
