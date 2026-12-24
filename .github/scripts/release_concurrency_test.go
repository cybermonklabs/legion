package release_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

var production = slot{group: "release-production", capacity: 1}

func TestCICompletionDoesNotStartReleaseOrReplacePendingPush(t *testing.T) {
	w := loadWorkflows(t)
	packages := w.docs[packagesFile]
	holderSlot, _ := w.productionSlot(t, finalDispatch, nil)
	pending := finalPush
	pendingSlot, _ := w.productionSlot(t, pending, nil)
	for _, tc := range []struct {
		name   string
		source recordedRun
	}{
		{"successful staging push", stage},
		{"failed staging push", stage.ended("failure")},
		{"successful native merge group", nativeCI},
		{"successful main push CI", stage.on("main")},
		{"successful main CI dispatch", bypassCI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := finalPush.as(-6, "workflow_run")
			// GitHub sets the receiver's ref to the default branch, even for staging CI.
			ctx := w.context(t, run, packagesFile, &tc.source)
			if receives(t, packages, ctx) {
				t.Error("CI completion starts a Release Packages run")
			}
			q := newQueue()
			want(t, "manual release starts", q.enter(holderSlot, finalDispatch.id), "running")
			want(t, "main push waits", q.enter(pendingSlot, pending.id), "pending")
			if s, _ := w.productionSlot(t, run, &tc.source); s.group != "" {
				q.enter(s, run.id)
			}
			want(t, "manual release remains active", q.active[holderSlot.group], finalDispatch.id)
			wantSlice(t, "no pending release cancelled", q.cancelled, nil)
			wantPromoted(t, q, holderSlot, pending.id)
		})
	}
}

func TestProductionSlotCoversAllPublishersBeforeAnyBuild(t *testing.T) {
	w := loadWorkflows(t)
	s, ctx := w.productionSlot(t, finalPush, nil)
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
	if packageDoc.Jobs["dispatch_release"] != nil {
		t.Fatal("production requires a second, synthetic dispatch")
	}
	for _, tc := range []struct {
		name string
		pin  *decision
	}{
		{"unfinished source pin", nil},
		{"successful empty pin", success(object{"release_sha": ""})},
		{"failed source pin with output", &decision{status: "failure", outputs: object{"release_sha": finalSHA}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantNames(t, w.reachedBuilds(t, ctx, gates, builds, tc.pin), nil)
		})
	}

	repo := newGitReceipts(t, w)
	mainCtx := ctxFor(t, w, finalPush.at(repo.newest))
	pin := repo.preflight(t, repo.newest, mainCtx, gateEvidence{})
	want(t, "main push pins its event SHA", pin.outputs["release_sha"], any(repo.newest))
	wantNames(t, w.reachedBuilds(t, mainCtx, gates, roots, pin), roots)
	admitted := with(mainCtx, "needs", gateNeeds(gates, pin))
	w.assertNoInnerSlot(t, packagesFile, admitted, s, false)
	for name := range calls {
		want(t, name+" receives the release SHA", interpolate(t, packageDoc.Jobs[name].With["release_sha"], evaluator{context: admitted}), any(repo.newest))
	}

	t.Run("exact main ref", func(t *testing.T) {
		for _, branch := range []string{"Main", "release-candidate"} {
			t.Run(branch, func(t *testing.T) {
				dispatch := finalDispatch.on(branch).at(repo.newest)
				offMain := ctxFor(t, w, dispatch)
				want(t, "off-main dispatch is received", receives(t, packageDoc, offMain), true)
				d := repo.preflight(t, repo.newest, offMain, gateEvidence{})
				want(t, "off-main source pin fails", d.status, "failure")
				want(t, "off-main source pin is empty", expressionText(d.outputs["release_sha"]), "")
				wantSlice(t, "off-main ref is rejected before receipt lookup", repo.trace(t), nil)
				wantNames(t, w.reachedBuilds(t, offMain, gates, builds, d), nil)
			})
		}
	})
}

func ctxFor(t *testing.T, w workflows, run recordedRun) object {
	t.Helper()
	_, ctx := w.productionSlot(t, run, nil)
	return ctx
}

func TestNewerMainPushReleasesSupersededAncestorChanges(t *testing.T) {
	w := loadWorkflows(t)
	gates, native, calls := w.releaseJobs(t)
	roots := maps.Clone(native)
	for name := range calls {
		roots[name] = true
	}
	repo := newGitReceipts(t, w)
	holder := finalDispatch.at(repo.seed)
	prefix := finalPush.as(-5, "push").at(repo.older)
	newer := finalPush.at(repo.newest)
	holderSlot, _ := w.productionSlot(t, holder, nil)
	prefixSlot, _ := w.productionSlot(t, prefix, nil)
	newerSlot, ctx := w.productionSlot(t, newer, nil)
	want(t, "holder uses production slot", holderSlot, production)
	want(t, "prefix uses production slot", prefixSlot, holderSlot)
	want(t, "newer push uses production slot", newerSlot, holderSlot)
	q := newQueue()
	want(t, "manual release starts", q.enter(holderSlot, holder.id), "running")
	want(t, "prefix waits", q.enter(prefixSlot, prefix.id), "pending")
	want(t, "newer push waits", q.enter(newerSlot, newer.id), "pending")
	wantSlice(t, "only the pending prefix is cancelled", q.cancelled, []int64{prefix.id})
	want(t, "manual release remains active", q.active[holderSlot.group], holder.id)
	wantPromoted(t, q, holderSlot, newer.id)

	pin := repo.preflight(t, repo.older, ctx, gateEvidence{})
	released := expressionText(pin.outputs["release_sha"])
	want(t, "promoted release pins its event SHA, not the older checkout", released, repo.newest)
	wantNames(t, w.reachedBuilds(t, ctx, gates, roots, pin), roots)
	want(t, "newest push alone did not change retained.txt", repo.git(t, "diff", "--name-only", prefix.sha, released, "--", "retained.txt"), "")
	want(t, "release versions a path changed only by the superseded push", repo.version(t, released, "retained.txt"), "1.0.1")
	repo.git(t, "tag", "legion-envoy-v1.0.1", prefix.sha)
	want(t, "the same path needs no new version once its change has a tag", repo.version(t, released, "retained.txt"), "")
	wantFinished(t, q, newerSlot)
}

func TestReleasePinOnlyDeduplicatesExactSHACompletionReceipt(t *testing.T) {
	w := loadWorkflows(t)
	repo := newGitReceipts(t, w)
	run := finalDispatch.as(990001, "workflow_dispatch").at(repo.older)
	ctx := ctxFor(t, w, run)
	finished := object{"id": overlapDispatch.id, "head_branch": "main", "head_sha": run.sha, "run_attempt": 2, "status": "completed", "conclusion": "success"}
	marker := object{"id": 2001, "name": "Release graph finished", "conclusion": "success"}
	list := "releases:success"
	jobs := fmt.Sprintf("jobs:%d:2", overlapDispatch.id)
	for _, tc := range []struct {
		name     string
		evidence gateEvidence
		pin      string
		reads    []string
	}{
		{"no prior release", gateEvidence{}, run.sha, []string{list}},
		{"successful same-SHA no-op", gateEvidence{finished: finished}, run.sha, []string{list, jobs}},
		{"failed completion marker", gateEvidence{finished: finished, marker: with(marker, "conclusion", "failure")}, run.sha, []string{list, jobs}},
		{"successful same-SHA completion marker", gateEvidence{finished: finished, marker: marker}, "", []string{list, jobs}},
		{"successful descendant is not a receipt for this SHA", gateEvidence{finished: with(finished, "head_sha", repo.newest), marker: marker}, run.sha, []string{list}},
		{"current run is not a prior receipt", gateEvidence{finished: with(finished, "id", run.id), marker: marker}, run.sha, []string{list}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := repo.preflight(t, repo.older, ctx, tc.evidence)
			want(t, "source pin job succeeds", d.status, "success")
			want(t, "production release SHA", expressionText(d.outputs["release_sha"]), tc.pin)
			wantSlice(t, "only prior release receipt API reads", repo.trace(t), tc.reads)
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
				receipts = append(receipts, receipt{req.run.id, repo.version(t, pin, "library.txt")})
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

// An AWS provider build is about an hour of runners in jobs that run one after another, and with
// their waits for runners it held release-production for hours (Release Packages runs 51250936971
// and 51516980898) while every later main push waited as the one pending run. So no job the
// production slot runs or calls builds the provider: release-envoy-infra.yaml's
// aws-provider-dispatch starts release-aws-provider.yaml, which has a slot of its own, and only
// when aws-provider decided build or finish.
func TestTheProductionSlotStartsTheAWSProviderBuildInASlotOfItsOwn(t *testing.T) {
	w := loadWorkflows(t)
	var walk func(file string)
	walk = func(file string) {
		doc := w.doc(t, file)
		for _, name := range sortedKeys(doc.Jobs) {
			child := called(doc.Jobs[name])
			if child == providerFile {
				t.Fatalf("%s: job %s builds the AWS provider inside %s", file, name, production.group)
			}
			if child != "" {
				walk(child)
			}
		}
	}
	walk(packagesFile)

	release := w.workflowFile(t, providerRelease)
	oneCall(t, release, providerFile)
	_, dispatched := release.On["workflow_dispatch"]
	want(t, "the provider release's one trigger is a dispatch", len(release.On) == 1 && dispatched, true)
	onMain := object{"github": object{"ref": "refs/heads/main", "run_id": "1"}}
	want(t, "the provider release's slot", readSlot(t, release.Concurrency, onMain), slot{group: "release-aws-provider", capacity: 1})

	infra := w.doc(t, infraFile)
	var starters []string
	for _, name := range sortedKeys(infra.Jobs) {
		for _, step := range infra.Jobs[name].Steps {
			if strings.Contains(step.Run, "gh workflow run "+providerRelease) {
				starters = append(starters, name)
			}
		}
	}
	wantSlice(t, "jobs that start the provider release", starters, []string{"aws-provider-dispatch"})
	starter := infra.Jobs["aws-provider-dispatch"]
	for _, tc := range []struct {
		decision *decision
		starts   bool
	}{
		{success(object{"action": "build"}), true},
		{success(object{"action": "finish"}), true},
		{success(object{"action": "nothing"}), false},
		{&decision{status: "failure", outputs: object{"action": "build"}}, false},
	} {
		needs := object{"ref": success(nil).context(), "aws-provider": tc.decision.context()}
		want(t, fmt.Sprintf("starts the provider release after %s %v", tc.decision.status, tc.decision.outputs["action"]),
			jobEnabled(t, starter, object{"needs": needs}), tc.starts)
	}
}

func TestTakenTagRefusalAndFreshVersionUseGitState(t *testing.T) {
	repo := newGitReceipts(t, loadWorkflows(t))
	want(t, "older version selection", repo.version(t, repo.older, "library.txt"), "1.0.1")
	stale := repo.version(t, repo.newest, "library.txt")
	want(t, "newer version while tag is absent", stale, "1.0.1")
	repo.tag(t, repo.older, "1.0.1", true)
	want(t, "tag refuses a version taken by the earlier commit", repo.tag(t, repo.newest, stale, false), 1)
	want(t, "taken tag unchanged", repo.git(t, "rev-parse", "legion-envoy-v1.0.1"), repo.older)
	want(t, "fresh version selection", repo.version(t, repo.newest, "library.txt"), "1.0.2")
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
