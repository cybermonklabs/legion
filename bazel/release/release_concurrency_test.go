package release_test

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var production = slot{group: "release-production", capacity: 1}

func TestProductionSlotCoversAllPublishersBeforeAnyBuild(t *testing.T) {
	w := loadWorkflows(t)
	s, _ := w.productionSlot(t, finalPush, nil)
	gates, packageBuilds, calls := w.releaseJobs(t)
	files := slices.Sorted(maps.Values(calls))
	want(t, "release.yaml production concurrency", s, production)
	t.Run("expression evaluator", checkReplayExpressions)
	want(t, "one call per reusable publisher", len(calls), 2)
	wantSlice(t, "reusable publishers", files, []string{infraFile, listenerFile})
	if len(packageBuilds) == 0 {
		t.Fatal("no package version builds in release.yaml")
	}
	if len(gates) == 0 {
		t.Fatal("no read-only tree gate in release.yaml")
	}
	for name := range gates {
		w.assertReadOnly(t, packagesFile, name)
	}
	packageDoc := w.docs[packagesFile]
	roots := maps.Clone(packageBuilds)
	for name := range calls {
		roots[name] = true
	}
	builds := maps.Clone(roots)
	builds["publish"] = true
	builds["worker_image_release"] = true
	for name, job := range packageDoc.Jobs {
		if called(job) == workerFile {
			builds[name] = true
		}
	}
	for _, name := range sortedKeys(builds) {
		t.Run("publisher="+name, func(t *testing.T) {
			upstream := w.upstream(t, name)
			for gate := range gates {
				if upstream[gate] {
					return
				}
			}
			t.Fatalf("publisher %s can start before the tree gate", name)
		})
	}
	for _, file := range files {
		_, called := w.docs[file].On["workflow_call"]
		want(t, file+" reusable trigger", called, true)
	}
	wantSlice(t, "release triggers", sortedKeys(w.docs[packagesFile].On), []string{"push", "status", "workflow_dispatch", "workflow_run"})
	ci := w.docs[ciFile]
	want(t, "one CI job", len(ci.Jobs), 1)
	ciJob := jobNamed(t, ci, "ci")
	if ciJob.Name != "" {
		want(t, "CI check name", ciJob.Name, "ci")
	}
	wantSlice(t, "CI triggers", sortedKeys(ci.On), []string{"pull_request", "push"})
	pr := w.context(t, finalPush.as(-3, "pull_request"), ciFile, nil)
	for _, action := range []string{"opened", "synchronize", "reopened", "ready_for_review"} {
		pr["github"].(object)["event"].(object)["action"] = action
		want(t, "CI receives pull request "+action, receives(t, ci, pr), true)
	}
	want(t, "CI receives a main push", receives(t, ci, w.context(t, finalPush, ciFile, nil)), true)
	for _, run := range []recordedRun{finalPush.on("automation/merge-bot/replay/latest"), nativeCI} {
		want(t, "CI ignores "+run.event+" on "+run.branch, receives(t, ci, w.context(t, run, ciFile, nil)), false)
	}
	repo := newGitReceipts(t, w)
	older, latest := repo.older, repo.newest
	stageIntent := finalPush.at(latest).as(-2, "status")
	stageSlot, stageCtx := w.statusSlot(t, stageIntent, repo.train)
	want(t, "train status cue takes the production slot", stageSlot, s)
	want(t, "train SHA differs from landed SHA", repo.train != latest, true)
	want(t, "train tree equals landed tree", repo.git(t, "rev-parse", repo.train+"^{tree}"), repo.git(t, "rev-parse", latest+"^{tree}"))
	candidateSlot, _ := w.productionSlot(t, candidateReceiver, &candidateBuild)
	want(t, "candidate completion release slot", candidateSlot, slot{})
	manualSlot, manualCtx := w.productionSlot(t, finalDispatch.at(older), nil)
	want(t, "manual dispatch slot", manualSlot, s)
	mergeSlot, _ := w.productionSlot(t, nativeCI, nil)
	want(t, "native merge group does not trigger release", mergeSlot, slot{})
	wrongRefSlot, wrongRefCtx := w.statusSlot(t, stageIntent.on("legion/topic"), repo.train)
	want(t, "off-main status cannot replace a production waiter", wrongRefSlot.group == s.group, false)
	wrongRef := repo.preflight(t, wrongRefCtx, gateEvidence{})
	want(t, "off-main status skips intake", wrongRef.status, "skipped")
	want(t, "off-main status has no pin", expressionText(wrongRef.outputs["release_sha"]), "")
	wantSlice(t, "off-main status reads no evidence", repo.trace(t), nil)
	wantNames(t, w.reachedBuilds(t, wrongRefCtx, gates, builds, wrongRef), nil)
	for _, tc := range []struct {
		name   string
		fields object
	}{
		{"failure", object{"state": "failure"}},
		{"pending", object{"state": "pending"}},
		{"error", object{"state": "error"}},
		{"wrong context", object{"context": "ci"}},
		{"wrong sender", object{"sender": object{"id": fullSuiteStatusActorID + 1}}},
		{"missing sender", object{"sender": object{"id": nil}}},
	} {
		t.Run("status cue="+tc.name, func(t *testing.T) {
			github := stageCtx["github"].(object)
			event := maps.Clone(github["event"].(object))
			maps.Copy(event, tc.fields)
			ctx := with(stageCtx, "github", with(github, "event", event))
			want(t, "GitHub status triggers the workflow", receives(t, packageDoc, ctx), true)
			ignored := w.releaseSlot(t, ctx)
			want(t, "irrelevant status cannot replace a production waiter", ignored.group == s.group, false)
			d := repo.preflight(t, ctx, gateEvidence{})
			want(t, "irrelevant status skips intake", d.status, "skipped")
			wantSlice(t, "irrelevant status reads no evidence", repo.trace(t), nil)
			wantNames(t, w.reachedBuilds(t, ctx, gates, builds, d), nil)
		})
	}
	_, prefixCtx := w.productionSlot(t, prefixPush.at(repo.seed), nil)
	for _, tc := range []struct {
		name string
		ctx  object
		gate *decision
	}{
		{"unfinished train gate", stageCtx, nil}, {"unfinished manual gate", manualCtx, nil},
		{"empty pin", stageCtx, success(nil)}, {"failed gate", stageCtx, &decision{status: "failure"}},
	} {
		t.Run(tc.name, func(t *testing.T) { wantNames(t, w.reachedBuilds(t, tc.ctx, gates, builds, tc.gate), nil) })
	}
	t.Run("untested prefix push", func(t *testing.T) {
		d := repo.preflight(t, prefixCtx, gateEvidence{})
		want(t, "prefix intake result", d.status, "success")
		want(t, "untested prefix receives no pin", expressionText(d.outputs["release_sha"]), "")
		wantSlice(t, "no passing full-suite status or CI receipt for the prefix tree", repo.trace(t), []string{statusKey(repo.seed), trainRefsKey, ciRunsKey})
		wantNames(t, w.reachedBuilds(t, prefixCtx, gates, builds, d), nil)
	})

	t.Run("full-suite statuses", func(t *testing.T) {
		checkFullSuiteStatuses(t, w, repo, gates, roots, builds)
	})
	t.Run("main-push CI completion cue", func(t *testing.T) {
		replayMainCI(t, w, repo, gates, roots, builds)
	})
	t.Run("train status replacing a queued push", func(t *testing.T) {
		replayTrainStatus(t, w, repo, gates, roots, builds)
	})
	t.Run("243 requests while a publisher holds the slot", func(t *testing.T) {
		running := repo.preflight(t, manualCtx, gateEvidence{})
		want(t, "active manual release pin from its main status", running.outputs["release_sha"], any(older))
		wantNames(t, w.reachedBuilds(t, manualCtx, gates, roots, running), roots)
		q := newQueue()
		want(t, "manual release starts", q.enter(manualSlot, finalDispatch.id), "running")
		prefixes := make([]int64, 242)
		for i := range prefixes {
			id := prefixPush.id + int64(i)
			prefixes[i] = id
			prefixSlot, _ := w.productionSlot(t, prefixPush.as(id, prefixPush.event), nil)
			want(t, "prefix slot", prefixSlot, s)
			want(t, "prefix waits", q.enter(prefixSlot, id), "pending")
			wantSlice(t, "sole pending prefix", q.pending[s.group], []int64{id})
		}
		want(t, "final tested arrival waits", q.enter(stageSlot, stageIntent.id), "pending")
		want(t, "manual release still active", q.active[s.group], finalDispatch.id)
		wantSlice(t, "all superseded prefixes cancelled", q.cancelled, prefixes)
		wantPromoted(t, q, s, stageIntent.id)
		admitted := repo.preflight(t, stageCtx, gateEvidence{})
		want(t, "promoted train pins the landed commit", admitted.outputs["release_sha"], any(latest))
		wantNames(t, w.reachedBuilds(t, stageCtx, gates, roots, admitted), roots)
		admittedCtx := with(stageCtx, "needs", gateNeeds(gates, admitted))
		w.assertNoInnerSlot(t, packagesFile, admittedCtx, s, false)
		for name := range calls {
			want(t, name+" receives checked pin", interpolate(t, packageDoc.Jobs[name].With["release_sha"], evaluator{context: admittedCtx}), any(latest))
		}
		wantFinished(t, q, s)
	})
	t.Run("untested replacement and manual rerun", func(t *testing.T) {
		q := newQueue()
		const activePublisher = int64(-10)
		want(t, "publisher still running", q.enter(s, activePublisher), "running")
		verified := finalPush.at(older)
		verifiedSlot, verifiedCtx := w.productionSlot(t, verified, nil)
		onlyOlder := gateEvidence{statuses: map[string][][]object{older: {{passingFullSuiteStatus()}}}}
		want(t, "superseded tested pin", repo.preflight(t, verifiedCtx, onlyOlder).outputs["release_sha"], any(older))
		want(t, "tested arrival waits", q.enter(verifiedSlot, verified.id), "pending")
		stoppedSlot, stoppedCtx := w.productionSlot(t, abortedTip.at(latest), nil)
		want(t, "untested arrival replaces waiter", q.enter(stoppedSlot, abortedTip.id), "pending")
		wantSlice(t, "superseded tested arrival", q.cancelled, []int64{verified.id})
		want(t, "publisher still active", q.active[s.group], activePublisher)
		wantPromoted(t, q, s, abortedTip.id)
		stopped := repo.preflight(t, stoppedCtx, onlyOlder)
		want(t, "untested replacement pin", expressionText(stopped.outputs["release_sha"]), "")
		wantNames(t, w.reachedBuilds(t, stoppedCtx, gates, builds, stopped), nil)
		wantFinished(t, q, s)
		// A rerun keeps the original event SHA instead of capturing the now-untested tip.
		want(t, "manual rerun starts", q.enter(verifiedSlot, verified.id), "running")
		retry := repo.preflight(t, verifiedCtx, onlyOlder)
		want(t, "manual rerun pin", retry.outputs["release_sha"], any(older))
		wantNames(t, w.reachedBuilds(t, verifiedCtx, gates, roots, retry), roots)
	})

	finished := object{"id": overlapDispatch.id, "head_branch": "main", "head_sha": older, "run_attempt": 1, "status": "completed", "conclusion": "success"}
	const terminalName = "Release graph finished"
	want(t, "terminal job name matches the receipt", jobNamed(t, packageDoc, "finished").Name, terminalName)
	marker := object{"id": 2001, "name": terminalName, "status": "completed", "conclusion": "success"}
	for _, tc := range []struct {
		name, source, pin string
		evidence          gateEvidence
	}{
		{"successful same-SHA no-op does not suppress retry", older, older, gateEvidence{finished: finished}},
		{"failed terminal job does not suppress retry", older, older, gateEvidence{finished: finished, marker: with(marker, "conclusion", "failure")}},
		{"same SHA finished every publisher", older, "", gateEvidence{finished: finished, marker: marker}},
		{"finished descendant is not a same-SHA receipt", older, older, gateEvidence{finished: with(finished, "head_sha", latest), marker: marker}},
		{"current run cannot be its own receipt", older, older, gateEvidence{finished: with(finished, "id", overlapPush.id), marker: marker}},
		{"divergent source is not a main pin", repo.divergent, "", gateEvidence{}},
	} {
		t.Run("receipt="+tc.name, func(t *testing.T) {
			_, ctx := w.productionSlot(t, overlapPush.at(tc.source), nil)
			d := repo.preflight(t, ctx, tc.evidence)
			want(t, "automatic intake result", d.status, "success")
			want(t, "prior completion release pin", expressionText(d.outputs["release_sha"]), tc.pin)
			if tc.pin == "" {
				wantNames(t, w.reachedBuilds(t, ctx, gates, builds, d), nil)
			} else {
				wantNames(t, w.reachedBuilds(t, ctx, gates, roots, d), roots)
			}
		})
	}
}

func TestProductionPushAndDispatchOverlap(t *testing.T) {
	w := loadWorkflows(t)
	gates, _, _ := w.releaseJobs(t)
	packages, listener := w.docs[packagesFile], w.docs[listenerFile]
	callerName, caller := oneCall(t, packages, listenerFile)
	for _, order := range [][2]recordedRun{{overlapPush, overlapDispatch}, {overlapDispatch, overlapPush}} {
		first, second := order[0], order[1]
		t.Run(first.event+" then "+second.event, func(t *testing.T) {
			repo := newGitReceipts(t, w)
			q := newQueue()
			type receipt struct {
				id      int64
				version string
			}
			var receipts []receipt
			type request struct {
				run  recordedRun
				slot slot
				ctx  object
			}
			makeRequest := func(run recordedRun) request {
				s, ctx := w.productionSlot(t, run, nil)
				return request{run, s, ctx}
			}
			active, waiting := makeRequest(first.at(repo.older)), makeRequest(second.at(repo.newest))
			start := func(req request) {
				t.Helper()
				gate := repo.preflight(t, req.ctx, gateEvidence{})
				want(t, "overlap release pin", gate.outputs["release_sha"], any(req.run.sha))
				wantNames(t, w.reachedBuilds(t, req.ctx, gates, names{callerName: true}, gate), names{callerName: true})
				callCtx := with(req.ctx, "needs", gateNeeds(gates, gate))
				inputs := workflowInputs(t, listener.On["workflow_call"].Inputs, caller.With, callCtx)
				pin := expressionText(inputs["release_sha"])
				want(t, "Listener pin", pin, req.run.sha)
				github := req.ctx["github"].(object)
				ref, repoName := expressionText(github["ref"]), expressionText(github["repository"])
				refStep := repo.listenerStep(t, "ref", "ref", "")
				_, refOutputs := repo.shellStep(t, refStep, pin, true, map[string]string{"GITHUB_REF": ref, "GITHUB_REPOSITORY": repoName,
					"GITHUB_WORKFLOW_REF": repoName + "/.github/workflows/" + packagesFile + "@" + ref}, object{"inputs": inputs})
				buildCtx := with(with(req.ctx, "inputs", inputs), "needs", object{"ref": success(refOutputs).context()})
				want(t, "Listener build admitted", jobEnabled(t, jobNamed(t, listener, "release_build"), buildCtx), true)
				// The checkout is shallow so the real history step must fetch the preceding release tag.
				repo.git(t, "fetch", "--no-tags", "--depth=1", "origin", pin)
				history := repo.listenerStep(t, "release_build", "", "Fetch the run's history and the legion-envoy-v* tags")
				repo.shellStep(t, history, pin, true, map[string]string{"RELEASE_SHA": pin}, nil)
				receipts = append(receipts, receipt{req.run.id, repo.version(t, pin)})
			}
			arrive := func(req request) string {
				t.Helper()
				want(t, "release.yaml receives overlap arrival", receives(t, packages, req.ctx), true)
				state := q.enter(req.slot, req.run.id)
				if state == "running" {
					start(req)
				}
				return state
			}
			want(t, "first overlap arrival", arrive(active), "running")
			waitingState := arrive(waiting)
			wantSlice(t, "no second version selection before first publish", receipts, []receipt{{first.id, "1.0.1"}})
			want(t, "second overlap arrival", waitingState, "pending")
			repo.tag(t, repo.older, "1.0.1", true)
			const tag = "legion-envoy-v1.0.1"
			firstTag := repo.git(t, "rev-parse", "refs/tags/"+tag)
			want(t, "first tag", firstTag, repo.older)
			// Persist the actual tag in the bare origin; the pending build must fetch it.
			repo.git(t, "--git-dir", repo.origin(), "update-ref", "refs/tags/"+tag, firstTag)
			repo.git(t, "tag", "-d", tag)
			want(t, "first tag is absent locally", repo.git(t, "tag", "--list", tag), "")
			want(t, "first arrival still holds slot", q.active[active.slot.group], first.id)
			wantSlice(t, "first version receipt still alone", receipts, []receipt{{first.id, "1.0.1"}})
			wantSlice(t, "neither overlap arrival cancelled", q.cancelled, nil)
			wantPromoted(t, q, active.slot, second.id)
			start(waiting)
			wantSlice(t, "second build reads first release's tag", receipts, []receipt{{first.id, "1.0.1"}, {second.id, "1.0.2"}})
			repo.tag(t, repo.newest, "1.0.2", true)
			want(t, "original tag unchanged", repo.git(t, "rev-parse", "refs/tags/"+tag), repo.older)
			want(t, "second tag", repo.git(t, "rev-parse", "refs/tags/legion-envoy-v1.0.2"), repo.newest)
			wantFinished(t, q, waiting.slot)
		})
	}
}

func checkFullSuiteStatuses(t *testing.T, w workflows, repo gitReceipts, gates, roots, builds names) {
	t.Helper()
	_, ctx := w.productionSlot(t, finalPush.at(repo.newest), nil)
	mainRead, trainRead := statusKey(repo.newest), statusKey(repo.train)
	pass := passingFullSuiteStatus()
	fail := with(pass, "state", "failure")
	wrongPoster := with(pass, "creator", object{"id": fullSuiteStatusActorID + 1})
	wrongContext := with(pass, "context", "ci")
	probe := func(t *testing.T, evidence gateEvidence, status, pin string, tested any, reads ...string) {
		t.Helper()
		d := repo.preflight(t, ctx, evidence)
		want(t, "automatic intake result", d.status, status)
		want(t, "receiving tree tested", d.steps["check"]["tested"], tested)
		want(t, "receiving SHA pinned", expressionText(d.outputs["release_sha"]), pin)
		wantSlice(t, "receipt reads", repo.trace(t), reads)
		if pin != "" {
			wantNames(t, w.reachedBuilds(t, ctx, gates, roots, d), roots)
		} else {
			wantNames(t, w.reachedBuilds(t, ctx, gates, builds, d), nil)
		}
	}
	t.Run("matching train ref on a later page pins the landed SHA", func(t *testing.T) {
		probe(t, gateEvidence{statuses: map[string][][]object{repo.train: {{pass}}}},
			"success", repo.newest, "true", mainRead, trainRefsKey, trainRead, "releases:success")
	})
	t.Run("main status authorizes exactly its SHA without reading train refs", func(t *testing.T) {
		probe(t, gateEvidence{statuses: map[string][][]object{repo.newest: {{pass}}}},
			"success", repo.newest, "true", mainRead, "releases:success")
	})
	t.Run("different tree and same tree outside the train do not authorize", func(t *testing.T) {
		want(t, "topic SHA differs from the receiving SHA", repo.outside != repo.newest, true)
		want(t, "topic branch has the receiving tree", repo.git(t, "rev-parse", repo.outside+"^{tree}"), repo.git(t, "rev-parse", repo.newest+"^{tree}"))
		probe(t, gateEvidence{statuses: map[string][][]object{repo.earlierTrain: {{pass}}, repo.outside: {{pass}}}},
			"success", "", "false", mainRead, trainRefsKey, trainRead, ciRunsKey)
	})
	for _, tc := range []struct {
		name     string
		pages    [][]object
		blocksCI bool
	}{
		{"no status", [][]object{{}}, false},
		{"only another context passed", [][]object{{wrongContext}}, false},
		{"only another actor passed", [][]object{{wrongPoster}}, false},
		{"poster ID must be numeric", [][]object{{with(pass, "creator", object{"id": expressionText(fullSuiteStatusActorID)})}}, false},
		{"missing poster ID", [][]object{{with(pass, "creator", object{})}}, false},
		{"pending status", [][]object{{with(pass, "state", "pending")}}, true},
		{"errored status", [][]object{{with(pass, "state", "error")}}, true},
		{"missing target URL", [][]object{{with(pass, "target_url", nil)}}, true},
		{"empty target URL", [][]object{{with(pass, "target_url", "")}}, true},
		{"non-HTTPS target URL", [][]object{{with(pass, "target_url", "http://checks.example.invalid/run")}}, true},
		{"malformed HTTPS target URL", [][]object{{with(pass, "target_url", "https://")}}, true},
		{"newer trusted failure invalidates an older trusted pass on a later page", [][]object{{fail}, {pass}}, true},
		{"newer pass from another actor does not override the trusted failure", [][]object{{wrongPoster, fail, pass}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := []string{mainRead, trainRefsKey, trainRead}
			if !tc.blocksCI {
				reads = append(reads, ciRunsKey)
			}
			probe(t, gateEvidence{statuses: map[string][][]object{repo.train: tc.pages}}, "success", "", "false", reads...)
		})
	}
	t.Run("non-array status page fails without a pin", func(t *testing.T) {
		probe(t, gateEvidence{statuses: map[string][][]object{repo.newest: {nil}}},
			"failure", "", nil, mainRead)
	})
	t.Run("latest trusted status can pass after a failure and ignores newer unrelated reports", func(t *testing.T) {
		probe(t, gateEvidence{statuses: map[string][][]object{repo.train: {{with(wrongPoster, "state", "failure"), with(wrongContext, "state", "failure")}, {pass, fail}}}},
			"success", repo.newest, "true", mainRead, trainRefsKey, trainRead, "releases:success")
	})
	t.Run("trusted receiving failure cannot be overridden by a passing train status", func(t *testing.T) {
		probe(t, gateEvidence{statuses: map[string][][]object{repo.newest: {{fail}}, repo.train: {{pass}}}},
			"success", "", "false", mainRead)
	})
	t.Run("same-tree commit outside main is not a receiving SHA", func(t *testing.T) {
		_, offMain := w.productionSlot(t, finalPush.at(repo.outside), nil)
		d := repo.preflight(t, offMain, gateEvidence{statuses: map[string][][]object{repo.outside: {{pass}}, repo.newest: {{pass}}}})
		want(t, "off-main intake result", d.status, "success")
		want(t, "off-main check emits no output", len(d.steps["check"]), 0)
		want(t, "off-main SHA receives no pin", expressionText(d.outputs["release_sha"]), "")
		wantSlice(t, "off-main SHA reads no statuses", repo.trace(t), nil)
		wantNames(t, w.reachedBuilds(t, offMain, gates, builds, d), nil)
	})
	t.Run("manual release fails without trusted evidence", func(t *testing.T) {
		_, manual := w.productionSlot(t, finalDispatch.at(repo.newest), nil)
		d := repo.preflight(t, manual, gateEvidence{statuses: map[string][][]object{repo.newest: {{wrongContext}}}})
		want(t, "manual intake result", d.status, "failure")
		want(t, "no release pin", expressionText(d.outputs["release_sha"]), "")
		wantSlice(t, "partial CI status does not count as release evidence", repo.trace(t), []string{mainRead, trainRefsKey, trainRead, ciRunsKey})
		wantNames(t, w.reachedBuilds(t, manual, gates, builds, d), nil)
	})
}

func replayTrainStatus(t *testing.T, w workflows, repo gitReceipts, gates, roots, builds names) {
	t.Helper()
	moved := finalPush.at(repo.newest).as(-8, "status")
	movedSlot, movedCtx := w.statusSlot(t, moved, repo.earlierTrain)
	pass := passingFullSuiteStatus()
	holder := finalPush.at(repo.seed).as(-9, "push")
	holderSlot, _ := w.productionSlot(t, holder, nil)
	for _, tc := range []struct {
		name, push, pin, tested string
		statuses                map[string][][]object
		reads                   []string
	}{
		{"tested receiver", repo.newest, repo.newest, "true", map[string][][]object{repo.earlierTrain: {{pass}}, repo.newest: {{pass}}},
			[]string{statusKey(repo.newest), "releases:success"}},
		{"untested receiver", repo.older, "", "false", map[string][][]object{repo.earlierTrain: {{pass}}},
			[]string{statusKey(repo.newest), trainRefsKey, statusKey(repo.train), ciRunsKey}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			push := finalPush.at(tc.push)
			pushSlot, pushCtx := w.productionSlot(t, push, nil)
			evidence := gateEvidence{statuses: tc.statuses}
			control := repo.preflight(t, pushCtx, evidence)
			want(t, "queued push independently qualifies", control.outputs["release_sha"], any(push.sha))
			wantNames(t, w.reachedBuilds(t, pushCtx, gates, roots, control), roots)
			q := newQueue()
			want(t, "holder starts", q.enter(holderSlot, holder.id), "running")
			want(t, "push waits", q.enter(pushSlot, push.id), "pending")
			want(t, "train status replaces push", q.enter(movedSlot, moved.id), "pending")
			wantSlice(t, "cancelled push", q.cancelled, []int64{push.id})
			want(t, "holder still active", q.active[holderSlot.group], holder.id)
			wantPromoted(t, q, holderSlot, moved.id)
			d := repo.preflight(t, movedCtx, evidence)
			want(t, "promoted status-triggered run finishes intake", d.status, "success")
			want(t, "promoted status-triggered run pin", expressionText(d.outputs["release_sha"]), tc.pin)
			want(t, "receiving tree independently tested", d.steps["check"]["tested"], any(tc.tested))
			wantSlice(t, "only read evidence for the receiving tree", repo.trace(t), tc.reads)
			if tc.pin == "" {
				wantNames(t, w.reachedBuilds(t, movedCtx, gates, builds, d), nil)
			} else {
				wantNames(t, w.reachedBuilds(t, movedCtx, gates, roots, d), roots)
			}
			wantFinished(t, q, movedSlot)
		})
	}
}

func replayMainCI(t *testing.T, w workflows, repo gitReceipts, gates, roots, builds names) {
	t.Helper()
	source := nativeCI.on("main").at(repo.newest).as(2101, "push")
	receiver := finalPush.at(repo.newest).as(-11, "workflow_run")
	s, ctx := w.productionSlot(t, receiver, &source)
	want(t, "exact main push CI completion enters the production queue", s, production)
	noStatuses := map[string][][]object{}
	reads := []string{statusKey(repo.newest), trainRefsKey, statusKey(repo.train), ciRunsKey}

	withoutReceipt := repo.preflight(t, ctx, gateEvidence{statuses: noStatuses})
	want(t, "unverified CI completion finishes intake without publishing", withoutReceipt.status, "success")
	want(t, "a completion cue alone is not release evidence", expressionText(withoutReceipt.outputs["release_sha"]), "")
	wantSlice(t, "look for separate evidence", repo.trace(t), reads)
	wantNames(t, w.reachedBuilds(t, ctx, gates, builds, withoutReceipt), nil)

	// A fresh API receipt need not be the run named by the wake-up event.
	const receiptID = 2102
	evidence := gateEvidence{
		statuses: noStatuses,
		ciRun: object{
			"id": receiptID, "event": "push", "path": ".github/workflows/ci.yaml", "head_branch": "main",
			"head_sha": repo.newest, "head_commit": object{"id": repo.newest, "tree_id": repo.git(t, "rev-parse", repo.newest+"^{tree}")},
			"repository": object{"full_name": repository}, "head_repository": object{"full_name": repository},
			"run_number": 7, "run_attempt": 2, "status": "completed", "conclusion": "success",
		},
		ciJob: object{
			"id": 2103, "run_id": receiptID, "run_attempt": 2, "name": "ci", "head_sha": repo.newest, "head_branch": "main",
			"status": "completed", "conclusion": "success",
		},
	}
	verified := repo.preflight(t, ctx, evidence)
	want(t, "independent CI receipt pins the receiving SHA", verified.outputs["release_sha"], any(repo.newest))
	wantNames(t, w.reachedBuilds(t, ctx, gates, roots, verified), roots)
	wantSlice(t, "check the latest CI attempt again after reading its jobs", repo.trace(t),
		append(reads, jobsKey(receiptID, 2), ciRunsKey, "releases:success"))

	for _, tc := range []struct {
		name, field string
		value       any
		received    bool
	}{
		{"pull request", "event", "pull_request", true},
		{"other workflow path", "path", ".github/workflows/other.yaml", true},
		{"fork", "head_repository", object{"full_name": "fork/legion"}, true},
		{"older main SHA", "head_sha", repo.older, true},
		{"failed CI", "conclusion", "failure", true},
		{"other branch", "head_branch", "legion/topic", false},
		{"requested", "", "requested", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := ctx["github"].(object)
			event := github["event"].(object)
			if tc.field == "" {
				event = with(event, "action", tc.value)
			} else {
				event = with(event, "workflow_run", with(event["workflow_run"].(object), tc.field, tc.value))
			}
			badCtx := with(ctx, "github", with(github, "event", event))
			want(t, "event delivery under the workflow trigger", receives(t, w.docs[packagesFile], badCtx), tc.received)
			want(t, "irrelevant completion cannot replace a production waiter", w.releaseSlot(t, badCtx).group == s.group, false)
			skipped := repo.preflight(t, badCtx, evidence)
			want(t, "irrelevant completion skips intake", skipped.status, "skipped")
			wantSlice(t, "skipped intake reads no evidence", repo.trace(t), nil)
			wantNames(t, w.reachedBuilds(t, badCtx, gates, builds, skipped), nil)
		})
	}
}

func TestRealOffMainCandidateReceiverHasNoProductionSlot(t *testing.T) {
	w := loadWorkflows(t)
	doc := w.docs[candidateFile]
	job := jobNamed(t, doc, "listener")
	listenerCtx := w.context(t, candidateBuild, listenerFile, nil)
	want(t, "Listener accepts off-main build", receives(t, w.docs[listenerFile], listenerCtx), true)
	ctx := w.context(t, candidateReceiver, candidateFile, &candidateBuild)
	want(t, "candidate receives Listener completion", receives(t, doc, ctx), true)
	want(t, "candidate Listener job enabled", jobEnabled(t, job, ctx), true)
	want(t, "receiving ref", ctx["github"].(object)["ref"], any("refs/heads/main"))
	want(t, "receiving SHA differs from candidate SHA", candidateReceiver.sha != candidateBuild.sha, true)
	e := evaluator{context: ctx}
	download := oneStep(t, job, "download-artifact", func(step workflowStep) bool { return strings.HasPrefix(step.Uses, "actions/download-artifact@") })
	want(t, "candidate artifact source run", interpolate(t, download.With["run-id"], e), any(candidateBuild.id))
	want(t, "candidate artifact source SHA", interpolate(t, job.Env["HEAD_SHA"], e), any(candidateBuild.sha))
	bad := candidateBuild.ended("failure")
	want(t, "candidate job can consume main dispatch", jobEnabled(t, job, w.context(t, candidateReceiver, candidateFile, &overlapDispatch)), false)
	want(t, "candidate job can consume failed dispatch", jobEnabled(t, job, w.context(t, candidateReceiver, candidateFile, &bad)), false)
	prod, _ := w.productionSlot(t, finalPush, nil)
	if prod.group == production.group {
		q := newQueue()
		want(t, "production starts", q.enter(prod, finalPush.id), "running")
		for _, holder := range []struct {
			raw any
			ctx object
		}{{w.docs[listenerFile].Concurrency, listenerCtx}, {doc.Concurrency, ctx}, {job.Concurrency, ctx}} {
			candidate := readSlot(t, holder.raw, holder.ctx)
			want(t, "candidate does not wait for production", q.enter(candidate, candidateReceiver.id), "running")
			want(t, "candidate does not cancel production", q.active[prod.group], finalPush.id)
		}
	}
}

func TestTakenTagRefusalAndFreshVersionUseGitState(t *testing.T) {
	repo := newGitReceipts(t, loadWorkflows(t))
	want(t, "older version selection", repo.version(t, repo.older), "1.0.1")
	stale := repo.version(t, repo.newest)
	want(t, "newer version while tag is absent", stale, "1.0.1")
	repo.tag(t, repo.older, "1.0.1", true)
	want(t, "tag refuses a version taken by the earlier commit", repo.tag(t, repo.newest, stale, false), 1)
	want(t, "taken tag unchanged", repo.git(t, "rev-parse", "legion-envoy-v1.0.1"), repo.older)
	const nextTag = "legion-envoy-v1.0.2"
	log, status := repo.command(t, false, map[string]string{"GITHUB_SHA": repo.newest, "RELEASE_SHA": repo.older},
		"/bin/bash", filepath.Join(repo.w.root, ".github", "scripts", "release-push.sh"), "tag", "1.0.2", nextTag)
	want(t, "a checked pin different from the run source cannot create a tag", status, 1)
	want(t, "pin mismatch is reported", strings.Contains(log, "RELEASE_SHA does not match GITHUB_SHA"), true)
	want(t, "no tag written for a mismatched pin", repo.git(t, "tag", "--list", nextTag), "")
	want(t, "fresh version selection", repo.version(t, repo.newest), "1.0.2")
	repo.tag(t, repo.newest, "1.0.2", true)
	want(t, "new tag names newer commit", repo.git(t, "rev-parse", nextTag), repo.newest)
}

func TestRealLatestGuardRejectsLateOlderAndDivergentImages(t *testing.T) {
	repo := newGitReceipts(t, loadWorkflows(t))
	want(t, "older main build advances seed", repo.latest(t, repo.older, repo.seed), promotion{repo.older, ownDigest})
	want(t, "newer main build advances older", repo.latest(t, repo.newest, repo.older), promotion{repo.newest, ownDigest})
	want(t, "late older build cannot move latest back", repo.latest(t, repo.older, repo.newest), promotion{})
	want(t, "divergent build cannot move latest", repo.latest(t, repo.divergent, repo.newest), promotion{})
}
