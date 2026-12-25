// Every reader of a parent's pull request answers one check alike at its head: the results route,
// the check states settler and the merge gate (planB.md, "Test matrix (readers)").
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const (
	matrixFork   = "acme/widgets"
	matrixParent = "acme-upstream/widgets"
	matrixThird  = "acme/third"
)

// parentMatrixRig is newCheckStatesRig with the results route's server (newRouteServerServed) and a
// GateReader over that same server: an issue of the ACME project whose repository the case names,
// and the parent's pull request #70 at H1 with head ref fix, under the parent.
type parentMatrixRig struct {
	*checkStatesRig
	route  http.Handler
	served *server
	gate   *GateReader
}

func newParentMatrixRig(t *testing.T, verification string) *parentMatrixRig {
	t.Helper()
	rig := newCheckStatesRig(t, verification)
	route, served := newRouteServerServed(t, rig)
	return &parentMatrixRig{checkStatesRig: rig, route: route, served: served, gate: NewGateReader(served.deps, nil)}
}

// matrixShape is how the parent's row is stored: installed (head_repo the fork), uninstalled
// (head_repo and read_via the fork) and uninstalled-legacy (read_via the fork alone: the release
// before's rows and the 16 production rows).
type matrixShape struct {
	name     string
	headRepo string
	readVia  string
}

var matrixShapes = []matrixShape{
	{"installed", matrixFork, ""},
	{"uninstalled", matrixFork, matrixFork},
	{"uninstalled-legacy", "", matrixFork},
}

func (s matrixShape) installed() bool { return s.readVia == "" }

// matrixHolder is the issue's hold of the head: by its credit or by a link, and the repository the
// issue resolves to.
type matrixHolder struct {
	name       string
	attributed bool
	issueRepo  string
}

var matrixHolders = []matrixHolder{
	{"attributed, issue in the fork", true, matrixFork},
	{"linked, issue in the fork", false, matrixFork},
	{"linked, issue in a third repository", false, matrixThird},
	{"issue in the parent, which links the pull request", false, matrixParent},
}

// matrixResult is the result a check is answered by.
type matrixResult struct {
	id, name   string
	commitRepo string
	ci         bool
}

var matrixResults = []matrixResult{
	{"rf", "pass with commit_repo the fork", matrixFork, false},
	{"rp", "pass with commit_repo the parent", matrixParent, false},
	{"rn", "pass with no commit_repo", "", false},
	{"rc", "a derived CI result", "", true},
}

// matrixScope is the check's ci_repo or branch rule (R2, Table B).
type matrixScope struct {
	id, name   string
	attributes string
	applies    bool // Table B's "X applies" at a fork head with in_repo false
	ciRepo     string
}

var matrixScopes = []matrixScope{
	{"sf", "ci_repo the fork", ` ci_repo="` + matrixFork + `"`, true, matrixFork},
	{"sp", "ci_repo the parent", ` ci_repo="` + matrixParent + `"`, true, matrixParent},
	{"sn", "no ci_repo", "", true, ""},
	{"bf", `branches="acme/widgets:fix"`, ` branches="` + matrixFork + `:fix"`, true, ""},             // B12
	{"bp", `branches="acme-upstream/widgets:fix"`, ` branches="` + matrixParent + `:fix"`, false, ""}, // B22
	{"bu", `branches="fix"`, ` branches="fix"`, false, ""},                                            // B2
}

func matrixCheckID(result matrixResult, scope matrixScope) string { return result.id + scope.id }

// matrixScopeGroups splits the scopes into the documents a rig holds: a check with branches whose
// entry counts as named at the head keeps every check with none off it (Table B: W applies exactly
// where "counts" is no), so the checks with no branches are read in a document of their own, where
// each case is its own.
var matrixScopeGroups = [][]matrixScope{matrixScopes[:3], matrixScopes[3:]}

// matrixVerification is one check for each result and each of scopes.
func matrixVerification(scopes []matrixScope) string {
	var blocks []string
	for _, result := range matrixResults {
		for _, scope := range scopes {
			attributes := ciCheckOrdinary + scope.attributes
			if result.ci {
				attributes += ` ci_check="` + checkStatesJob + `"`
			}
			blocks = append(blocks, checkStatesBlock(matrixCheckID(result, scope), attributes, fmt.Sprintf("The server answers %s under %s.", result.name, scope.name)))
		}
	}
	return strings.Join(blocks, "\n")
}

// matrixAnswers is what each reader answers of one check at the parent's pull request's head, each
// as one line, so the three compare with a case's want.
type matrixAnswers struct {
	route, settler, gate string
}

func routeLine(subject *eachHeadSubject, answer, reason string) string {
	if subject == nil {
		return "none " + answer + "/" + reason
	}
	got := stateAt{state: subject.Answer, reason: subject.Reason, roles: subject.Roles}
	if len(subject.CI) > 0 && string(subject.CI) != "null" {
		var ci struct {
			Case string `json:"case"`
		}
		_ = json.Unmarshal(subject.CI, &ci)
		got.ciCase = ci.Case
	}
	return "subject " + stateLine(got)
}

func stateLine(state stateAt) string {
	roles := slices.Sorted(slices.Values(state.roles))
	return fmt.Sprintf("%s/%s ci_case %q roles %v", state.state, state.reason, state.ciCase, roles)
}

// readAll reads every check of the issue at H1 from the three readers.
func (r *parentMatrixRig) readAll(t *testing.T) map[string]matrixAnswers {
	t.Helper()
	response := dispatchRequest(t, r.route, http.MethodGet, "/api/v1/issues/"+r.issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.issue, response.Code, response.Body.String())
	}
	var read eachHeadAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.issue, err)
	}
	gate, gateErr := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
	answers := map[string]matrixAnswers{}
	for _, check := range read.Checks {
		var at *eachHeadSubject
		for index := range check.PassStands.Subjects {
			subject := &check.PassStands.Subjects[index]
			if subject.Basis.Commit == eachHeadH1 && strings.EqualFold(subject.Basis.Repo, matrixParent) {
				at = subject
			}
		}
		var answer matrixAnswers
		answer.route = routeLine(at, check.PassStands.Answer, check.PassStands.Reason)
		answer.settler = "none"
		if row, held := publishedRow(t, r.database, r.issue, matrixParent, eachHeadH1, check.BlockID); held {
			answer.settler = "state " + stateLine(stateAt{row.state, row.reason, row.ciCase, row.roles})
		}
		switch {
		case gateErr != nil:
			answer.gate = "error"
		case slices.Contains(gate.Failing, check.BlockID):
			answer.gate = "failing"
		default:
			answer.gate = "not failing"
		}
		answers[check.BlockID] = answer
	}
	return answers
}

// matrixWant is a case's want, one function of the case (planB.md, "Test matrix").
func matrixWant(shape matrixShape, holder matrixHolder, result matrixResult, scope matrixScope) matrixAnswers {
	gateOf := func(state stateAt) string {
		if !scope.applies || state.state == "yes" {
			return "not failing"
		}
		return "failing"
	}
	if holder.issueRepo == matrixParent {
		// No reader holds a head of the issue: the parent's pull request is a link in the issue's own
		// repository, which counts for nothing (linkedPullRequestTerms). The results route names no
		// subject: a check with branches reads no for no_pull_request_on_branches, one without reads
		// no with no reason (passStandsOf, unchanged by PR B; planB.md's "no_pull_request" is no
		// reason the route gives). The settler publishes nothing. The gate is asked about #70 itself,
		// which merge_bot_claimed_heads (#11645) holds as the requested unattributed open row, so it
		// judges #70's head as a held head (where planB.md's want says it errors).
		route := "none no/"
		if strings.HasPrefix(scope.id, "b") {
			route += "no_pull_request_on_branches"
		}
		return matrixAnswers{route: route, settler: "none", gate: gateOf(matrixHeldState(shape, holder, result, scope))}
	}
	if !scope.applies {
		return matrixAnswers{route: "none no/no_pull_request_on_branches", settler: "none", gate: "not failing"}
	}
	state := matrixHeldState(shape, holder, result, scope)
	return matrixAnswers{route: "subject " + stateLine(state), settler: "state " + stateLine(state), gate: gateOf(state)}
}

// matrixHeldState is the state of a check at a held head of the parent's pull request. A CI check
// reads one record: the scope's own where ci_repo names one, else the parent's where it holds a
// fact, else the fork's. Uninstalled, the parent has no record: Dispatch does not know whether CI
// ran there, so a check scoped to the parent reads unknown for read_failed (as for any head with no
// CI record; planB.md's want says no for no_result). A recorded pass stands where its repository
// (commit_repo, else the issue's) is the fork or the parent.
func matrixHeldState(shape matrixShape, holder matrixHolder, result matrixResult, scope matrixScope) stateAt {
	if result.ci {
		switch {
		case shape.installed() && scope.ciRepo == matrixFork:
			return stateAt{state: "no", reason: "fail", ciCase: ciCaseFailure}
		case !shape.installed() && scope.ciRepo == matrixParent:
			return stateAt{state: "unknown", reason: "read_failed", ciCase: string(ciCaseReadFailed)}
		}
		return stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}
	}
	resultRepo := result.commitRepo
	if resultRepo == "" {
		resultRepo = holder.issueRepo
	}
	if resultRepo == matrixFork || resultRepo == matrixParent {
		return routeYes
	}
	return routeNoResult
}

// seedParentHead stores the parent's pull request #70 at H1, head ref fix, in shape, held by holder.
func (r *parentMatrixRig) seedParentHead(t *testing.T, shape matrixShape, holder matrixHolder) {
	t.Helper()
	setDefaultRepository(t, r.handler, ciJobProject, holder.issueRepo)
	issue := ""
	if holder.attributed {
		issue = r.issue
	} else {
		r.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			r.issue, "https://github.com/"+matrixParent+"/pull/70")
	}
	writeHead(t, r.database, matrixParent, 70, eachHeadH1, "open", issue)
	r.exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = nullif($1, ''), head_repo_id = case when $1 = '' then null else 4242 end,
		read_via = nullif($2, '') where repo = $3 and number = 70`, shape.headRepo, shape.readVia, matrixParent)
}

// seedCI seeds each repository's CI record at H1: installed, the parent's success and the fork's
// failure; not installed, the fork's success and no record of the parent.
func (r *parentMatrixRig) seedCI(shape matrixShape) {
	if shape.installed() {
		r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 902, "completed", "failure", ciRunCompletedAt)
		return
	}
	r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 902, "completed", "success", ciRunCompletedAt)
}

func (r *parentMatrixRig) seedResults(t *testing.T, scopes []matrixScope) {
	t.Helper()
	for _, result := range matrixResults {
		if result.ci {
			continue
		}
		for _, scope := range scopes {
			storedResult(t, r.checkStatesRig, matrixCheckID(result, scope), "tester", "pass", eachHeadH1, result.commitRepo)
		}
	}
}

func (r *parentMatrixRig) settle(t *testing.T) {
	t.Helper()
	r.owe(t, r.issue)
	settleOwed(t, r.checkStatesRig)
}

// TestEveryReaderAgreesAtAParentPullRequestsHead: 3 parents × 4 holders × 4 results × 6 scopes × 2
// in_repo shapes, 576 cases, each read from the results route, the settler and the gate, which must
// each answer the case's want (matrixWant). One rig holds the 12 checks of a parent, holder, in_repo
// shape and scope group (matrixScopeGroups). The two cases planB.md names as the controls that fail at the base are
// "installed/attributed, issue in the fork/rnsn/fork head, no claim" and
// "installed/linked, issue in a third repository/rfbf/fork head, no claim".
func TestEveryReaderAgreesAtAParentPullRequestsHead(t *testing.T) {
	t.Parallel()
	for group, scopes := range matrixScopeGroups {
		verification := matrixVerification(scopes)
		for _, shape := range matrixShapes {
			for _, holder := range matrixHolders {
				for _, claim := range []bool{false, true} {
					inRepo := "fork head, no claim"
					if claim {
						inRepo = "claim false"
					}
					t.Run(fmt.Sprintf("%s/%s/%s/scopes %d", shape.name, holder.name, inRepo, group), func(t *testing.T) {
						t.Parallel()
						rig := newParentMatrixRig(t, verification)
						rig.seedParentHead(t, shape, holder)
						if claim {
							rig.exec(t, `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
							values ($1, 70, $2, now(), '', false)`, matrixParent, eachHeadH1)
						}
						rig.seedCI(shape)
						rig.seedResults(t, scopes)
						rig.settle(t)
						answers := rig.readAll(t)
						for _, result := range matrixResults {
							for _, scope := range scopes {
								check := matrixCheckID(result, scope)
								want := matrixWant(shape, holder, result, scope)
								got, read := answers[check]
								if !read {
									t.Errorf("%s (%s, %s): the results route holds no check %s", check, result.name, scope.name, check)
									continue
								}
								for _, reader := range []struct{ name, got, want string }{
									{"the results route", got.route, want.route},
									{"the settler", got.settler, want.settler},
									{"the gate", got.gate, want.gate},
								} {
									if reader.got != reader.want {
										t.Errorf("%s (%s, %s): %s answers %q, want %q", check, result.name, scope.name, reader.name, reader.got, reader.want)
									}
								}
							}
						}
					})
				}
			}
		}
	}
}

// TestEveryReaderAgreesAtAParentPullRequestsHeadInItsOtherShapes: the matrix's other shapes, each a
// named case on the same rig and readers (planB.md, "Test matrix", its second table).
func TestEveryReaderAgreesAtAParentPullRequestsHeadInItsOtherShapes(t *testing.T) {
	t.Parallel()
	ciCheck := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	success := stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}
	failure := stateAt{state: "no", reason: "fail", ciCase: ciCaseFailure}
	seedTwo := func(t *testing.T, rig *parentMatrixRig, low int, lowRef, highRef string, lowProven bool) {
		t.Helper()
		setDefaultRepository(t, rig.handler, ciJobProject, matrixFork)
		writeHead(t, rig.database, matrixFork, low, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
		rig.exec(t, `update pull_request_heads set head_ref = $1 where repo = $2 and number = $3`, lowRef, matrixFork, low)
		rig.exec(t, `update pull_request_heads set head_ref = $1, head_repo = $2, head_repo_id = 4242 where repo = $3 and number = 70`, highRef, matrixFork, matrixParent)
		if !lowProven {
			rig.exec(t, `update pull_request_heads set attribution_whole_read_at = null, attribution_source = 'commit_message' where repo = $1 and number = $2`, matrixFork, low)
		}
		rig.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		rig.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 902, "completed", "failure", ciRunCompletedAt)
	}
	everyReader := func(t *testing.T, rig *parentMatrixRig, check string, want stateAt, keys ...string) {
		t.Helper()
		rig.settle(t)
		for _, key := range keys {
			row, held := publishedRow(t, rig.database, rig.issue, key, eachHeadH1, check)
			if !held || !(stateAt{row.state, row.reason, row.ciCase, row.roles}).same(want) {
				t.Errorf("the settler publishes %s at %s@%.7s %+v (held %v), want %s", check, key, eachHeadH1, row, held, want)
			}
			if row.state == "conflicted" {
				t.Errorf("the settler publishes %s conflicted at %s", check, key)
			}
		}
		subjects := routeSubjects(t, rig.route, rig.issue, check, matrixFork)
		for key, subject := range subjects {
			if strings.HasSuffix(key, "@"+eachHeadH1) && !subject.same(want) {
				t.Errorf("the results route answers %s at %s %s, want %s", check, key, subject, want)
			}
		}
		gate, err := rig.gate.ResultsAt(t.Context(), rig.issue, eachHeadH1, matrixParent, "main", 70)
		if err != nil {
			t.Fatalf("the gate's read at the parent's #70: %v", err)
		}
		if failing := slices.Contains(gate.Failing, check); failing != (want.state != "yes") {
			t.Errorf("the gate lists %s failing %v, want %v", check, failing, want.state != "yes")
		}
	}
	t.Run("two pull requests at one commit, opposite records", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, checkStatesBlock("k3", ciCheck, "CI builds the server."))
		seedTwo(t, rig, 5, "fix", "fix", true)
		everyReader(t, rig, "k3", failure, matrixFork, matrixParent)
	})
	t.Run("the same with #5 replaced by #90", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, checkStatesBlock("k3", ciCheck, "CI builds the server."))
		seedTwo(t, rig, 90, "fix", "fix", true)
		everyReader(t, rig, "k3", success, matrixFork, matrixParent)
	})
	t.Run("the check applies to the higher number only", func(t *testing.T) {
		t.Parallel()
		// Table B B12: the fork-qualified entry takes #70's head branch at its fork head; at #5, the
		// fork's own pull request on branch other, it matches nothing. (A parent-qualified entry
		// never takes a fork head's branch, B22.)
		rig := newParentMatrixRig(t, checkStatesBlock("k3", ciCheck+` branches="`+matrixFork+`:fix"`, "CI builds the server."))
		seedTwo(t, rig, 5, "other", "fix", true)
		everyReader(t, rig, "k3", success, matrixParent)
		if _, held := publishedRow(t, rig.database, rig.issue, matrixFork, eachHeadH1, "k3"); held {
			t.Errorf("the settler publishes k3 at the fork's key, a head it does not apply to")
		}
	})
	t.Run("a former head of the lower number", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, checkStatesBlock("k3", ciCheck, "CI builds the server."))
		seedTwo(t, rig, 5, "fix", "fix", true)
		writeHead(t, rig.database, matrixFork, 5, eachHeadH2, "open", rig.issue)
		rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 5, $2, now())`, matrixFork, eachHeadH1)
		everyReader(t, rig, "k3", success, matrixParent)
	})
	t.Run("an unproven lowest number", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, checkStatesBlock("k3", ciCheck, "CI builds the server."))
		seedTwo(t, rig, 5, "fix", "fix", false)
		everyReader(t, rig, "k3", success, matrixParent)
	})
	t.Run("two checks, Table B rows B6 and B20", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct{ name, attributes string }{
			{"B6", ` branches="fix" ci_repo="` + matrixFork + `"`},
			{"B20", ` branches="` + matrixFork + `:fix" ci_repo="` + matrixThird + `"`},
		} {
			rig := newParentMatrixRig(t, checkStatesBlock("p", ciCheckOrdinary+row.attributes, "The server answers.")+"\n"+
				checkStatesBlock("w", ciCheckOrdinary, "The server answers again."))
			setDefaultRepository(t, rig.handler, ciJobProject, matrixFork)
			writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
			rig.exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
			storedResult(t, rig.checkStatesRig, "p", "tester", "pass", eachHeadH1, matrixFork)
			storedResult(t, rig.checkStatesRig, "w", "tester", "pass", eachHeadH1, matrixFork)
			rig.settle(t)
			answers := rig.readAll(t)
			if got := answers["p"]; got.settler != "none" || got.gate != "not failing" || !strings.HasPrefix(got.route, "none ") {
				t.Errorf("%s: check p answers %+v, want it not applying in every reader", row.name, got)
			}
			if got := answers["w"]; got.settler != "state "+stateLine(routeYes) || got.gate != "not failing" || got.route != "subject "+stateLine(routeYes) {
				t.Errorf("%s: check w answers %+v, want its pass standing in every reader", row.name, got)
			}
		}
	})
	t.Run("a former head", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, checkStatesTwoChecks)
		setDefaultRepository(t, rig.handler, ciJobProject, matrixFork)
		writeHead(t, rig.database, matrixParent, 70, eachHeadH2, "open", rig.issue)
		rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
		rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`, matrixParent, eachHeadH1)
		storedResult(t, rig.checkStatesRig, "k1", "tester", "pass", eachHeadH1, matrixFork)
		rig.settle(t)
		if row, held := publishedRow(t, rig.database, rig.issue, matrixParent, eachHeadH1, "k1"); !held || row.state != "yes" {
			t.Errorf("the settler publishes k1 at the former head %+v (held %v), want yes", row, held)
		}
	})
	t.Run("a merged head", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, checkStatesTwoChecks)
		setDefaultRepository(t, rig.handler, ciJobProject, matrixFork)
		writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "merged", rig.issue)
		rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
		storedResult(t, rig.checkStatesRig, "k1", "tester", "pass", eachHeadH1, matrixFork)
		subjects := routeSubjects(t, rig.route, rig.issue, "k1", matrixFork)
		if subject, held := subjects[matrixParent+"@"+eachHeadH1]; !held || subject.state != "yes" {
			t.Errorf("the results route answers k1 at the merged head %s (held %v), want yes", subject, held)
		}
	})
	t.Run("an unproven parent head", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, checkStatesTwoChecks)
		setDefaultRepository(t, rig.handler, ciJobProject, matrixFork)
		writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
		rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242, attribution_whole_read_at = null,
			attribution_source = 'commit_message' where repo = $2 and number = 70`, matrixFork, matrixParent)
		storedResult(t, rig.checkStatesRig, "k1", "tester", "pass", eachHeadH1, matrixFork)
		subjects := routeSubjects(t, rig.route, rig.issue, "k1", matrixFork)
		if subject, held := subjects[matrixParent+"@"+eachHeadH1]; !held || subject.state != "unknown" || subject.reason != "read_failed" {
			t.Errorf("the results route answers k1 at an unproven parent head %s (held %v), want unknown for read_failed, found by the pull request's key", subject, held)
		}
	})
}
