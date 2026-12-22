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
	s, finalCtx := w.productionSlot(t, finalPush, nil)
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
	ci := w.docs[ciFile]
	want(t, "one CI job", len(ci.Jobs), 1)
	ciJob := jobNamed(t, ci, "ci")
	if ciJob.Name != "" {
		want(t, "CI job name in attempt receipts", ciJob.Name, "ci")
	}
	for _, run := range []recordedRun{mainCI, stage} {
		want(t, "CI receives push on "+run.branch, receives(t, ci, w.context(t, run, ciFile, nil)), true)
	}
	repo := newGitReceipts(t, w)
	older, latest := repo.older, repo.newest
	train := stage.at(repo.train)
	stageIntent := finalPush.at(latest).as(-2, "workflow_run")
	stageSlot, stageCtx := w.productionSlot(t, stageIntent, &train)
	want(t, "staging completion slot", stageSlot, s)
	want(t, "staging SHA differs from landed SHA", train.sha != latest, true)
	want(t, "staging tree equals landed tree", repo.git(t, "rev-parse", train.sha+"^{tree}"), repo.git(t, "rev-parse", latest+"^{tree}"))
	candidateSlot, _ := w.productionSlot(t, candidateReceiver, &candidateBuild)
	want(t, "candidate completion release slot", candidateSlot, slot{})
	manualSlot, manualCtx := w.productionSlot(t, finalDispatch.at(older), nil)
	want(t, "manual dispatch slot", manualSlot, s)
	mergeSlot, _ := w.productionSlot(t, nativeCI, nil)
	want(t, "native merge group does not trigger release", mergeSlot, slot{})
	for _, source := range []recordedRun{nativeCI, train.on("main")} {
		wrong, _ := w.productionSlot(t, stageIntent, &source)
		want(t, "CI completion outside the train does not trigger release", wrong, slot{})
	}
	for _, tc := range []struct {
		name   string
		fields object
	}{
		{"failed train", object{"conclusion": "failure"}},
		{"cancelled train", object{"conclusion": "cancelled"}},
		{"partial CI dispatch", object{"event": "workflow_dispatch"}},
		{"native merge group reported on a train branch", object{"event": "merge_group"}},
		{"same-named wrong workflow", object{"path": ".github/workflows/other-ci.yaml"}},
		{"foreign head repository", object{"head_repository": object{"full_name": "someone/legion"}}},
	} {
		t.Run("completion="+tc.name, func(t *testing.T) {
			github := stageCtx["github"].(object)
			event := github["event"].(object)
			source := maps.Clone(event["workflow_run"].(object))
			maps.Copy(source, tc.fields)
			ctx := with(stageCtx, "github", with(github, "event", with(event, "workflow_run", source)))
			want(t, "completion matches workflow filters", receives(t, packageDoc, ctx), true)
			ignored := w.releaseSlot(t, ctx)
			want(t, "completion cannot replace a production waiter", ignored.group == s.group, false)
			d := repo.preflight(t, ctx, gateEvidence{})
			want(t, "irrelevant completion skips intake", d.status, "skipped")
			wantSlice(t, "irrelevant completion reads no evidence", repo.trace(t), nil)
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
		wantSlice(t, "no CI job yet for the prefix tree", repo.trace(t), []string{"ci:push"})
		wantNames(t, w.reachedBuilds(t, prefixCtx, gates, builds, d), nil)
	})

	t.Run("CI push receipts", func(t *testing.T) {
		checkCIPushReceipts(t, w, repo, gates, roots, builds)
	})
	t.Run("train completion replacing a queued push", func(t *testing.T) {
		replayTrainCompletion(t, w, repo, gates, roots, builds)
	})
	t.Run("243 requests while a publisher holds the slot", func(t *testing.T) {
		running := repo.preflight(t, manualCtx, gateEvidence{})
		want(t, "active manual release pin from main CI", running.outputs["release_sha"], any(older))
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
		want(t, "superseded tested pin", repo.preflight(t, verifiedCtx, gateEvidence{untestedTip: true}).outputs["release_sha"], any(older))
		want(t, "tested arrival waits", q.enter(verifiedSlot, verified.id), "pending")
		stoppedSlot, stoppedCtx := w.productionSlot(t, abortedTip.at(latest), nil)
		want(t, "untested arrival replaces waiter", q.enter(stoppedSlot, abortedTip.id), "pending")
		wantSlice(t, "superseded tested arrival", q.cancelled, []int64{verified.id})
		want(t, "publisher still active", q.active[s.group], activePublisher)
		wantPromoted(t, q, s, abortedTip.id)
		stopped := repo.preflight(t, stoppedCtx, gateEvidence{untestedTip: true})
		want(t, "untested replacement pin", expressionText(stopped.outputs["release_sha"]), "")
		wantNames(t, w.reachedBuilds(t, stoppedCtx, gates, builds, stopped), nil)
		wantFinished(t, q, s)
		// A rerun keeps the original event SHA instead of capturing the now-untested tip.
		want(t, "manual rerun starts", q.enter(verifiedSlot, verified.id), "running")
		retry := repo.preflight(t, verifiedCtx, gateEvidence{untestedTip: true})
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

func checkCIPushReceipts(t *testing.T, w workflows, repo gitReceipts, gates, roots, builds names) {
	t.Helper()
	_, ctx := w.productionSlot(t, finalPush.at(repo.newest), nil)
	train := repo.ciReceipt(t, stage.at(repo.train), repo.newest, 2)
	main := repo.ciReceipt(t, mainCI.at(repo.newest), repo.newest, 1)
	job := train.attempts[2][0]
	trainJobs := jobsKey(stage.id, 2)
	mainJobs := jobsKey(mainCI.id, 1)
	probe := func(t *testing.T, ci []ciReceipt, pin, tested string, reads ...string) {
		t.Helper()
		d := repo.preflight(t, ctx, gateEvidence{ci: ci})
		want(t, "automatic intake result", d.status, "success")
		want(t, "receiving tree tested", d.steps["check"]["tested"], any(tested))
		want(t, "receiving SHA pinned", expressionText(d.outputs["release_sha"]), pin)
		wantSlice(t, "receipt reads", repo.trace(t), reads)
		if pin != "" {
			wantNames(t, w.reachedBuilds(t, ctx, gates, roots, d), roots)
		} else {
			wantNames(t, w.reachedBuilds(t, ctx, gates, builds, d), nil)
		}
	}
	t.Run("same-tree train push authorizes the landed SHA", func(t *testing.T) {
		probe(t, []ciReceipt{train}, repo.newest, "true", "ci:push", trainJobs, "releases:success")
	})
	t.Run("main push authorizes its SHA", func(t *testing.T) {
		probe(t, []ciReceipt{main}, repo.newest, "true", "ci:push", mainJobs, "releases:success")
	})
	wrongTree := repo.git(t, "rev-parse", repo.older+"^{tree}")
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"partial CI dispatch", "event", "workflow_dispatch"},
		{"native merge group", "event", "merge_group"},
		{"non-train push", "head_branch", "legion/topic"},
		{"foreign head repository", "head_repository", object{"full_name": "someone/legion"}},
		{"foreign workflow repository", "repository", object{"full_name": "someone/legion"}},
		{"different tree", "head_commit", object{"tree_id": wrongTree}},
		{"incomplete run", "status", "in_progress"},
		{"cancelled run", "conclusion", "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Keep the ci job green so accepting the wrong run would authorize a release.
			invalid := ciReceipt{with(train.run, tc.field, tc.value), train.attempts}
			probe(t, []ciReceipt{invalid}, "", "false", "ci:push")
		})
	}
	prior := with(with(job, "run_attempt", 1), "id", stage.id*10+1)
	for _, tc := range []struct {
		name string
		jobs []object
	}{
		{"missing ci job", []object{}},
		{"another job name", []object{with(job, "name", "test-arm64")}},
		{"duplicate ci jobs", []object{job, with(job, "id", stage.id*10+3)}},
		{"incomplete ci job", []object{with(job, "status", "in_progress")}},
		{"failed ci job despite a passing prior attempt", []object{with(job, "conclusion", "failure")}},
		{"skipped ci job", []object{with(job, "conclusion", "skipped")}},
		{"ci job reports another run", []object{with(job, "run_id", mainCI.id)}},
		{"ci job reports another attempt", []object{prior}},
		{"ci job reports the receiving SHA instead of the train head", []object{with(job, "head_sha", repo.newest)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := ciReceipt{train.run, map[int][]object{1: {prior}, 2: tc.jobs}}
			probe(t, []ciReceipt{invalid}, "", "false", "ci:push", trainJobs)
		})
	}
	t.Run("a second eligible run can prove the tree on its own attempt", func(t *testing.T) {
		invalid := ciReceipt{train.run, map[int][]object{2: {with(job, "run_id", mainCI.id)}}}
		probe(t, []ciReceipt{invalid, main}, repo.newest, "true", "ci:push", trainJobs, mainJobs, "releases:success")
	})
	t.Run("manual release fails without full CI", func(t *testing.T) {
		partial := ciReceipt{with(main.run, "event", "workflow_dispatch"), main.attempts}
		_, manual := w.productionSlot(t, finalDispatch.at(repo.newest), nil)
		d := repo.preflight(t, manual, gateEvidence{ci: []ciReceipt{partial}})
		want(t, "manual intake result", d.status, "failure")
		want(t, "no release pin", expressionText(d.outputs["release_sha"]), "")
		wantSlice(t, "partial CI never read as a release receipt", repo.trace(t), []string{"ci:push"})
		wantNames(t, w.reachedBuilds(t, manual, gates, builds, d), nil)
	})
}

func replayTrainCompletion(t *testing.T, w workflows, repo gitReceipts, gates, roots, builds names) {
	t.Helper()
	source := stage.at(repo.older)
	train := repo.ciReceipt(t, source, repo.older, 2)
	main := repo.ciReceipt(t, mainCI.at(repo.newest), repo.newest, 1)
	moved := finalPush.at(repo.newest).as(-8, "workflow_run")
	movedSlot, movedCtx := w.productionSlot(t, moved, &source)
	holder := finalPush.at(repo.seed).as(-9, "push")
	holderSlot, _ := w.productionSlot(t, holder, nil)
	for _, tc := range []struct {
		name, push, pin, tested string
		receipts                []ciReceipt
		reads                   []string
	}{
		{"tested receiver", repo.newest, repo.newest, "true", []ciReceipt{train, main},
			[]string{"ci:push", jobsKey(mainCI.id, 1), "releases:success"}},
		{"untested receiver", repo.older, "", "false", []ciReceipt{train}, []string{"ci:push"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			push := finalPush.at(tc.push)
			pushSlot, pushCtx := w.productionSlot(t, push, nil)
			evidence := gateEvidence{ci: tc.receipts}
			control := repo.preflight(t, pushCtx, evidence)
			want(t, "queued push independently qualifies", control.outputs["release_sha"], any(push.sha))
			wantNames(t, w.reachedBuilds(t, pushCtx, gates, roots, control), roots)
			q := newQueue()
			want(t, "holder starts", q.enter(holderSlot, holder.id), "running")
			want(t, "push waits", q.enter(pushSlot, push.id), "pending")
			want(t, "train completion replaces push", q.enter(movedSlot, moved.id), "pending")
			wantSlice(t, "cancelled push", q.cancelled, []int64{push.id})
			want(t, "holder still active", q.active[holderSlot.group], holder.id)
			wantPromoted(t, q, holderSlot, moved.id)
			d := repo.preflight(t, movedCtx, evidence)
			want(t, "promoted completion finishes intake", d.status, "success")
			want(t, "promoted completion pin", expressionText(d.outputs["release_sha"]), tc.pin)
			want(t, "receiving tree independently tested", d.steps["check"]["tested"], any(tc.tested))
			wantSlice(t, "only read job evidence for the receiving tree", repo.trace(t), tc.reads)
			if tc.pin == "" {
				wantNames(t, w.reachedBuilds(t, movedCtx, gates, builds, d), nil)
			} else {
				wantNames(t, w.reachedBuilds(t, movedCtx, gates, roots, d), roots)
			}
			wantFinished(t, q, movedSlot)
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
