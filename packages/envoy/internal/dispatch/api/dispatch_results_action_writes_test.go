package api

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testtmp"
)

// storedAt is each result stored at commit, by its check: its verdict, its job and its leg.
func (s *resultsActionSuite) storedAt(t *testing.T, rig *actionsResultsRig, commit string) map[string]string {
	t.Helper()
	stored := map[string]string{}
	for _, result := range rig.readAt(t, commit) {
		p := result.Attestation.Predicate
		stored[p.Check] = p.Verdict + " " + p.Job + " " + p.Leg
	}
	return stored
}

// wrote fails the test unless the run ended green after Bun's install and the join, with the
// tailnet pair of event, and Dispatch holds exactly want, every result of the rig, at commit.
func (s *resultsActionSuite) wrote(t *testing.T, rig *actionsResultsRig, run resultsActionRun, event, commit string, want map[string]string) {
	t.Helper()
	if run.codes["plan"] != 0 || run.codes["report"] != 0 {
		t.Fatalf("plan exited %d and report %d, want 0 and 0\nplan:\n%s%s\nreport:\n%s%s", run.codes["plan"], run.codes["report"],
			run.stdout["plan"], run.stderr["plan"], run.stdout["report"], run.stderr["report"])
	}
	if !run.setUpBun || !slices.Equal(run.installed, []string{"install"}) {
		t.Errorf("the run set up Bun %v and installed the workspace %q times, want Bun set up and one install", run.setUpBun, run.installed)
	}
	wantJoin := maps.Clone(resultsActionTailnetPairs[event])
	wantJoin["tags"], wantJoin["use-cache"], wantJoin["timeout"], wantJoin["retry"] = "tag:dispatch-results", "false", "20s", "2"
	if !maps.Equal(run.joined, wantJoin) {
		t.Errorf("the tailnet step got %v, want %v", run.joined, wantJoin)
	}
	if got := s.storedAt(t, rig, commit); !maps.Equal(got, want) {
		t.Errorf("Dispatch holds at %s\n%v\nwant\n%v", commit, got, want)
	}
	rig.holds(t, len(want))
	if errs := run.annotations("::error"); len(errs) != 0 {
		t.Errorf("the run printed the errors %q", errs)
	}
}

func (s *resultsActionSuite) legs(leg string) map[string]string {
	return map[string]string{
		legPassCheck:  "pass " + legsJob + " " + leg,
		legFailCheck:  "fail " + legsJob + " " + leg,
		legNoEndCheck: "could_not_run " + legsJob + " " + leg,
	}
}

func (s *resultsActionSuite) writesALegsReport(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
	if !slices.Equal(run.built, []string{"spec-check", "ci-report"}) {
		t.Errorf("the run built %q, want spec-check, then ci-report", run.built)
	}
}

// The merge bot's staging push, automation/merge-bot/<staging>/<n>, is a run R5 admits: its leg
// joins the tailnet with the push identity and writes each check at the pushed commit, its check
// run's head_sha.
func (s *resultsActionSuite) writesAStagingPushsReport(t *testing.T) {
	rig, served := s.newRig(t)
	claims := []func(map[string]any){eventRun("push", actionsStagingRef, s.repo.queue, resultsActionLegCheckRun), workflowRefs(resultsActionCalledPath)}
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "push", claims, s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "push", s.repo.queue, s.legs("leg 3"))
}

// A staging push whose config holds no push identity yet still writes to the configured url, and
// says so as an error annotation, since the leg's step continues on error and a quiet skip would
// hide the missing identity.
func (s *resultsActionSuite) writesAStagingPushWithNoIdentityLoudly(t *testing.T) {
	rig, served := s.newRig(t)
	config := s.configOf(served, actionsProject)
	delete(config["tailnet"].(map[string]any), "push")
	claims := []func(map[string]any){eventRun("push", actionsStagingRef, s.repo.queue, resultsActionLegCheckRun), workflowRefs(resultsActionCalledPath)}
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "push", claims, map[string]string{"config": s.configInput(config), "report": s.report}, true)
	if run.codes["plan"] != 0 || run.codes["report"] != 0 || run.joined != nil {
		t.Fatalf("plan exited %d, report %d, joined %v; want 0, 0 and no join\n%s%s", run.codes["plan"], run.codes["report"], run.joined, run.stdout["plan"], run.stdout["report"])
	}
	if errs := run.annotations("::error"); len(errs) != 1 || !strings.Contains(errs[0], "no tailnet.push.client_id or tailnet.push.audience") {
		t.Errorf("the run printed the errors %q, want the one that names the missing push identity", errs)
	}
	if got := s.storedAt(t, rig, s.repo.queue); !maps.Equal(got, s.legs("leg 3")) {
		t.Errorf("Dispatch holds %v, want %v", got, s.legs("leg 3"))
	}
}

func (s *resultsActionSuite) writesPastAFailedJoin(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true, resultsActionVariant{joinFails: true})
	if run.codes["tailnet"] != 1 {
		t.Fatalf("tailnet exited %d, want the failed join", run.codes["tailnet"])
	}
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
	want := "::notice title=Dispatch tailnet join failed::The Tailscale join failed; still reporting results to the configured url"
	if notices := run.annotations("::notice"); !slices.Equal(notices, []string{want}) {
		t.Errorf("the notices are %q, want the one %q", notices, want)
	}
	if run.tokens != 2 {
		t.Errorf("the action asked for %d tokens, want the plan's and the reporter's", run.tokens)
	}
}

// join-tailnet userspace, test-browser's: the host join (tailscale/github-action, which needs
// sudo) does not run, and the report step runs report.sh through userspace.sh. The test's
// environment names no RUNNER_ARCH, so userspace.sh's join fails before any download, as a join
// that cannot happen must: one notice that names the failure, and every result still written.
func (s *resultsActionSuite) writesPastAFailedUserspaceJoin(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report, "join-tailnet": "userspace"}), true)
	if run.codes["plan"] != 0 || run.codes["report"] != 0 {
		t.Fatalf("plan exited %d and report %d, want 0 and 0\n%s%s", run.codes["plan"], run.codes["report"], run.stdout["report"], run.stderr["report"])
	}
	if run.joined != nil || run.outputs["tailnet"] != "false" || run.outputs["userspace"] != "true" {
		t.Errorf("joined %v, outputs tailnet %q and userspace %q; want no host join, false and true", run.joined, run.outputs["tailnet"], run.outputs["userspace"])
	}
	if got := s.storedAt(t, rig, s.repo.queue); !maps.Equal(got, s.legs("leg 3")) {
		t.Errorf("Dispatch holds %v, want %v", got, s.legs("leg 3"))
	}
	rig.holds(t, len(s.legs("leg 3")))
	if errs := run.annotations("::error"); len(errs) != 0 {
		t.Errorf("the run printed the errors %q", errs)
	}
	want := "::notice title=Dispatch tailnet join failed::the userspace join needs a Linux x64 runner and the event identity; still reporting results to the configured url"
	if notices := run.annotations("::notice"); !slices.Contains(notices, want) {
		t.Errorf("the notices are %q, want one that is %q", notices, want)
	}
}

// resultsActionInvocation writes, in a new directory named ordinary, the capture of one Bazel
// invocation that ran one sh_test, //example:checks_test, which passed, under --config=ci alone,
// and answers the directory.
func resultsActionInvocation(t *testing.T) string {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "ordinary")
	if err := os.Mkdir(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	id := `{"label":"//example:checks_test","configuration":{"id":"cfg"},"run":1,"shard":1,"attempt":1}`
	for name, content := range map[string]string{
		"bep.json": `{"id":{"targetConfigured":{"label":"//example:checks_test"}},"configured":{"targetKind":"sh_test rule","tag":[]}}` + "\n" +
			`{"id":{"testResult":` + id + `},"testResult":{"status":"PASSED"}}` + "\n" +
			`{"id":{"testSummary":{"label":"//example:checks_test","configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":"PASSED","totalRunCount":1}}` + "\n" +
			`{"id":{"buildMetrics":{}},"lastMessage":true,"buildMetrics":{}}` + "\n",
		"test-results.jsonl": `{"id":` + id + `,"status":"PASSED"}` + "\n",
		"configs.json":       `["ci"]`,
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

// A failed setup of Bun leaves the dispatch command, which runs under Bun, unable to run: the
// workspace's install is skipped, the join and the step report still run, no spec check is
// written, one error annotation says why, and the step fails; the job's Bazel invocation is still
// sent. This rig's server has no ci-targets route and answers it with Go's plain `404 page not
// found`, which proves the request reached it, and which ci-report writes as failed, with an error
// annotation of its own.
func (s *resultsActionSuite) sendsBazelReportsPastAFailedBunSetup(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun),
		s.inputsOf(served, actionsProject, map[string]string{"report": s.report, "bazel-results": resultsActionInvocation(t), "unit": "envoy-go"}), true,
		resultsActionVariant{bunFails: true})
	if run.codes["plan"] != 0 || run.codes["bun"] != 1 || run.codes["report"] != 1 {
		t.Fatalf("plan exited %d, bun %d and report %d, want 0, 1 and 1\nplan:\n%s%s\nreport:\n%s%s", run.codes["plan"], run.codes["bun"], run.codes["report"],
			run.stdout["plan"], run.stderr["plan"], run.stdout["report"], run.stderr["report"])
	}
	if _, ran := run.codes["install"]; ran || len(run.installed) != 0 {
		t.Errorf("the workspace's install ran after Bun's setup failed: installed %q", run.installed)
	}
	wantJoin := maps.Clone(resultsActionTailnetPairs["merge_group"])
	wantJoin["tags"], wantJoin["use-cache"], wantJoin["timeout"], wantJoin["retry"] = "tag:dispatch-results", "false", "20s", "2"
	if !maps.Equal(run.joined, wantJoin) {
		t.Errorf("the tailnet step got %v, want %v", run.joined, wantJoin)
	}
	want := []string{
		"::error title=Dispatch results not written::no spec check result of this job is written: the dispatch command runs under Bun, and Bun's setup ended failure and the workspace's install skipped",
		"::error title=Dispatch target report not stored::Bazel report 1 of ordinary: Dispatch answered 404 to POST /api/v2/projects/" + actionsProject + "/ci-targets: 404 page not found",
	}
	if errs := run.annotations("::error"); !slices.Equal(errs, want) {
		t.Errorf("the run printed the errors %q, want %q", errs, want)
	}
	rig.holds(t, 0)
	var lines []string
	for line := range strings.Lines(run.stdout["report"]) {
		var sent struct{ Check, Outcome string }
		if json.Unmarshal([]byte(line), &sent) == nil && sent.Check != "" {
			lines = append(lines, sent.Check+" "+sent.Outcome)
		}
	}
	if !slices.Equal(lines, []string{"Bazel report 1 of ordinary failed"}) {
		t.Errorf("the step report's Bazel lines are %q, want the one sent report, failed on the rig's 404\n%s%s", lines, run.stdout["report"], run.stderr["report"])
	}
}

// A write token whose exp is 100 s away, less than ci-report's bound of a call and its margin, as
// after a plan, an install and a join that took most of a token's five minutes: before each call
// ci-report asks the runner's token endpoint again, with the runner's bearer and the audience the
// step report hands it, the config's, and every result is written. The stand-in answers that same
// token again, as near its exp, so each of the three calls asks once.
func (s *resultsActionSuite) renewsAWriteTokenNearItsExp(t *testing.T) {
	rig, served := s.newRig(t)
	near := func(claims map[string]any) { claims["exp"] = time.Now().Add(100 * time.Second).Unix() }
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", append(s.queueRunOf(resultsActionLegCheckRun), near),
		s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
	if calls := len(s.legs("leg 3")); run.tokens != 2+calls {
		t.Errorf("the action asked for %d tokens, want the plan's, the report step's and one before each of the %d calls", run.tokens, calls)
	}
}

// R4: success gives pass, failure fail, and cancelled could_not_run; a listed check of another
// job, envoy-go (alone)'s, gets no result.
func (s *resultsActionSuite) writesALegsOutcomes(t *testing.T) {
	rig, served := s.newRig(t)
	outcomes := legPassCheck + "=success\n" + legFailCheck + "=failure\n" + legNoEndCheck + "=cancelled\n" + aloneCheck + "=success\n"
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"outcomes": outcomes}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
}

// A job's name that ends in parentheses of its own is no leg: its check run is its job, and a
// function that read the parentheses as a leg would write the checks of envoy-go / envoy-go.
func (s *resultsActionSuite) writesTheAloneJobsCheck(t *testing.T) {
	rig, served := s.newRig(t)
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionAloneCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, map[string]string{aloneCheck: "pass " + aloneJob + " "})
}

// A pull request's run checks out the merge commit, one commit deep, and its check run names
// the pull request's head: the action fetches the head, plans from its spec files, which lack
// the check its base added, and writes at it.
func (s *resultsActionSuite) writesAPullRequestsLegAtItsHead(t *testing.T) {
	rig, served := s.newRig(t)
	checkout := s.repo.checkout(t, "pull")
	run := s.runAction(t, rig, checkout, "pull_request", s.pullRunInto(resultsActionDefaultBranch), s.inputsOf(served, actionsProject, map[string]string{"report": s.report}), true)
	s.wrote(t, rig, run, "pull_request", s.repo.head, s.legs("leg 3"))
	if read := rig.readAt(t, s.repo.merged); len(read) != 0 {
		t.Errorf("Dispatch holds %d results at the merge commit, want none", len(read))
	}
}

// A Go test job writes several go test -json files, and the step gives report a pattern of
// them: each file it matches is a report of its own, so the probe's report cut in two files
// writes what the whole report writes.
func (s *resultsActionSuite) writesEachFileAPatternMatches(t *testing.T) {
	rig, served := s.newRig(t)
	whole, err := os.ReadFile(s.report)
	if err != nil {
		t.Fatal(err)
	}
	var claims, rest strings.Builder
	for event := range strings.Lines(string(whole)) {
		var e struct{ Package string }
		if err := json.Unmarshal([]byte(event), &e); err != nil {
			t.Fatalf("the probe's report holds a line that is no event: %q (%v)", event, err)
		}
		if e.Package == "example.com/acme/probe/claims" {
			claims.WriteString(event)
		} else {
			rest.WriteString(event)
		}
	}
	events := filepath.Join(testtmp.Without(t, "", resultsActionPatternChars), "go-test-events")
	if err := os.MkdirAll(filepath.Join(events, "cpu"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"claims.jsonl": claims.String(), "rest.jsonl": rest.String(), "cpu/samples.jsonl": "not a go test report\n"} {
		if err := os.WriteFile(filepath.Join(events, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := s.runAction(t, rig, s.repo.checkout(t, "queue"), "merge_group", s.queueRunOf(resultsActionLegCheckRun), s.inputsOf(served, actionsProject, map[string]string{"report": filepath.Join(events, "*.jsonl")}), true)
	s.wrote(t, rig, run, "merge_group", s.repo.queue, s.legs("leg 3"))
}
