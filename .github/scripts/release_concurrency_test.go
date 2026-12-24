package release_test

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

var production = slot{group: "release-production", capacity: 1}

func TestProductionSlotCoversAllPublishersBeforeAnyBuild(t *testing.T) {
	w := loadWorkflows(t)
	s, finalCtx := w.productionSlot(t, finalPush, nil, nil)
	gates, native, calls := w.releaseJobs(t)
	files := slices.Sorted(maps.Values(calls))
	want(t, "release.yaml production concurrency", s, production)
	t.Run("expression evaluator", checkReplayExpressions)
	want(t, "one call per reusable publisher", len(calls), 2)
	wantSlice(t, "reusable publishers", files, []string{infraFile, listenerFile})
	if len(native) == 0 {
		t.Fatal("no native package version builds in release.yaml")
	}
	if len(gates) == 0 {
		t.Fatal("no read-only release intake in release.yaml")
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
			t.Fatalf("publisher %s can start before release intake", name)
		})
	}
	for _, file := range files {
		_, called := w.docs[file].On["workflow_call"]
		want(t, file+" reusable trigger", called, true)
	}
	if packageDoc.Jobs["dispatch_release"] != nil {
		t.Fatal("production requires a second, synthetic dispatch")
	}
	stageIntent := finalPush.as(-2, "workflow_run")
	stageSlot, _ := w.productionSlot(t, stageIntent, &stage, nil)
	want(t, "staging completion slot", stageSlot, s)
	failed := stage.ended("failure")
	failureSlot, _ := w.productionSlot(t, stageIntent, &failed, nil)
	want(t, "failed staging completion requests production", failureSlot.group == s.group, false)
	candidateSlot, _ := w.productionSlot(t, candidateReceiver, &candidateBuild, nil)
	want(t, "candidate completion release slot", candidateSlot, slot{})
	manualSlot, _ := w.productionSlot(t, finalDispatch, nil, nil)
	want(t, "manual dispatch slot", manualSlot, s)
	mergeSlot, _ := w.productionSlot(t, stageIntent, &nativeCI, nil)
	want(t, "native merge group slot", mergeSlot, s)
	for _, source := range []recordedRun{nativeCI.on(stage.branch), stage.on(nativeCI.branch)} {
		wrong, _ := w.productionSlot(t, stageIntent, &source, nil)
		want(t, "mismatched event and branch prefix requests production", wrong == s, false)
	}
	completion, _ := w.productionSlot(t, stageIntent, &ciDispatch, nil)
	want(t, "CI dispatch completion can replace a production waiter", completion == s, false)
	wantNames(t, w.reachedBuilds(t, finalCtx, gates, builds, nil), nil)
	wantNames(t, w.reachedBuilds(t, finalCtx, gates, builds, &decision{status: "failure"}), nil)

	repo := newGitReceipts(t, w)
	older, latest := repo.older, repo.newest
	t.Run("each arrival releases its own commit", func(t *testing.T) {
		for _, run := range []recordedRun{finalPush.at(older), finalDispatch.at(latest), stageIntent.at(latest)} {
			var source *recordedRun
			if run.event == "workflow_run" {
				source = &stage
			}
			runSlot, ctx := w.productionSlot(t, run, source, nil)
			want(t, run.event+" uses the production slot", runSlot, s)
			admitted := repo.preflight(t, run.sha, ctx, gateEvidence{})
			want(t, run.event+" uses the receiving commit", admitted.outputs["release_sha"], any(run.sha))
			wantNames(t, w.reachedBuilds(t, ctx, gates, roots, admitted), roots)
			admittedCtx := with(ctx, "needs", gateNeeds(gates, admitted))
			w.assertNoInnerSlot(t, packagesFile, admittedCtx, s, false)
			for name := range calls {
				want(t, name+" receives the arrival's SHA", interpolate(t, packageDoc.Jobs[name].With["release_sha"], evaluator{context: admittedCtx}), any(run.sha))
			}
		}
	})
	t.Run("off-main dispatch cannot release", func(t *testing.T) {
		run := finalDispatch.at(repo.divergent).on("topic")
		runSlot, ctx := w.productionSlot(t, run, nil, nil)
		want(t, "off-main dispatch does not take the production slot", runSlot.group == s.group, false)
		d := repo.preflight(t, run.sha, ctx, gateEvidence{})
		want(t, "off-main dispatch fails the exact ref check", d.status, "failure")
		wantNames(t, w.reachedBuilds(t, ctx, gates, builds, d), nil)
	})
	t.Run("new main arrival replaces a pending one without cancelling the publisher", func(t *testing.T) {
		q := newQueue()
		want(t, "publisher starts", q.enter(s, overlapDispatch.id), "running")
		pending := make([]int64, 242)
		for i := range pending {
			run := finalPush.at(older).as(finalPush.id+int64(i), "push")
			pending[i] = run.id
			runSlot, _ := w.productionSlot(t, run, nil, nil)
			want(t, "push waits", q.enter(runSlot, run.id), "pending")
			wantSlice(t, "only the latest push waits", q.pending[s.group], []int64{run.id})
		}
		run := finalPush.at(latest).as(-3, "push")
		runSlot, ctx := w.productionSlot(t, run, nil, nil)
		want(t, "newest push waits", q.enter(runSlot, run.id), "pending")
		want(t, "publisher remains active", q.active[s.group], overlapDispatch.id)
		wantSlice(t, "superseded pushes cancelled", q.cancelled, pending)
		wantPromoted(t, q, s, run.id)
		d := repo.preflight(t, run.sha, ctx, gateEvidence{})
		want(t, "promoted push uses its own SHA", d.outputs["release_sha"], any(run.sha))
		wantNames(t, w.reachedBuilds(t, ctx, gates, roots, d), roots)
		wantFinished(t, q, s)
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
	} {
		t.Run("receipt="+tc.name, func(t *testing.T) {
			_, ctx := w.productionSlot(t, finalDispatch.at(tc.source), nil, nil)
			d := repo.preflight(t, tc.source, ctx, tc.evidence)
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
	prod, _ := w.productionSlot(t, finalPush, nil, nil)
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
