package release_test

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

var production = slot{group: "release-production", capacity: 1}

func baselineWindow(t *testing.T, w workflows) string {
	t.Helper()
	doc := w.docs[listenerFile]
	q := newQueue()
	repo := newGitReceipts(t, w)
	var versions []string
	var publishing []slot
	for _, run := range []recordedRun{overlapDispatch.at(repo.older), overlapPush.at(repo.newest)} {
		ctx := w.context(t, run, listenerFile, nil)
		want(t, "Listener receives arrival", receives(t, doc, ctx), true)
		want(t, "Listener workflow arrival", q.enter(readSlot(t, doc.Concurrency, ctx), run.id), "running")
		build := jobNamed(t, doc, "release_build")
		known := object{"ref": success(object{"main": "true"}).context(), "tree_tested": success(object{"tested": "true"}).context()}
		deps := object{}
		for _, dep := range build.Needs {
			if known[dep] == nil {
				t.Fatalf("unmodelled Listener baseline dependency %s", dep)
			}
			deps[dep] = known[dep]
		}
		want(t, "Listener build enabled", jobEnabled(t, build, with(ctx, "needs", deps)), true)
		want(t, "Listener build arrival", q.enter(readSlot(t, build.Concurrency, ctx), run.id), "running")
		versions = append(versions, repo.version(t, run.sha))
		publish := jobNamed(t, doc, "release_publish")
		deps = object{}
		for _, dep := range publish.Needs {
			deps[dep] = known[dep]
			if deps[dep] == nil {
				deps[dep] = success(nil).context()
			}
		}
		ctx["needs"] = deps
		want(t, "Listener publisher enabled", jobEnabled(t, publish, ctx), true)
		publishing = append(publishing, readSlot(t, publish.Concurrency, ctx))
	}
	wantSlice(t, "versions selected before publication", versions, []string{"1.0.1", "1.0.1"})
	if publishing[0].group == "" {
		t.Fatal("release.yaml does not hold the production slot; Listener has no publish-only group either")
	}
	want(t, "Listener publish slots", publishing[0], publishing[1])
	want(t, "first publish arrival", q.enter(publishing[0], overlapDispatch.id), "running")
	want(t, "second publish arrival", q.enter(publishing[1], overlapPush.id), "pending")
	return fmt.Sprintf("Listener arrivals %d and %d both selected versions %v before the publish-only group %q", overlapDispatch.id, overlapPush.id, versions, publishing[0].group)
}

func TestProductionSlotCoversAllPublishersBeforeAnyBuild(t *testing.T) {
	w := loadWorkflows(t)
	s, finalCtx := w.productionSlot(t, finalDispatch, nil, nil)
	gates, native, calls := w.releaseJobs(t)
	files := slices.Sorted(maps.Values(calls))
	if (!slices.Contains(files, listenerFile) || !slices.Contains(files, infraFile)) && s != production {
		t.Fatalf("%s; release.yaml does not hold the production slot for all three publishers", baselineWindow(t, w))
	}
	want(t, "release.yaml production concurrency", s, production)
	t.Run("expression evaluator", checkReplayExpressions)
	want(t, "one call per reusable publisher", len(calls), 2)
	wantSlice(t, "reusable publishers", files, []string{infraFile, listenerFile})
	if len(native) == 0 {
		t.Fatal("no native package version builds in release.yaml")
	}
	if len(gates) == 0 {
		t.Fatal("no read-only tree gate in release.yaml")
	}
	for name := range gates {
		w.assertReadOnly(t, packagesFile, name)
	}
	packageDoc := w.docs[packagesFile]
	jobNamed(t, packageDoc, "publish")
	roots := maps.Clone(native)
	for name := range calls {
		roots[name] = true
	}
	builds := maps.Clone(roots)
	builds["publish"] = true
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
	admission := w.docs[arrivalFile]
	gateName, _ := oneCall(t, admission, treeGateFile)
	w.assertReadOnly(t, arrivalFile, gateName)
	stageIntent := finalPush.as(-2, "workflow_run")
	bypassIntent := bypassPush.as(-3, "workflow_dispatch")
	stageCtx := w.arrivalContext(t, stageIntent, &stage)
	bypassSlot, bypassCtx := w.productionSlot(t, bypassIntent, nil, nil)
	want(t, "staging SHA differs from landed SHA", stageIntent.sha != stage.sha, true)
	want(t, "prefix and shared trees differ", prefixTree != sharedTree, true)
	want(t, "admission receives staging completion", receives(t, admission, stageCtx), true)
	repo := newGitReceipts(t, w)
	for _, source := range []recordedRun{stage.ended("failure"), nativeCI.on(stage.branch), stage.on(nativeCI.branch)} {
		ctx := w.arrivalContext(t, stageIntent.at(repo.newest), &source)
		d := repo.preflight(t, repo.newest, ctx, gateEvidence{})
		got, _ := repo.admitted(t, ctx, d, stageIntent.id, repo.newest)
		want(t, "failed or mismatched stage completion requests no slot", got, slot{})
	}
	want(t, "bypass dispatch slot", bypassSlot, s)
	want(t, "candidate completion is not a production arrival",
		receives(t, admission, w.arrivalContext(t, candidateReceiver, &candidateBuild)), false)
	manualSlot, _ := w.productionSlot(t, finalDispatch, nil, nil)
	want(t, "manual dispatch slot", manualSlot, s)
	mainBeforeCI := w.arrivalContext(t, finalPush.at(repo.older), nil)
	before := repo.preflight(t, repo.older, mainBeforeCI, gateEvidence{failedBypass: true})
	beforeSlot, _ := repo.admitted(t, mainBeforeCI, before, finalPush.id, repo.older)
	want(t, "direct main push without a passing CI receipt is not relayed", beforeSlot, slot{})
	t.Run("main completion requires its own exact full CI receipt", func(t *testing.T) {
		repo := newGitReceipts(t, w)
		for _, tc := range []struct {
			name     string
			run      recordedRun
			source   recordedRun
			evidence gateEvidence
			field    string
			value    any
			pin      string
		}{
			{name: "full", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), pin: repo.older},
			{name: "failed", run: finalPush.at(repo.older), source: bypassCI.at(repo.older).ended("failure")},
			{name: "cancelled", run: finalPush.at(repo.older), source: bypassCI.at(repo.older).ended("cancelled")},
			{name: "stale SHA", run: finalPush.at(repo.newest), source: bypassCI.at(repo.older)},
			{name: "stale attempt", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), field: "run_attempt", value: 2},
			{name: "foreign repository", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), field: "head_repository", value: object{"full_name": "other/legion"}},
			{name: "other workflow", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), field: "path", value: ".github/workflows/other.yaml"},
			{name: "run not completed", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), evidence: gateEvidence{mainCIRun: object{"status": "in_progress"}}},
			{name: "run from other repository", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), evidence: gateEvidence{mainCIRun: object{"repository": object{"full_name": "other/legion"}}}},
			{name: "stale event receipt", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), evidence: gateEvidence{mainCIFields: object{"sha": repo.newest}}},
			{name: "missing input receipt", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), evidence: gateEvidence{mainCIFields: object{"inputs": nil}}},
			{name: "own suite failed", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), evidence: gateEvidence{failedBypass: true, foreignBypass: true}},
			{name: "one job", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), evidence: gateEvidence{bypassInputs: object{"job": "test-arm64"}, foreignBypass: true}},
			{name: "release comparison", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), evidence: gateEvidence{bypassInputs: object{"two-builds-previous": "1.0.0"}, foreignBypass: true}},
			{name: "formal models", run: finalPush.at(repo.older), source: bypassCI.at(repo.older), evidence: gateEvidence{bypassInputs: object{"formal-models-deep": true}, foreignBypass: true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := w.arrivalContext(t, tc.run.as(-7, "workflow_run"), &tc.source)
				event := ctx["github"].(object)["event"].(object)
				if tc.field != "" {
					event["workflow_run"].(object)[tc.field] = tc.value
				}
				want(t, "release receives the real main completion event", receives(t, w.docs[arrivalFile], ctx), true)
				d := repo.preflight(t, tc.run.sha, ctx, tc.evidence)
				want(t, "main CI completion release pin", expressionText(d.outputs["release_sha"]), tc.pin)
				got, publisher := repo.admitted(t, ctx, d, -11, tc.run.sha)
				want(t, "main CI completion can request production", got == production, tc.pin != "")
				if tc.pin != "" {
					inputs := publisher["inputs"].(object)
					want(t, "publisher receives the completion run id", inputs["main_ci_run_id"], any(fmt.Sprint(bypassCI.id)))
					want(t, "publisher receives the completion attempt", inputs["main_ci_attempt"], any("1"))
					published := repo.preflight(t, tc.run.sha, publisher, tc.evidence)
					want(t, "publisher rechecks the receiving SHA", published.outputs["release_sha"], any(tc.pin))
					wantNames(t, w.reachedBuilds(t, publisher, gates, roots, published), roots)
				}
			})
		}
	})
	prefixCtx := w.arrivalContext(t, prefixPush, nil)
	_, laterCtx := w.productionSlot(t, finalDispatch.at(candidateReceiver.sha), nil, nil)
	_, divergentCtx := w.productionSlot(t, finalDispatch.at(candidateBuild.sha), nil, nil)
	for _, tc := range []struct {
		name string
		ctx  object
		gate *decision
	}{
		{"unfinished staging gate", stageCtx, nil}, {"unfinished bypass gate", bypassCtx, nil},
		{"untested prefix tree", prefixCtx, success(object{"tested": "false"})},
		{"empty pin", laterCtx, success(nil)}, {"failed gate", divergentCtx, &decision{status: "failure"}},
	} {
		t.Run(tc.name, func(t *testing.T) { wantNames(t, w.reachedBuilds(t, tc.ctx, gates, builds, tc.gate), nil) })
	}

	older, latest := repo.older, repo.newest
	t.Run("243 requests while a publisher holds the slot", func(t *testing.T) {
		_, runningCtx := w.productionSlot(t, bypassIntent.at(older), nil, nil)
		running := repo.preflight(t, older, runningCtx, gateEvidence{})
		want(t, "active bypass pin", running.outputs["release_sha"], any(older))
		wantNames(t, w.reachedBuilds(t, runningCtx, gates, roots, running), roots)
		q := newQueue()
		want(t, "bypass starts", q.enter(bypassSlot, bypassCI.id), "running")
		prefix := w.arrivalContext(t, prefixPush.at(latest), nil)
		noPin := repo.preflight(t, latest, prefix, gateEvidence{untestedTip: true})
		want(t, "the prefix has no pin", expressionText(noPin.outputs["release_sha"]), "")
		for i := range 242 {
			id := prefixPush.id + int64(i)
			ctx := w.arrivalContext(t, prefixPush.at(latest).as(id, "push"), nil)
			got, _ := repo.admitted(t, ctx, noPin, id, latest)
			want(t, "prefix requests no slot", got, slot{})
		}
		stageArrival := w.arrivalContext(t, stageIntent.at(latest), &stage)
		stageGate := repo.preflight(t, latest, stageArrival, gateEvidence{})
		stageSlot, landed := repo.admitted(t, stageArrival, stageGate, stageIntent.id, latest)
		want(t, "staging completion requests production", stageSlot, s)
		want(t, "final tested arrival waits", q.enter(stageSlot, stageIntent.id), "pending")
		want(t, "bypass still active", q.active[s.group], bypassCI.id)
		wantSlice(t, "no prefixes displaced a publisher", q.cancelled, nil)
		wantPromoted(t, q, s, stageIntent.id)
		admitted := repo.preflight(t, latest, landed, gateEvidence{})
		want(t, "promoted staging pin", admitted.outputs["release_sha"], any(latest))
		wantNames(t, w.reachedBuilds(t, landed, gates, roots, admitted), roots)
		admittedCtx := with(landed, "needs", gateNeeds(gates, admitted))
		w.assertNoInnerSlot(t, packagesFile, admittedCtx, s, false)
		for name := range calls {
			want(t, name+" receives checked pin", interpolate(t, packageDoc.Jobs[name].With["release_sha"], evaluator{context: admittedCtx}), any(latest))
		}
		wantFinished(t, q, s)
	})
	t.Run("native CI must pass in its own suite", func(t *testing.T) {
		ctx := w.arrivalContext(t, stageIntent.at(latest), &nativeCI)
		d := repo.preflight(t, latest, ctx, gateEvidence{untestedTip: true, nativeSuite: "success"})
		want(t, "native CI pin", d.outputs["release_sha"], any(latest))
		got, _ := repo.admitted(t, ctx, d, stageIntent.id, latest)
		want(t, "native merge group requests production", got, s)
		wantNames(t, w.reachedBuilds(t, ctx, gates, roots, d), roots)
		d = repo.preflight(t, latest, ctx, gateEvidence{untestedTip: true, nativeSuite: "failure"})
		want(t, "foreign suite pin", expressionText(d.outputs["release_sha"]), "")
		got, _ = repo.admitted(t, ctx, d, stageIntent.id, latest)
		want(t, "foreign suite cannot request production", got, slot{})
		wantNames(t, w.reachedBuilds(t, ctx, gates, builds, d), nil)
	})
	t.Run("untested arrival cannot replace a tested waiter", func(t *testing.T) {
		q := newQueue()
		const activePublisher = int64(-10)
		want(t, "publisher still running", q.enter(production, activePublisher), "running")
		verified := finalPush.at(older)
		verifiedCtx := w.arrivalContext(t, verified, nil)
		gate := repo.preflight(t, older, verifiedCtx, gateEvidence{untestedTip: true})
		want(t, "superseded tested pin", gate.outputs["release_sha"], any(older))
		verifiedSlot, publisherCtx := repo.admitted(t, verifiedCtx, gate, verified.id, older)
		want(t, "tested arrival requests production", verifiedSlot, production)
		want(t, "tested arrival waits", q.enter(verifiedSlot, verified.id), "pending")
		stoppedCtx := w.arrivalContext(t, abortedTip.at(latest), nil)
		stopped := repo.preflight(t, latest, stoppedCtx, gateEvidence{untestedTip: true})
		want(t, "untested arrival has no pin", expressionText(stopped.outputs["release_sha"]), "")
		stoppedSlot, _ := repo.admitted(t, stoppedCtx, stopped, abortedTip.id, latest)
		want(t, "untested arrival has no slot", stoppedSlot, slot{})
		for _, verdict := range []string{"failure", "cancelled"} {
			source := bypassCI.at(older).ended(verdict)
			failedCtx := w.arrivalContext(t, verified.as(source.id, "workflow_run"), &source)
			failed := repo.preflight(t, older, failedCtx, gateEvidence{})
			failedSlot, _ := repo.admitted(t, failedCtx, failed, source.id, older)
			want(t, verdict+" main CI completion has no slot", failedSlot, slot{})
		}
		legacy := newQueue()
		want(t, "legacy publisher running", legacy.enter(production, activePublisher), "running")
		want(t, "legacy tested push waits", legacy.enter(production, verified.id), "pending")
		want(t, "legacy failed CI event replaces waiter before its jobs decide",
			legacy.enter(production, bypassCI.id), "pending")
		wantSlice(t, "legacy cancels the tested push", legacy.cancelled, []int64{verified.id})
		wantSlice(t, "no cancellations", q.cancelled, nil)
		want(t, "publisher still active", q.active[production.group], activePublisher)
		wantPromoted(t, q, production, verified.id)
		wantNames(t, w.reachedBuilds(t, verifiedCtx, gates, roots, gate), roots)
		wantNames(t, w.reachedBuilds(t, stoppedCtx, gates, builds, stopped), nil)
		wantFinished(t, q, production)
		// A rerun keeps the original publisher's event SHA, not the current main tip.
		retry := repo.preflight(t, older, publisherCtx, gateEvidence{untestedTip: true})
		want(t, "manual rerun pin", retry.outputs["release_sha"], any(older))
		wantNames(t, w.reachedBuilds(t, publisherCtx, gates, roots, retry), roots)
	})
	t.Run("main moves between admission and dispatch", func(t *testing.T) {
		// Both trees have passing tests. A dispatcher missing the pin would publish latest.
		_, unpinned := w.productionSlot(t, finalDispatch.at(latest), nil, nil)
		control := repo.preflight(t, latest, unpinned, gateEvidence{})
		want(t, "unpinned control can release the new tip", control.outputs["release_sha"], any(latest))
		wantNames(t, w.reachedBuilds(t, unpinned, gates, roots, control), roots)
		ctx := w.arrivalContext(t, finalPush.at(older), nil)
		d := repo.preflight(t, older, ctx, gateEvidence{})
		want(t, "old tip was admitted", d.outputs["release_sha"], any(older))
		ignored, stale := repo.admitted(t, ctx, d, -12, latest)
		want(t, "moved dispatch uses a unique slot", ignored.group, "release-ignored--12")
		refused := repo.preflight(t, latest, stale, gateEvidence{})
		wantNames(t, w.reachedBuilds(t, stale, gates, builds, refused), nil)
		job := jobNamed(t, packageDoc, "stale_dispatch")
		want(t, "stale dispatch is reported", jobEnabled(t, job, stale), true)
		step := oneStep(t, job, "stale dispatch diagnostic", func(step workflowStep) bool { return step.Run != "" })
		repo.shellStep(t, step, latest, true, nil, stale)
		summary, err := os.ReadFile(repo.env["GITHUB_STEP_SUMMARY"])
		must(t, err)
		want(t, "summary names both exact SHAs", string(summary),
			fmt.Sprintf("Main moved before release dispatch: expected `%s`, received `%s`. No release queued.\n", older, latest))
	})

	finished := object{"id": overlapDispatch.id, "head_branch": "main", "head_sha": older, "run_attempt": 1, "status": "completed", "conclusion": "success"}
	marker := object{"id": 2001, "name": "Release graph finished", "conclusion": "success"}
	for _, tc := range []struct {
		name, source, pin string
		evidence          gateEvidence
	}{
		{"successful same-SHA no-op does not suppress retry", older, older, gateEvidence{finished: finished}},
		{"same SHA finished every publisher", older, "", gateEvidence{finished: finished, marker: marker}},
		{"finished descendant is not a same-SHA receipt", older, older, gateEvidence{finished: with(finished, "head_sha", latest), marker: marker}},
		{"divergent source is not a main pin", repo.divergent, "", gateEvidence{}},
	} {
		t.Run("receipt="+tc.name, func(t *testing.T) {
			d := repo.preflight(t, tc.source, nil, tc.evidence)
			want(t, "prior completion release pin", expressionText(d.outputs["release_sha"]), tc.pin)
			if tc.pin == "" {
				wantNames(t, w.reachedBuilds(t, finalCtx, gates, builds, d), nil)
			} else {
				wantNames(t, w.reachedBuilds(t, finalCtx, gates, roots, d), roots)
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
				if run.event == "push" {
					ctx := w.arrivalContext(t, run, nil)
					want(t, "admission receives push", receives(t, w.docs[arrivalFile], ctx), true)
					d := repo.preflight(t, run.sha, ctx, gateEvidence{})
					s, publisher := repo.admitted(t, ctx, d, run.id, run.sha)
					return request{run, s, publisher}
				}
				s, ctx := w.productionSlot(t, run, nil, nil)
				return request{run, s, ctx}
			}
			active, waiting := makeRequest(first.at(repo.older)), makeRequest(second.at(repo.newest))
			start := func(req request) {
				t.Helper()
				gate := repo.preflight(t, req.run.sha, req.ctx, gateEvidence{})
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
	prod, _ := w.productionSlot(t, finalDispatch, nil, nil)
	want(t, "production slot configured", prod, production)
	q := newQueue()
	want(t, "production starts", q.enter(prod, finalDispatch.id), "running")
	for _, holder := range []struct {
		raw any
		ctx object
	}{{w.docs[listenerFile].Concurrency, listenerCtx}, {doc.Concurrency, ctx}, {job.Concurrency, ctx}} {
		candidate := readSlot(t, holder.raw, holder.ctx)
		want(t, "candidate does not wait for production", q.enter(candidate, candidateReceiver.id), "running")
		want(t, "candidate does not cancel production", q.active[prod.group], finalDispatch.id)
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
	want(t, "fresh version selection", repo.version(t, repo.newest), "1.0.2")
	repo.tag(t, repo.newest, "1.0.2", true)
	want(t, "new tag names newer commit", repo.git(t, "rev-parse", "legion-envoy-v1.0.2"), repo.newest)
}

func TestRealLatestGuardRejectsLateOlderAndDivergentImages(t *testing.T) {
	repo := newGitReceipts(t, loadWorkflows(t))
	want(t, "older main build advances seed", repo.latest(t, repo.older, repo.seed), promotion{repo.older, ownDigest})
	want(t, "newer main build advances older", repo.latest(t, repo.newest, repo.older), promotion{repo.newest, ownDigest})
	want(t, "late older build cannot move latest back", repo.latest(t, repo.older, repo.newest), promotion{})
	want(t, "divergent build cannot move latest", repo.latest(t, repo.divergent, repo.newest), promotion{})
}
