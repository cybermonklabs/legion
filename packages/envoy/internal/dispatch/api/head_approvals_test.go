package api

// A session's approval of a pull request's head (POST and GET /api/v2/head-approvals, and their
// /api/v1 paths): who may record one, which heads and authors it refuses, the evaluator it wakes,
// and the GitHub approvals the read answers beside it.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The heads of acme/widgets#7 the tests below approve: B is its current head, A the one before.
const (
	approvedHeadA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	approvedHeadB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	// approvalAuthorSession is the session that wrote #7's commits, which is not the caller's.
	approvalAuthorSession = "ses_author0000001"
)

// headPull is one pull request of acme/widgets as the fake GitHub answers its REST read and its
// commit list: its head, body and state, its commits' messages in commit order, how many commits
// the REST read says it holds (len(messages) where commits is 0), and the SHA of the last commit it
// lists (head where lastCommit is "", as a list read with the pull request agrees with its head).
type headPull struct {
	head, body, state string
	messages          []string
	commits           int
	lastCommit        string
}

// tokenTableReads counts the statements a server's pool sends: every one (all), and those that
// name a personal token's tables (agent_tokens, agent_read_tokens), a token's lookup and the write
// of its use.
type tokenTableReads struct {
	mu     sync.Mutex
	n, all int
}

func (r *tokenTableReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all++
	if strings.Contains(data.SQL, "agent_tokens") || strings.Contains(data.SQL, "agent_read_tokens") {
		r.n++
	}
	return ctx
}

func (r *tokenTableReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// count is how many statements named a personal token's tables.
func (r *tokenTableReads) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}

// statements is how many statements the pool has sent.
func (r *tokenTableReads) statements() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.all
}

// headApprovalGitHub is the fake GitHub of a head approval rig: the App's installation and token,
// each pull request's REST read and commit list, and the window reconcile's direct read, which
// answers direct[number] as the pull request's GraphQL selection.
type headApprovalGitHub struct {
	mu        sync.Mutex
	pulls     map[int]headPull
	direct    map[int]map[string]any
	pullReads int
}

// headApprovalRig is a Dispatch whose broker the rig's stub answers, whose GitHub is the fake, and
// which verifies service-account tokens of issuer; tokens counts its pool's statements on the
// personal token tables.
type headApprovalRig struct {
	*brokerTokenRig
	github *headApprovalGitHub
	issuer *serviceTokenIssuer
	tokens *tokenTableReads
}

func newHeadApprovalRig(t *testing.T) *headApprovalRig {
	t.Helper()
	github := &headApprovalGitHub{pulls: map[int]headPull{}, direct: map[int]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		github.mu.Lock()
		github.pullReads++
		pull, held := github.pulls[number]
		github.mu.Unlock()
		if !held {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		writeTestJSON(t, w, map[string]any{
			"number": number, "state": pull.state, "body": pull.body, "title": "Change the widgets",
			"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"user":     map[string]any{"login": "octocat", "type": "User"}, "commits": max(pull.commits, len(pull.messages)),
			"head": map[string]any{"sha": pull.head, "ref": "change", "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/widgets"}},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		github.mu.Lock()
		pull := github.pulls[number]
		github.mu.Unlock()
		commits := make([]any, len(pull.messages))
		for i, message := range pull.messages {
			sha := fmt.Sprintf("%040d", i+1)
			if i == len(pull.messages)-1 {
				sha = cmp.Or(pull.lastCommit, pull.head)
			}
			commits[i] = map[string]any{"sha": sha, "commit": map[string]any{"message": message}}
		}
		writeTestJSON(t, w, commits)
	})
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		github.mu.Lock()
		defer github.mu.Unlock()
		repository := map[string]any{"nameWithOwner": "acme/widgets"}
		for i := 0; ; i++ {
			number, asked := body.Variables["n"+strconv.Itoa(i)].(float64)
			if !asked {
				break
			}
			repository["p"+strconv.Itoa(i)] = github.direct[int(number)]
		}
		writeTestJSON(t, w, map[string]any{"data": map[string]any{"repository": repository, "rateLimit": map[string]any{"cost": 1, "remaining": 4999}}})
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	issuer := newServiceTokenIssuer(t)
	tokens := &tokenTableReads{}
	rig := newBrokerTokenRigOn(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: upstream,
		oidc:          issuer.verifier(t),
		tracer:        tokens,
	})
	return &headApprovalRig{brokerTokenRig: rig, github: github, issuer: issuer, tokens: tokens}
}

// writeTestJSON writes value as a fake's JSON answer.
func writeTestJSON(t *testing.T, w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}

// setPull makes pull the fake's acme/widgets#number.
func (r *headApprovalRig) setPull(number int, pull headPull) {
	r.github.mu.Lock()
	defer r.github.mu.Unlock()
	r.github.pulls[number] = pull
}

// reads is how many REST reads of a pull request the fake has answered.
func (r *headApprovalRig) reads() int {
	r.github.mu.Lock()
	defer r.github.mu.Unlock()
	return r.github.pullReads
}

// asSession serves one request as the broker caller whose token names brokerTestSession: a role
// pod's token, the named shape an operator's account entry gives a pod for its person and project.
func (r *headApprovalRig) asSession(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.asBrokerCaller(t, liveNamedToken, method, target, body)
}

// asBrokerCaller serves one request as a broker caller the broker answers answer of its key for.
func (r *headApprovalRig) asBrokerCaller(t *testing.T, answer func(jkt string) ciphertoken.Introspection, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	caller := newBrokerCaller(t)
	token := fmt.Sprintf("a-session-token-%d", time.Now().UnixNano())
	r.broker.Says(token, answer(caller.jkt))
	return r.serve(caller.presenting(t, method, target, token, body))
}

// approve is the caller session's POST of an approval of acme/widgets#7 at head.
func (r *headApprovalRig) approve(t *testing.T, head string) *httptest.ResponseRecorder {
	t.Helper()
	return r.asSession(t, http.MethodPost, "/api/v2/head-approvals", map[string]any{"repo": "acme/widgets", "number": 7, "head_sha": head})
}

// jobOf is a job's broker answer, scope its project scope, whose service is the identity its job
// entry lists.
func jobOf(service, scope string) func(jkt string) ciphertoken.Introspection {
	return func(jkt string) ciphertoken.Introspection {
		answer := liveJobNamedToken(jkt)
		answer.Service, answer.ProjectScope = service, scope
		if scope == ciphertoken.ProjectScopePublic {
			answer.Projects = nil
		}
		return answer
	}
}

// Only a session a person or a role pod started approves a head. A job's token is no such session,
// whatever its identity: a workflow's, public as a deploy workflow's on main is or named, a pod
// account's (a probe's or a monitor's job entry), public or named with its one project, and a
// Google account's. Nor is a Legion daemon's own token, which names a person and a project as a
// role pod's does and holds legion-status. Each is 403 HEAD_APPROVAL_SESSION_ORIGIN before GitHub
// is read, and no head approval is stored; a machine nobody signed in on is refused earlier still,
// 403 SIGN_IN_REQUIRED, as every write it sends is. Negative control: a role pod's session, a
// person's own session and the session of an account entry naming no person and no project (named,
// no project, a Kubernetes account) each record.
func TestAHeadApprovalFromAWorkflowSessionIsRefused(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.",
		messages: []string{"widgets: change\n\nOmp-Session: " + approvalAuthorSession}})
	body := map[string]any{"repo": "acme/widgets", "number": 7, "head_sha": approvedHeadB}
	const workflow = "acme/widgets/.github/workflows/deploy.yaml@refs/heads/main"
	const jobPod = "system:serviceaccount:acme:worker"
	for _, row := range []struct {
		name   string
		answer func(jkt string) ciphertoken.Introspection
		code   string
	}{
		{"a deploy workflow's public job token", jobOf(workflow, ciphertoken.ProjectScopePublic), "HEAD_APPROVAL_SESSION_ORIGIN"},
		{"a workflow's named job token", jobOf(workflow, ciphertoken.ProjectScopeNamed), "HEAD_APPROVAL_SESSION_ORIGIN"},
		{"a job pod's public token", jobOf(jobPod, ciphertoken.ProjectScopePublic), "HEAD_APPROVAL_SESSION_ORIGIN"},
		{"a job pod's named single-project token", jobOf(jobPod, ciphertoken.ProjectScopeNamed), "HEAD_APPROVAL_SESSION_ORIGIN"},
		{"a Google account's job token", jobOf("deployer@acme-project.iam.gserviceaccount.com", ciphertoken.ProjectScopeNamed), "HEAD_APPROVAL_SESSION_ORIGIN"},
		{"a Legion daemon's own token", liveDaemonToken, "HEAD_APPROVAL_SESSION_ORIGIN"},
		{"a machine nobody signed in on", serviceOnlyToken, "SIGN_IN_REQUIRED"},
	} {
		response := rig.asBrokerCaller(t, row.answer, http.MethodPost, "/api/v2/head-approvals", body)
		if code, text := refusalOf(t, response); response.Code != http.StatusForbidden || code != row.code {
			t.Fatalf("%s answered %d %s %s, want 403 %s", row.name, response.Code, code, text, row.code)
		}
	}
	if reads := rig.reads(); reads != 0 {
		t.Fatalf("the refused approvals read the pull request from GitHub %d times, want none", reads)
	}
	if stored := headApprovalRows(t, rig); len(stored) != 0 {
		t.Fatalf("head approvals after the refused approvals = %q, want none", stored)
	}
	if response := rig.approve(t, approvedHeadB); response.Code != http.StatusCreated {
		t.Fatalf("a role pod's session answered %d %s, want 201", response.Code, response.Body.String())
	}
	for _, row := range []struct {
		name   string
		answer func(jkt string) ciphertoken.Introspection
	}{
		{"a person's own session", personScopedTokenAnswer},
		{"an account entry's session that names no person and no project", personlessAccountToken},
	} {
		if response := rig.asBrokerCaller(t, row.answer, http.MethodPost, "/api/v2/head-approvals", body); response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s, want 200: its session's approval of that head stands", row.name, response.Code, response.Body.String())
		}
	}
}

// headApprovalRows is every stored head approval as "<repo>#<number> <head> <session>", in order.
func headApprovalRows(t *testing.T, r *headApprovalRig) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `select repo || '#' || number || ' ' || head_sha || ' ' || session from head_approvals order by created_at, id`)
	if err != nil {
		t.Fatalf("read the head approvals: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the head approvals: %v", err)
	}
	return stored
}

// headApprovalAnswer is one head approval as the routes answer it.
type headApprovalAnswer struct {
	ID        string          `json:"id"`
	Repo      string          `json:"repo"`
	Number    int             `json:"number"`
	HeadSHA   string          `json:"head_sha"`
	Session   string          `json:"session"`
	Actor     json.RawMessage `json:"actor"`
	CreatedAt time.Time       `json:"created_at"`
}

// reviewApprovalAnswer is one GitHub review as GET /api/v2/head-approvals answers it.
type reviewApprovalAnswer struct {
	ReviewID      int64  `json:"review_id"`
	Reviewer      string `json:"reviewer"`
	ReviewerType  string `json:"reviewer_type"`
	State         string `json:"state"`
	CommitSHA     string `json:"commit_sha"`
	HeadFromEvent bool   `json:"head_from_event"`
	WriteAccess   bool   `json:"write_access"`
}

// headApprovalsAnswer is GET /api/v2/head-approvals's answer.
type headApprovalsAnswer struct {
	Repo          string                 `json:"repo"`
	Number        int                    `json:"number"`
	HeadApprovals []headApprovalAnswer   `json:"head_approvals"`
	Reviews       []reviewApprovalAnswer `json:"reviews"`
}

// readApprovals is the read of acme/widgets#7's approvals at prefix (/api/v2 or /api/v1).
func (r *headApprovalRig) readApprovals(t *testing.T, prefix string) headApprovalsAnswer {
	t.Helper()
	response := r.asSession(t, http.MethodGet, prefix+"/head-approvals?repo=acme/widgets&number=7", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s/head-approvals answered %d %s, want 200", prefix, response.Code, response.Body.String())
	}
	return decodeBody[headApprovalsAnswer](t, response)
}

// recordReviewEvent records a review event of acme/widgets#7 through the merge window's intake.
func (r *headApprovalRig) recordReviewEvent(t *testing.T, author, authorType string, id int, commit string) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","head_sha":%q,"author":%q,"author_type":%q,"review_id":"%d","state":"approved","commit_id":%q,"submitted_at":"2026-12-01T10:00:00Z"}`,
		commit, author, authorType, id, commit)
	if _, err := delivery.RecordWindowEnvelope(t.Context(), r.database.Pool, []string{"acme/widgets"}, payload); err != nil {
		t.Fatalf("record %s's review event: %v", author, err)
	}
}

// A session that wrote none of #7 records its approval of #7's current head: 201 with the row,
// whose session is the one its broker-issued token proves, and both reads answer it beside the
// GitHub approvals the window holds. Negative control: nothing is stored before the POST.
func TestAHeadApprovalFromAnotherSessionIsRecorded(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.",
		messages: []string{"widgets: change them\n\nOmp-Session: " + approvalAuthorSession}})
	rig.recordReviewEvent(t, "carol", "User", 501, approvedHeadA)
	if stored := headApprovalRows(t, rig); len(stored) != 0 {
		t.Fatalf("head approvals before the POST = %q, want none", stored)
	}

	response := rig.approve(t, approvedHeadB)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /api/v2/head-approvals answered %d %s, want 201", response.Code, response.Body.String())
	}
	created := decodeBody[headApprovalAnswer](t, response)
	if created.Session != brokerTestSession || created.HeadSHA != approvedHeadB || created.Repo != "acme/widgets" || created.Number != 7 || created.ID == "" {
		t.Fatalf("the created approval = %+v, want acme/widgets#7 at %s by %s", created, approvedHeadB, brokerTestSession)
	}
	if got, want := headApprovalRows(t, rig), []string{"acme/widgets#7 " + approvedHeadB + " " + brokerTestSession}; !slices.Equal(got, want) {
		t.Fatalf("head approvals = %q, want %q", got, want)
	}
	for _, prefix := range []string{"/api/v2", "/api/v1"} {
		read := rig.readApprovals(t, prefix)
		if len(read.HeadApprovals) != 1 || read.HeadApprovals[0].ID != created.ID || read.HeadApprovals[0].Session != brokerTestSession {
			t.Fatalf("%s read's head approvals = %+v, want the one created (%s)", prefix, read.HeadApprovals, created.ID)
		}
		want := []reviewApprovalAnswer{{ReviewID: 501, Reviewer: "carol", ReviewerType: "User", State: "APPROVED", CommitSHA: approvedHeadA, HeadFromEvent: true}}
		if !slices.Equal(read.Reviews, want) {
			t.Fatalf("%s read's reviews = %+v, want %+v", prefix, read.Reviews, want)
		}
	}
	repeat := rig.approve(t, approvedHeadB)
	if repeat.Code != http.StatusOK || decodeBody[headApprovalAnswer](t, repeat).ID != created.ID {
		t.Fatalf("the same approval again answered %d %s, want 200 and the stored row", repeat.Code, repeat.Body.String())
	}
}

// A session that an Omp-Session trailer of an earlier commit of #7 names is one of its authors, and
// so is one that the pull request's body or its Legion footer names: each one's approval is 403
// HEAD_APPROVAL_BY_AUTHOR, and nothing is stored. Negative control: the same pull request with no
// line naming the caller takes the caller's approval.
func TestAHeadApprovalFromAnAuthorSessionIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pull headPull
	}{
		{"a trailer of an earlier commit", headPull{head: approvedHeadB, state: "open", body: "Change the widgets.", messages: []string{
			"widgets: first\n\nOmp-Session: " + brokerTestSession,
			"widgets: second\n\nOmp-Session: " + approvalAuthorSession,
		}}},
		{"the pull request's body", headPull{head: approvedHeadB, state: "open",
			body:     "Change the widgets.\n\nOmp-Session: " + brokerTestSession,
			messages: []string{"widgets: change\n\nOmp-Session: " + approvalAuthorSession}}},
		{"its Legion footer", headPull{head: approvedHeadB, state: "open",
			body:     `Change the widgets.` + "\n\n" + `<!-- legion: {"session":"` + brokerTestSession + `","phase":"implement"} -->`,
			messages: []string{"widgets: change\n\nOmp-Session: " + approvalAuthorSession}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newHeadApprovalRig(t)
			rig.setPull(7, row.pull)
			response := rig.approve(t, approvedHeadB)
			if code, text := refusalOf(t, response); response.Code != http.StatusForbidden || code != "HEAD_APPROVAL_BY_AUTHOR" {
				t.Fatalf("an author's approval answered %d %s %s, want 403 HEAD_APPROVAL_BY_AUTHOR", response.Code, code, text)
			}
			if stored := headApprovalRows(t, rig); len(stored) != 0 {
				t.Fatalf("head approvals after an author's refused approval = %q, want none", stored)
			}
		})
	}
	t.Run("negative control: no line names the caller", func(t *testing.T) {
		t.Parallel()
		rig := newHeadApprovalRig(t)
		rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.",
			messages: []string{"widgets: change\n\nOmp-Session: " + approvalAuthorSession}})
		if response := rig.approve(t, approvedHeadB); response.Code != http.StatusCreated {
			t.Fatalf("a non-author's approval answered %d %s, want 201", response.Code, response.Body.String())
		}
	})
}

// The shared agent token names no session, and so do a personal token, a service-account token and
// a person's sign-in: each is 403 HEAD_APPROVAL_SESSION_REQUIRED, and nothing is stored. The first
// three are refused before Dispatch asks GitHub or its store anything: each carries an
// Idempotency-Key, whose keyed layer would read and write request_keys, and the pool sends no
// statement while the server serves it. A sign-in is refused once it resolves. Negative control: a
// broker-issued token of a session is taken.
func TestAHeadApprovalUnderTheSharedAgentTokenIsRefused(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.",
		messages: []string{"widgets: change\n\nOmp-Session: " + approvalAuthorSession}})
	body := map[string]any{"repo": "acme/widgets", "number": 7, "head_sha": approvedHeadB}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	const target = "/api/v2/head-approvals"
	keyed := func(token, key string) *http.Request {
		request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(data))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Idempotency-Key", key)
		return request
	}
	personal := personalTokenHolding(t, rig.database, model.ScopePerson)
	service := rig.issuer.mint(t, serviceTokenAudience)
	for _, row := range []struct {
		name    string
		request *http.Request
		noStore bool
	}{
		{"the deployment's shared agent token", keyed("agent-token", "a-shared-token-approval"), true},
		{"a personal token", keyed(personal, "a-personal-token-approval"), true},
		{"a service-account token", keyed(service, "a-service-token-approval"), true},
		{"a person signed in at a browser", newDispatchRequest(t, http.MethodPost, target, body, "alice"), false},
	} {
		before := rig.tokens.statements()
		response := rig.serve(row.request)
		sent := rig.tokens.statements() - before
		if code, text := refusalOf(t, response); response.Code != http.StatusForbidden || code != "HEAD_APPROVAL_SESSION_REQUIRED" {
			t.Fatalf("%s answered %d %s %s, want 403 HEAD_APPROVAL_SESSION_REQUIRED", row.name, response.Code, code, text)
		}
		if row.noStore && sent != 0 {
			t.Fatalf("%s sent %d statements to the store before its refusal, want none", row.name, sent)
		}
	}
	if reads := rig.reads(); reads != 0 {
		t.Fatalf("the refused approvals read the pull request from GitHub %d times, want none", reads)
	}
	if stored := headApprovalRows(t, rig); len(stored) != 0 {
		t.Fatalf("head approvals after the refused approvals = %q, want none", stored)
	}
	if response := rig.approve(t, approvedHeadB); response.Code != http.StatusCreated {
		t.Fatalf("a session's broker-issued token answered %d %s, want 201", response.Code, response.Body.String())
	}
}

// An approval of A, a head #7 had before it moved to B, is 409 HEAD_NOT_CURRENT naming the current
// head, and nothing is stored: an approval of an earlier head does not carry. Negative control: the
// approval of B is taken.
func TestAHeadApprovalOfAnOlderHeadIsRefused(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.",
		messages: []string{"widgets: first\n\nOmp-Session: " + approvalAuthorSession, "widgets: second\n\nOmp-Session: " + approvalAuthorSession}})
	response := rig.approve(t, approvedHeadA)
	code, text := refusalOf(t, response)
	if response.Code != http.StatusConflict || code != "HEAD_NOT_CURRENT" || !strings.Contains(text, approvedHeadB) {
		t.Fatalf("an approval of the older head answered %d %s %s, want 409 HEAD_NOT_CURRENT naming %s", response.Code, code, text, approvedHeadB)
	}
	if stored := headApprovalRows(t, rig); len(stored) != 0 {
		t.Fatalf("head approvals after the refused approval = %q, want none", stored)
	}
	if response := rig.approve(t, approvedHeadB); response.Code != http.StatusCreated {
		t.Fatalf("an approval of the current head answered %d %s, want 201", response.Code, response.Body.String())
	}
}

// A pull request whose commits carry no Omp-Session trailer, and whose body and Legion footer name
// no session, has no author Dispatch knows: a session's approval of it is 409 HEAD_AUTHOR_UNKNOWN,
// so only a GitHub approval can pass that head, and nothing is stored. Negative control: once a
// commit names its author, the caller's approval is taken.
func TestAHeadApprovalWithNoKnownAuthorIsRefused(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.", messages: []string{"widgets: change them"}})
	response := rig.approve(t, approvedHeadB)
	if code, text := refusalOf(t, response); response.Code != http.StatusConflict || code != "HEAD_AUTHOR_UNKNOWN" {
		t.Fatalf("an approval of a head with no known author answered %d %s %s, want 409 HEAD_AUTHOR_UNKNOWN", response.Code, code, text)
	}
	if stored := headApprovalRows(t, rig); len(stored) != 0 {
		t.Fatalf("head approvals after the refused approval = %q, want none", stored)
	}
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.",
		messages: []string{"widgets: change them\n\nOmp-Session: " + approvalAuthorSession}})
	if response := rig.approve(t, approvedHeadB); response.Code != http.StatusCreated {
		t.Fatalf("an approval once a commit names its author answered %d %s, want 201", response.Code, response.Body.String())
	}
}

// GitHub lists at most 250 commits of a pull request. Where it says #7 holds 251 and lists 250, a
// trailer of the commit it left out may name the caller, so Dispatch cannot know every author:
// the caller's approval is 409 HEAD_AUTHOR_UNKNOWN, though the listed commits name another
// author, and nothing is stored. Negative control: the same commits with the count GitHub lists
// take the approval.
func TestAHeadApprovalOfAPullRequestGitHubListsInPartIsRefused(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	messages := make([]string, 250)
	for i := range messages {
		messages[i] = fmt.Sprintf("widgets: step %d\n\nOmp-Session: %s", i+1, approvalAuthorSession)
	}
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.", messages: messages, commits: 251})
	response := rig.approve(t, approvedHeadB)
	if code, text := refusalOf(t, response); response.Code != http.StatusConflict || code != "HEAD_AUTHOR_UNKNOWN" || !strings.Contains(text, "250 of the 251") {
		t.Fatalf("an approval of a pull request GitHub listed in part answered %d %s %s, want 409 HEAD_AUTHOR_UNKNOWN naming 250 of the 251 commits",
			response.Code, code, text)
	}
	if stored := headApprovalRows(t, rig); len(stored) != 0 {
		t.Fatalf("head approvals after the refused approval = %q, want none", stored)
	}
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.", messages: messages})
	if response := rig.approve(t, approvedHeadB); response.Code != http.StatusCreated {
		t.Fatalf("an approval of a pull request GitHub listed whole answered %d %s, want 201", response.Code, response.Body.String())
	}
}

// Dispatch reads #7's head and its commits in two requests. Where the commit list GitHub answers
// ends at another commit than the head it answered (a force-push between the two reads), the
// trailers read are of another head than the one approved, so Dispatch cannot know that head's
// authors: the approval is 409 HEAD_AUTHOR_UNKNOWN, though the listed commits name another author,
// and nothing is stored. Negative control: the same pull request whose list ends at its head takes
// the approval.
func TestAHeadApprovalWhoseCommitsEndAtAnotherHeadIsRefused(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	pull := headPull{head: approvedHeadB, state: "open", body: "Change the widgets.", lastCommit: approvedHeadA,
		messages: []string{"widgets: change them\n\nOmp-Session: " + approvalAuthorSession}}
	rig.setPull(7, pull)
	response := rig.approve(t, approvedHeadB)
	if code, text := refusalOf(t, response); response.Code != http.StatusConflict || code != "HEAD_AUTHOR_UNKNOWN" || !strings.Contains(text, approvedHeadA) {
		t.Fatalf("an approval whose commit list ends at another head answered %d %s %s, want 409 HEAD_AUTHOR_UNKNOWN naming %s",
			response.Code, code, text, approvedHeadA)
	}
	if stored := headApprovalRows(t, rig); len(stored) != 0 {
		t.Fatalf("head approvals after the refused approval = %q, want none", stored)
	}
	pull.lastCommit = ""
	rig.setPull(7, pull)
	if response := rig.approve(t, approvedHeadB); response.Code != http.StatusCreated {
		t.Fatalf("an approval whose commit list ends at its head answered %d %s, want 201", response.Code, response.Body.String())
	}
}

// A personal token on POST /api/v2/head-approvals is refused 403 HEAD_APPROVAL_SESSION_REQUIRED
// from the request alone: the server sends no statement to the personal token tables, neither the
// token's lookup nor the write of its use. Negative control: the same token on GET
// /api/v2/head-approvals, a route that resolves it as every route does, is looked up.
func TestAHeadApprovalUnderAPersonalTokenReadsNoTokenTable(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.",
		messages: []string{"widgets: change\n\nOmp-Session: " + approvalAuthorSession}})
	token := personalTokenHolding(t, rig.database, model.ScopePerson)
	before := rig.tokens.count()
	response := agentRequest(t, rig.handler, http.MethodPost, "/api/v2/head-approvals",
		map[string]any{"repo": "acme/widgets", "number": 7, "head_sha": approvedHeadB}, token)
	if code, text := refusalOf(t, response); response.Code != http.StatusForbidden || code != "HEAD_APPROVAL_SESSION_REQUIRED" {
		t.Fatalf("a personal token answered %d %s %s, want 403 HEAD_APPROVAL_SESSION_REQUIRED", response.Code, code, text)
	}
	if sent := rig.tokens.count() - before; sent != 0 {
		t.Fatalf("the refused approval sent %d statements to the personal token tables, want none", sent)
	}
	read := agentRequest(t, rig.handler, http.MethodGet, "/api/v2/head-approvals?repo=acme/widgets&number=7", nil, token)
	if read.Code != http.StatusOK {
		t.Fatalf("the read under the personal token answered %d %s, want 200", read.Code, read.Body.String())
	}
	if sent := rig.tokens.count() - before; sent == 0 {
		t.Fatalf("the read under the personal token sent no statement to the personal token tables, want its lookup")
	}
}

// A new head approval notifies the merge window's channel at its commit, which wakes the window's
// evaluator, as a new review does. Negative control: the same approval again stores nothing and
// sends nothing, so the next notification on the channel is the marker sent after it.
func TestAHeadApprovalWakesTheEvaluator(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	rig.setPull(7, headPull{head: approvedHeadB, state: "open", body: "Change the widgets.",
		messages: []string{"widgets: change them\n\nOmp-Session: " + approvalAuthorSession}})
	conn, err := pgx.ConnectConfig(t.Context(), rig.database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "listen "+mergewindow.MergeWindowChannel); err != nil {
		t.Fatalf("listen on %s: %v", mergewindow.MergeWindowChannel, err)
	}
	next := func(what string) string {
		t.Helper()
		got := make(chan string, 1)
		go func() {
			notification, err := conn.WaitForNotification(t.Context())
			if err != nil {
				got <- "error: " + err.Error()
				return
			}
			got <- "payload=" + notification.Payload
		}()
		return testwait.Receive(t, what, got)
	}

	if response := rig.approve(t, approvedHeadB); response.Code != http.StatusCreated {
		t.Fatalf("the approval answered %d %s, want 201", response.Code, response.Body.String())
	}
	if got := next("the notification of the new approval"); got != "payload=" {
		t.Fatalf("the notification after the approval = %q, want the window's empty payload", got)
	}
	if response := rig.approve(t, approvedHeadB); response.Code != http.StatusOK {
		t.Fatalf("the same approval again answered %d %s, want 200", response.Code, response.Body.String())
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `select pg_notify($1, 'after the repeat')`, mergewindow.MergeWindowChannel); err != nil {
		t.Fatalf("send the marker: %v", err)
	}
	if got := next("the marker after the repeat"); got != "payload=after the repeat" {
		t.Fatalf("the next notification after the repeated approval = %q, want the marker: the repeat stored nothing", got)
	}
}

// Carol approves head A of #7 and the review event carries A; #7 then merges, and the window
// reconcile's read of it, which GitHub answers merged with the review listed at another commit,
// keeps the row at A with the event's provenance. The read route answers it. Negative control: the
// event row before the read holds A too, so the read changed nothing of it.
func TestAMergedPullRequestKeepsItsEventApprovalThroughAClosedReconcile(t *testing.T) {
	t.Parallel()
	rig := newHeadApprovalRig(t)
	rig.recordReviewEvent(t, "carol", "User", 502, approvedHeadA)
	rig.github.mu.Lock()
	rig.github.direct[7] = map[string]any{"number": 7, "state": "MERGED", "headRefOid": approvedHeadA, "headRefName": "change", "baseRefName": "main",
		"isDraft": false, "stack": nil, "latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"databaseId": 502, "state": "APPROVED", "submittedAt": "2026-12-01T10:00:00Z",
				"author": map[string]any{"login": "carol", "__typename": "User"}, "commit": map[string]any{"oid": approvedHeadB}},
		}}}
	rig.github.mu.Unlock()
	before := rig.readApprovals(t, "/api/v2")
	if len(before.Reviews) != 1 || before.Reviews[0].CommitSHA != approvedHeadA {
		t.Fatalf("carol's review before the reconcile = %+v, want it at %s", before.Reviews, approvedHeadA)
	}

	reconcile := delivery.NewWindowReconcile(rig.database.Pool, rig.deps.GitHub, nil, []string{"acme/widgets"}, nil)
	if err := reconcile.Refresh(t.Context()); err != nil {
		t.Fatalf("the window reconcile's read of the merged pull request: %v", err)
	}
	var fromEvent bool
	var commit string
	if err := rig.database.Pool.QueryRow(t.Context(), `select commit_sha, head_from_event from pull_request_reviews where repo = 'acme/widgets' and number = 7 and reviewer = 'carol'`).Scan(&commit, &fromEvent); err != nil {
		t.Fatalf("carol's review after the closed reconcile: %v", err)
	}
	if commit != approvedHeadA || !fromEvent {
		t.Fatalf("carol's review after the closed reconcile holds %s from_event=%t, want %s from_event=true", commit, fromEvent, approvedHeadA)
	}
	read := rig.readApprovals(t, "/api/v2")
	want := []reviewApprovalAnswer{{ReviewID: 502, Reviewer: "carol", ReviewerType: "User", State: "APPROVED", CommitSHA: approvedHeadA, HeadFromEvent: true, WriteAccess: true}}
	if !slices.Equal(read.Reviews, want) {
		t.Fatalf("the read route's reviews after the closed reconcile = %+v, want %+v", read.Reviews, want)
	}
}
