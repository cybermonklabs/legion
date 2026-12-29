package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	checkStateMember   = brokerTestPerson
	checkStateOutsider = "bob"
	checkStateLimited  = "carol"
	checkStateWriter   = "dave"
	checkStateReason   = "the-hidden-retraction-reason"
)

type checkStateRig struct {
	*privateProjectRig
}

func newCheckStateRig(t *testing.T) checkStateRig {
	t.Helper()
	rig := checkStateRig{newPrivateProjectRig(t, resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(base, commit string) (int, string) {
			switch {
			case base == strayCommit && commit == mergeCommit:
				return http.StatusBadGateway, "Bad Gateway"
			case base == "main" && commit != headCommit && commit != newHeadCommit, base == integrationCommit && commit == mergeCommit:
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		}))}
	setDefaultRepository(t, rig.handler, brokerTestProject, closeCheckRepo)
	seedMember(t, rig.database, rig.deps, checkStateOutsider, "full", "")
	seedMember(t, rig.database, rig.deps, checkStateLimited, "restricted", brokerTestProject)
	seedMember(t, rig.database, rig.deps, checkStateWriter, "full", privateTestProject)
	return rig
}

func (r checkStateRig) verified(t *testing.T, title, verification string) (owner, hidden string) {
	t.Helper()
	owner = r.issue(t, brokerTestProject, title, nil)
	return owner, r.recorder(t, owner, verification)
}

func (r checkStateRig) recorder(t *testing.T, owner, verification string) string {
	t.Helper()
	closeCheckDocument(t, r.handler, owner, verification)
	return r.issue(t, privateTestProject, "Records results of "+owner, map[string]any{"parent": owner})
}

func (r checkStateRig) merged(t *testing.T, owner string, number int) string {
	t.Helper()
	writePullRequestHeads(t, r.database, pullRequestHead{
		repo: closeCheckRepo, number: number, state: "merged", issue: owner, mergedAt: &mergedHeadsAt,
	})
	return fmt.Sprintf("%040d", number)
}

func (r checkStateRig) record(t *testing.T, owner, issue, check, role, verdict, commit string) string {
	t.Helper()
	body := resultBody("dispatch://"+owner+"/artifact/verification-md#b-"+check, verdict, commit, map[string]any{
		"role": role, "observed": "observed on " + issue,
	})
	if verdict == "fail" {
		body["failed"] = 1
	}
	send := func() *httptest.ResponseRecorder { return recordResult(t, r.handler, issue, body) }
	if role == "" && issue != owner {
		send = func() *httptest.ResponseRecorder {
			return dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, checkStateWriter)
		}
	}
	response := send()
	requireTaken(t, "record "+verdict+" of "+check+" on "+issue, response, http.StatusCreated)
	return decodeBody[recordedResult](t, response).Result.ID
}

func (r checkStateRig) retract(t *testing.T, result string) {
	t.Helper()
	requireTaken(t, "retract "+result, r.asPerson(t, http.MethodPost, "/api/v1/results/"+result+"/retract",
		map[string]any{"reason": checkStateReason}), http.StatusCreated)
}

func (r checkStateRig) checks(t *testing.T, reader, path string) (map[string]displaymodel.CheckBlock, string) {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodGet, path, nil, reader)
	requireTaken(t, reader+" reads "+path, response, http.StatusOK)
	checks := map[string]displaymodel.CheckBlock{}
	if strings.HasPrefix(path, "/api/v1/") {
		for _, check := range decodeBody[issueResults](t, response).Checks {
			checks[check.BlockID] = check
		}
	} else {
		for _, check := range decodeBody[issueChecksV2](t, response).Items {
			checks[check.BlockID] = check.CheckBlock
		}
	}
	return checks, response.Body.String()
}

func requireNoHiddenResult(t *testing.T, what, body, hiddenIssue string, hidden []string) {
	t.Helper()
	for _, word := range append([]string{hiddenIssue, "tester", checkStateWriter, checkStateReason}, hidden...) {
		if strings.Contains(body, word) {
			t.Errorf("%s names %q, which comes from a hidden result: %s", what, word, body)
		}
	}
}

func resultIDs(check displaymodel.CheckBlock) []string {
	ids := make([]string, 0, len(check.Results))
	for _, result := range check.Results {
		ids = append(ids, result.ID)
	}
	return ids
}

func stateLine(answer, reason string, roles []string, noRole bool, results []string, commit string) string {
	return fmt.Sprintf("%s %q from %v no_role=%t by %v at %q", answer, reason, roles, noRole, results, commit)
}

func stateLines(stands displaymodel.CheckPassStands) string {
	lines := []string{stateLine(stands.Answer, stands.Reason, stands.Roles, stands.NoRole, stands.Results, stands.Commit)}
	for _, subject := range stands.Subjects {
		lines = append(lines, stateLine(subject.Answer, subject.Reason, subject.Roles, subject.NoRole, subject.Results, subject.Basis.Commit))
	}
	slices.Sort(lines[1:])
	return strings.Join(lines, "\n")
}

func openHeadLines(answer, reason string, roles []string, noRole bool, results ...string) string {
	return stateLine(answer, reason, roles, noRole, nil, "") + "\n" + stateLine(answer, reason, roles, noRole, results, headCommit)
}

func TestTheStateOfACheckCountsResultsItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newCheckStateRig(t)
	var verification strings.Builder
	for _, check := range []string{"b1", "b2", "b3", "b4", "b5", "b6"} {
		verification.WriteString(ciCheckBlock(check, ciCheckOrdinary) + "\n")
	}
	for _, check := range []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8"} {
		verification.WriteString(ciCheckBlock(check, `when="after_merge"`) + "\n")
	}
	for _, check := range []string{"d1", "d2"} {
		verification.WriteString(ciCheckBlock(check, `when="default_branch"`) + "\n")
	}
	for _, check := range []string{"l1", "l2", "l3"} {
		verification.WriteString(ciCheckBlock(check, `when="after_merge" subject="production" program="worker"`) + "\n")
	}
	owner, hidden := rig.verified(t, "Owns the checks", verification.String())
	storeOpenHead(t, rig, owner, 70, headCommit)
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, mergeCommit, owner, "main", mergeCommit)
	postDeploy(t, rig.handler, deployBody("worker", integrationCommit), http.StatusCreated)

	type recorded struct{ check, role, verdict, commit string }
	seen := map[string][]string{}
	for _, result := range []recorded{
		{"b3", "implementer", "pass", headCommit}, {"b3", "reviewer", "pass", headCommit},
		{"b4", "implementer", "pass", headCommit}, {"b5", "implementer", "pass", headCommit}, {"b6", "", "pass", headCommit},
		{"a3", "implementer", "pass", mergeCommit}, {"a5", "implementer", "pass", mergeCommit},
		{"a6", "implementer", "pass", mergeCommit}, {"a7", "", "pass", mergeCommit},
		{"a8", "implementer", "pass", mergeCommit}, {"a8", "", "pass", mergeCommit}, {"a8", "implementer", "fail", integrationCommit},
		{"l3", "", "pass", integrationCommit},
	} {
		seen[result.check] = append([]string{rig.record(t, owner, owner, result.check, result.role, result.verdict, result.commit)}, seen[result.check]...)
	}
	results, checksV2 := "/api/v1/issues/"+owner+"/results", "/api/v2/issues/"+owner+"/checks"
	without, _ := rig.checks(t, checkStateOutsider, results+"?results=standing")

	var hiddenIDs []string
	for _, result := range []recorded{
		{"b1", "tester", "pass", headCommit}, {"b2", "", "pass", headCommit}, {"b3", "tester", "fail", headCommit},
		{"b4", "tester", "pass", headCommit}, {"b5", "tester", "fail", headCommit}, {"b6", "tester", "pass", headCommit},
		{"a1", "tester", "pass", mergeCommit}, {"a2", "", "pass", mergeCommit}, {"a3", "tester", "fail", integrationCommit},
		{"a4", "tester", "pass", strayCommit}, {"a5", "tester", "pass", mergeCommit}, {"a6", "tester", "pass", integrationCommit},
		{"a7", "tester", "pass", mergeCommit}, {"a8", "tester", "pass", mergeCommit},
		{"d1", "tester", "pass", mergeCommit}, {"d2", "", "pass", mergeCommit},
		{"l1", "tester", "pass", integrationCommit}, {"l2", "", "pass", integrationCommit}, {"l3", "tester", "pass", integrationCommit},
	} {
		id := rig.record(t, owner, hidden, result.check, result.role, result.verdict, result.commit)
		hiddenIDs = append(hiddenIDs, id)
		if result.check == "b5" {
			rig.retract(t, id)
		}
	}
	rig.checks(t, checkStateMember, results)
	for _, path := range []string{results, results + "?results=standing", results + "?at=" + headCommit, checksV2} {
		_, member := rig.checks(t, checkStateMember, path)
		if _, outsider := rig.checks(t, checkStateOutsider, path); outsider != member || !strings.Contains(outsider, hiddenIDs[0]) {
			t.Errorf("with every project public, %s answers one person %s\nand another %s\nwant one answer that names %s", path, member, outsider, hiddenIDs[0])
		}
	}
	rig.makePrivate(t)

	implementer := []string{"implementer"}
	want := map[string]string{
		"b1": openHeadLines("yes", "", nil, false),
		"b2": openHeadLines("yes", "", nil, false),
		"b3": openHeadLines("unknown", "pass_and_fail", nil, false, seen["b3"][0]),
		"b4": openHeadLines("yes", "", implementer, false, seen["b4"]...),
		"b5": openHeadLines("yes", "", implementer, false, seen["b5"]...),
		"b6": openHeadLines("yes", "", nil, true, seen["b6"]...),
		"a1": stateLine("yes", "", nil, false, nil, ""),
		"a2": stateLine("yes", "", nil, false, nil, ""),
		"a3": stateLine("no", "fail", nil, false, nil, ""),
		"a4": stateLine("unknown", "not_placed", nil, false, nil, ""),
		"a5": stateLine("yes", "", implementer, false, seen["a5"], mergeCommit),
		"a6": stateLine("yes", "", implementer, false, seen["a6"], mergeCommit),
		"a7": stateLine("yes", "", nil, true, seen["a7"], mergeCommit),
		"a8": stateLine("yes", "", implementer, true, nil, mergeCommit),
		"d1": stateLine("yes", "", nil, false, nil, ""),
		"d2": stateLine("yes", "", nil, false, nil, ""),
		"l1": stateLine("yes", "", nil, false, nil, ""),
		"l2": stateLine("yes", "", nil, false, nil, ""),
		"l3": stateLine("yes", "", nil, true, seen["l3"], integrationCommit),
	}
	for _, path := range []string{results, checksV2} {
		member, _ := rig.checks(t, checkStateMember, path)
		for _, reader := range []string{checkStateOutsider, checkStateLimited} {
			got, body := rig.checks(t, reader, path)
			requireNoHiddenResult(t, reader+"'s read of "+path, body, hidden, hiddenIDs)
			for check, lines := range want {
				stands := got[check].PassStands
				if stands.Answer != member[check].PassStands.Answer || stands.Reason != member[check].PassStands.Reason {
					t.Errorf("%s reads %s as %s %q at %s, and a member of both projects as %s %q", reader, check, stands.Answer, stands.Reason,
						path, member[check].PassStands.Answer, member[check].PassStands.Reason)
				}
				if read := stateLines(stands); read != lines {
					t.Errorf("%s reads the state of %s at %s as\n%s\nwant\n%s\n(a member of both projects reads\n%s)", reader, check, path, read, lines,
						stateLines(member[check].PassStands))
				}
				if ids := resultIDs(got[check]); !slices.Equal(ids, seen[check]) {
					t.Errorf("%s reads the results %v of %s at %s, want %v", reader, ids, check, path, seen[check])
				}
			}
		}
	}

	standing, body := rig.checks(t, checkStateOutsider, results+"?results=standing")
	requireNoHiddenResult(t, "the standing results", body, hidden, hiddenIDs)
	counted := func(check displaymodel.CheckBlock) string {
		if check.ResultCount == nil {
			return "no count"
		}
		return fmt.Sprintf("%d results, shown %v", *check.ResultCount, resultIDs(check))
	}
	for check, before := range without {
		if after := counted(standing[check]); after != counted(before) {
			t.Errorf("results=standing answers %s of %s, want the %s of a database without the hidden result", after, check, counted(before))
		}
	}

	cut := settledResultsCut(t, rig.database, rig.served)
	past := func(reader string) string {
		response := dispatchRequest(t, rig.handler, http.MethodGet, withAsOf(t, results, cut), nil, reader)
		requireTaken(t, reader+" reads the past", response, http.StatusOK)
		return response.Body.String()
	}
	if body := past(checkStateMember); !strings.Contains(body, hiddenIDs[0]) {
		t.Errorf("a member's read of the past does not hold the result %s: %s", hiddenIDs[0], body)
	}
	for _, reader := range []string{checkStateOutsider, checkStateLimited} {
		body := past(reader)
		requireNoHiddenResult(t, reader+"'s read of the past", body, hidden, hiddenIDs)
		if !strings.Contains(body, seen["b3"][0]) {
			t.Errorf("%s's read of the past lacks the visible result %s: %s", reader, seen["b3"][0], body)
		}
	}
}

// A result that a hidden issue recorded keeps a ci_check off its check for a person outside that project as for a
// member, in the same words, and the refused write leaves settlement nothing to take back.
func TestAHiddenResultKeepsACICheckOffItsCheckForEverybody(t *testing.T) {
	t.Parallel()
	rig := newCheckStateRig(t)
	owner, hidden := rig.verified(t, "Owns the checks", ciCheckBlock("c1", ciCheckOrdinary)+"\n"+ciCheckBlock("c2", ciCheckOrdinary))
	storeOpenHead(t, rig, owner, 70, headCommit)
	result := rig.record(t, owner, hidden, "c1", "", "pass", headCommit)
	rig.makePrivate(t)

	artifacts := "/api/v1/issues/" + owner + "/artifacts"
	document := artifactIDNamed(t, rig.handler, artifacts, "verification.md")
	before := documentMarkdown(t, rig.handler, document)
	give := func(check string) map[string]any {
		return map[string]any{"ops": []map[string]any{{
			"op": "retype", "block": check, "type": "check",
			"attributes": map[string]any{"negative_control": ciCheckNegativeControl, "ci_check": ciCheckRun},
		}}}
	}
	for _, write := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v1/artifacts/" + document + "/edits", give("c1")},
		{"/api/v2/artifacts/" + document + "/edits", give("c1")},
		{artifacts, map[string]any{
			"name": "verification.md", "content": ciCheckBlock("c1", ciCheckKept) + "\n" + ciCheckBlock("c2", ciCheckOrdinary),
			"precondition": uploadBase(t, rig.handler, document),
		}},
	} {
		refused := func(login string) string {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodPost, write.path, write.body, login)
			expectRefusal(t, login+" gives c1 a ci_check through "+write.path, response,
				http.StatusBadRequest, "INVALID_CI_CHECK", ciCheckRefusal("c1", ciCheckRecordedRule))
			return response.Body.String()
		}
		member, outsider := refused(checkStateMember), refused(checkStateOutsider)
		if outsider != member {
			t.Errorf("%s refuses a member with %s\nand an outsider with %s\nwant one refusal", write.path, member, outsider)
		}
		requireNoHiddenResult(t, "the refusal of "+write.path, outsider, hidden, []string{result})
	}
	awaitSettledDocuments(t, rig.database)
	if after := documentMarkdown(t, rig.handler, document); after != before {
		t.Errorf("verification.md after the refused writes = %q, want %q", after, before)
	}
	if events := ciCheckRefusalEvents(t, rig.handler, owner); len(events) != 0 {
		t.Errorf("block.invalid events after the refused writes = %+v, want none", events)
	}
	requireTaken(t, "an outsider gives a ci_check to a check with no result", dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v2/artifacts/"+document+"/edits", give("c2"), checkStateOutsider), http.StatusOK)
}

func storeOpenHead(t *testing.T, rig checkStateRig, owner string, number int, commit string) {
	t.Helper()
	gateRig{served: rig.served, issue: owner, repo: closeCheckRepo}.head(t, number, fmt.Sprintf("legion/work-%d", number), commit, nil)
}

func TestAHiddenPassWithNoRoleIsNamedAtNoHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStateRig(t)
	owner, hidden := rig.verified(t, "Has two open pull requests",
		ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("k2", ciCheckOrdinary)+"\n"+ciCheckBlock("k3", ciCheckOrdinary))
	heads := []string{headCommit, newHeadCommit}
	var hiddenIDs, both []string
	for index, head := range heads {
		storeOpenHead(t, rig, owner, 70+index, head)
		both = append(both, rig.record(t, owner, owner, "k2", "", "pass", head))
		for _, check := range []string{"k1", "k2", "k3"} {
			hiddenIDs = append(hiddenIDs, rig.record(t, owner, hidden, check, "", "pass", head))
		}
	}
	first := rig.record(t, owner, owner, "k3", "", "pass", heads[0])
	rig.makePrivate(t)

	at := func(index int, noRole bool, results ...string) string {
		return stateLine("yes", "", nil, noRole, results, heads[index])
	}
	want := map[string][]string{
		"k1": {stateLine("yes", "", nil, false, nil, ""), at(0, false), at(1, false)},
		"k2": {stateLine("yes", "", nil, true, nil, ""), at(0, true, both[0]), at(1, true, both[1])},
		"k3": {stateLine("yes", "", nil, false, nil, ""), at(0, true, first), at(1, false)},
	}
	for _, path := range []string{"/api/v1/issues/" + owner + "/results", "/api/v2/issues/" + owner + "/checks"} {
		member, _ := rig.checks(t, checkStateMember, path)
		got, body := rig.checks(t, checkStateOutsider, path)
		requireNoHiddenResult(t, "the outsider's read of "+path, body, hidden, hiddenIDs)
		for check, lines := range want {
			slices.Sort(lines[1:])
			if !member[check].PassStands.NoRole {
				t.Errorf("a member of both projects reads the state of %s at %s as\n%s\nwant a pass of a session with no role", check, path, stateLines(member[check].PassStands))
			}
			if read := stateLines(got[check].PassStands); read != strings.Join(lines, "\n") {
				t.Errorf("the outsider reads the state of %s at %s as\n%s\nwant\n%s", check, path, read, strings.Join(lines, "\n"))
			}
		}
	}
}

func TestTheMergeGateAndAnOutsiderReadOneState(t *testing.T) {
	t.Parallel()
	rig := newCheckStateRig(t)
	owner, hidden := rig.verified(t, "Waits at the gate", ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("k2", ciCheckOrdinary))
	storeOpenHead(t, rig, owner, 70, headCommit)
	hiddenIDs := []string{
		rig.record(t, owner, hidden, "k1", "tester", "pass", headCommit),
		rig.record(t, owner, hidden, "k2", "tester", "fail", headCommit),
	}
	rig.makePrivate(t)

	gate, err := NewGateReader(rig.served.deps, nil).ResultsAt(t.Context(), owner, headCommit, closeCheckRepo, "", 70)
	if err != nil || !gate.Read || !slices.Equal(gate.Failing, []string{"k2"}) {
		t.Errorf("the gate reads %+v (%v), want k1 passed by the hidden result and k2 alone failing", gate, err)
	}
	for _, path := range []string{"/api/v1/issues/" + owner + "/results", "/api/v2/issues/" + owner + "/checks"} {
		got, body := rig.checks(t, checkStateOutsider, path+"?at="+headCommit)
		requireNoHiddenResult(t, "the outsider's read of "+path, body, hidden, hiddenIDs)
		for check, want := range map[string]string{
			"k1": stateLine("yes", "", nil, false, nil, headCommit),
			"k2": stateLine("no", "fail", nil, false, nil, headCommit),
		} {
			if read := stateLines(got[check].PassStands); read != want {
				t.Errorf("the outsider reads the state of %s at %s as %s, want %s", check, path, read, want)
			}
		}
	}
}

type checkStateClose struct {
	name   string
	method string
	path   func(key string) string
	body   func(t *testing.T, key string) map[string]any
	dryRun bool
	marked bool
}

func checkStateCloses(rig checkStateRig) []checkStateClose {
	plain := func(*testing.T, string) map[string]any { return map[string]any{"status": "done"} }
	marked := func(t *testing.T, key string) map[string]any {
		return map[string]any{"status": "done", "expected_sequence": readMarkedIssueState(t, rig.database, key).lastSeq, "write_id": uuid.NewString()}
	}
	at := func(version, suffix string) func(string) string {
		return func(key string) string { return "/api/" + version + "/issues/" + key + suffix }
	}
	return []checkStateClose{
		{name: "PATCH v1", method: http.MethodPatch, path: at("v1", ""), body: plain},
		{name: "PATCH v2", method: http.MethodPatch, path: at("v2", ""), body: plain},
		{name: "status-change", method: http.MethodPost, path: at("v1", "/status-change"), body: plain, dryRun: true},
		{name: "status-writes v1", method: http.MethodPost, path: at("v1", "/status-writes"), body: marked, marked: true},
		{name: "status-writes v2", method: http.MethodPost, path: at("v2", "/status-writes"), body: marked, marked: true},
	}
}

func (c checkStateClose) send(t *testing.T, rig checkStateRig, key, who string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	body := c.body(t, key)
	if dryRun {
		body["dry_run"] = true
	}
	return dispatchRequest(t, rig.handler, c.method, c.path(key), body, who)
}

func TestAHiddenResultDecidesACloseWhoeverAsks(t *testing.T) {
	t.Parallel()
	rig := newCheckStateRig(t)
	closes := checkStateCloses(rig)
	owners, fails := make([]string, len(closes)), make([]string, len(closes))
	for index, route := range closes {
		owner, hidden := rig.verified(t, "Closed by "+route.name, ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("k2", ciCheckOrdinary))
		head := rig.merged(t, owner, 20+index)
		rig.record(t, owner, owner, "k1", "implementer", "pass", head)
		rig.record(t, owner, hidden, "k2", "tester", "pass", head)
		owners[index], fails[index] = owner, rig.record(t, owner, hidden, "k1", "tester", "fail", head)
		requireTaken(t, "finish the recording issue", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"status": "done"}), http.StatusOK)
	}
	rig.makePrivate(t)
	for index, route := range closes {
		t.Run(route.name, func(t *testing.T) {
			owner := owners[index]
			for _, dryRun := range slices.Compact([]bool{route.dryRun, false}) {
				member := route.send(t, rig, owner, checkStateMember, dryRun)
				closeCheckRefusal(t, member, http.StatusConflict, closeCheckNotPassing, "k1 (unknown, pass_and_fail)")
				for _, who := range []string{checkStateOutsider, checkStateLimited} {
					if refused := route.send(t, rig, owner, who, dryRun); refused.Code != member.Code || refused.Body.String() != member.Body.String() {
						t.Errorf("the close by %s (dry_run %t) answers %d %s, and a member of both projects reads %d %s", who, dryRun,
							refused.Code, refused.Body, member.Code, member.Body)
					}
				}
			}
			closeCheckStatus(t, rig.database, owner, "triage", false)
			rig.retract(t, fails[index])
			if route.dryRun {
				requireTaken(t, "preview the close once the hidden fail is retracted", route.send(t, rig, owner, checkStateOutsider, true), http.StatusOK)
				closeCheckStatus(t, rig.database, owner, "triage", false)
			}
			requireTaken(t, "close by the hidden pass once the hidden fail is retracted", route.send(t, rig, owner, checkStateOutsider, false), http.StatusOK)
			closeCheckStatus(t, rig.database, owner, "done", true)
		})
	}
}

func TestTheEndOfAnOutageCountsHiddenResults(t *testing.T) {
	t.Parallel()
	rig := newCheckStateRig(t)
	rig.broker.Says("daemon", liveDaemonToken(rig.caller.jkt))
	send := func(body map[string]any) *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPost, "/api/v2/projects/"+brokerTestProject+"/legion-outages", "daemon", body)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return rig.serve(request)
	}
	joined := send(outageJoin(1, 1, brokerTestProject+"-1/task", "launch refused"))
	requireTaken(t, "open the outage", joined, http.StatusOK)
	owner := decodeBody[legionOutageRecord](t, joined).Issue
	hidden := rig.recorder(t, owner, ciCheckBlock("k1", ciCheckOrdinary))
	head := rig.merged(t, owner, 20)
	rig.record(t, owner, hidden, "k1", "tester", "pass", head)
	fail := rig.record(t, owner, hidden, "k1", "tester", "fail", head)
	rig.makePrivate(t)

	end := map[string]any{"action": "end", "item": 1, "effect": 2}
	closeCheckRefusal(t, send(end), http.StatusConflict, closeCheckNotPassing, "k1 (unknown, pass_and_fail)")
	rig.retract(t, fail)
	requireTaken(t, "end the outage by the hidden pass", send(end), http.StatusOK)
	closeCheckStatus(t, rig.database, owner, "done", true)
}

func TestAHiddenFailDuringACloseHoldsIt(t *testing.T) {
	t.Parallel()
	rig := newCheckStateRig(t)
	closes := checkStateCloses(rig)
	owners, recorders, heads := make([]string, len(closes)), make([]string, len(closes)), make([]string, len(closes))
	for index, route := range closes {
		owners[index], recorders[index] = rig.verified(t, "Raced by a hidden fail through "+route.name, ciCheckBlock("k1", ciCheckOrdinary))
		heads[index] = rig.merged(t, owners[index], 20+index)
		rig.record(t, owners[index], owners[index], "k1", "implementer", "pass", heads[index])
	}
	rig.makePrivate(t)
	documents := rig.served.deps.Docs
	for index, route := range closes {
		t.Run(route.name, func(t *testing.T) {
			fail := ""
			rig.served.deps.Docs = &afterCloseSettlementDocs{API: documents, after: func() {
				fail = rig.record(t, owners[index], recorders[index], "k1", "", "fail", heads[index])
			}}
			defer func() { rig.served.deps.Docs = documents }()
			answer := route.send(t, rig, owners[index], checkStateOutsider, false)
			if fail == "" {
				t.Fatal("the close did not settle its document before its write")
			}
			code, words := closeCheckNotPassing, "k1 (unknown, pass_and_fail)"
			if route.marked {
				code, words = "ISSUE_CHANGED", "the issue changed since the sequence you read"
			}
			closeCheckRefusal(t, answer, http.StatusConflict, code, words)
			requireNoHiddenResult(t, "the refusal", answer.Body.String(), recorders[index], []string{fail})
			closeCheckStatus(t, rig.database, owners[index], "triage", false)
		})
	}
}
