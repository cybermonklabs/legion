//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type CommandWitness struct {
	Db          *store.Store
	Alice, Bob  http.Handler
	Handler     http.Handler
	AliceCookie *http.Cookie
	Person      func(login string) http.Handler
	Server      *api.ServerForTest
}

func NewCommandWitness(t *testing.T) CommandWitness {
	t.Helper()
	return newCommandWitnessOn(t, TestServerOptions{Store: storetest.Open(t)})
}

func NewCookieCommandWitness(t *testing.T, db *store.Store, testHooks bool) CommandWitness {
	t.Helper()
<<<<<<< your-branch-moved
	return newCommandWitnessOn(t, TestServerOptions{Store: db, TestHooks: testHooks})
}

func newCommandWitnessOn(t *testing.T, serving TestServerOptions) CommandWitness {
	t.Helper()
	db := serving.Store
||||||| 6f25d3605582cfccab602b80b4294306b7961f85
=======
	return newCookieCommandWitnessOn(t, TestServerOptions{Store: db, TestHooks: testHooks})
}

func newCookieCommandWitnessOn(t *testing.T, options TestServerOptions) CommandWitness {
	t.Helper()
	db := options.Store
>>>>>>> the-move
	people := peoplestore.NewPgPeopleStore(db.Pool, apitest.TestSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(db.Pool)
<<<<<<< your-branch-moved
	serving.Identity = identity.CookieIdentity{
		SigningKey: apitest.TestSigningKey, Sessions: sessions,
||||||| 6f25d3605582cfccab602b80b4294306b7961f85
	mux, _, _, served := NewRegisteredTestServer(t, TestServerOptions{Store: db, TestHooks: testHooks, Identity: identity.CookieIdentity{
		SigningKey: apitest.TestSigningKey, Sessions: sessions,
=======
	options.Identity = identity.CookieIdentity{
		SigningKey: apitest.TestSigningKey, Sessions: sessions, Principals: people,
>>>>>>> the-move
		Membership: &identity.Membership{People: people},
<<<<<<< your-branch-moved
	}
	mux, _, _, served := NewRegisteredTestServer(t, serving)
||||||| 6f25d3605582cfccab602b80b4294306b7961f85
	}})
=======
	}
	mux, _, _, served := NewRegisteredTestServer(t, options)
>>>>>>> the-move
	signIn := func(login string) (*http.Cookie, http.Handler) {
		t.Helper()
		run, err := people.SignInPrincipal(t.Context(), login, "fixture-refresh-token", login, auth.Principal{Issuer: "https://issuer.example", Subject: login})
		if err != nil {
			t.Fatal(err)
		}
		generation, err := sessions.EnsureSession(t.Context(), login)
		if err != nil {
			t.Fatal(err)
		}
		session, principal := auth.IssuePrincipalSession(login, generation, run, apitest.TestSigningKey, false)
		cookie, err := http.ParseSetCookie(session)
		if err != nil {
			t.Fatal(err)
		}
		binding, err := http.ParseSetCookie(principal)
		if err != nil {
			t.Fatal(err)
		}
		return cookie, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.AddCookie(cookie)
			r.AddCookie(binding)
			mux.ServeHTTP(w, r.WithContext(t.Context()))
		})
	}
	aliceCookie, alice := signIn(apitest.CommandWitnessAlice)
	_, bob := signIn(apitest.CommandWitnessBob)
	return CommandWitness{Db: db, Alice: alice, Bob: bob, Handler: mux, AliceCookie: aliceCookie, Server: served}
}

func NewHeaderCommandWitnessWithOptions(t *testing.T, options TestServerOptions) CommandWitness {
	t.Helper()
	mux, db, _, served := NewRegisteredTestServer(t, options)
	return HeaderCommandWitness(mux, db, served, t.Context())
}

func HeaderCommandWitness(mux http.Handler, db *store.Store, served *api.ServerForTest, ctx context.Context) CommandWitness {
	asPerson := func(login string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(identity.UserHeader, login)
			if r.Context().Done() == nil {
				r = r.WithContext(ctx)
			}
			mux.ServeHTTP(w, r)
		})
	}
	return CommandWitness{Db: db, Alice: asPerson(apitest.CommandWitnessAlice), Bob: asPerson(apitest.CommandWitnessBob), Person: asPerson, Server: served}
}

func (w CommandWitness) Issues(t *testing.T) []apitest.CommandIssue {
	t.Helper()
	rows, err := w.Db.Pool.Query(t.Context(), `select key, title, coalesce(parent_key, ''), status, last_seq
		from issues where project_key = $1 order by key`, apitest.CommandWitnessProject)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var issues []apitest.CommandIssue
	for rows.Next() {
		var issue apitest.CommandIssue
		if err := rows.Scan(&issue.Key, &issue.Title, &issue.Parent, &issue.Status, &issue.Seq); err != nil {
			t.Fatal(err)
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 {
		t.Fatal("the PostgreSQL witness found no issue fixtures")
	}
	return issues
}

func (w CommandWitness) Unchanged(t *testing.T, before []apitest.CommandIssue) {
	t.Helper()
	if after := w.Issues(t); !slices.Equal(after, before) {
		t.Fatalf("command unexpectedly wrote an issue or issue event:\nbefore %+v\nafter  %+v", before, after)
	}
}

func (w CommandWitness) NewChild(t *testing.T, title, parent string) string {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": apitest.CommandWitnessProject, "title": title, "parent": parent,
	}, "")
	apitest.RequireCommandStatus(t, "seed child issue", res, http.StatusCreated)
	return apitest.DecodeBody[struct{ Key string }](t, res).Key
}

func (w CommandWitness) ReadPlan(t *testing.T, path string) goingplan.Plan {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
	apitest.RequireCommandStatus(t, "read stored plan", res, http.StatusOK)
	plan := apitest.DecodeBody[goingplan.Plan](t, res)
	if plan.Version == "" || len(plan.Rows) == 0 {
		t.Fatalf("plan has no presented version or rows: %s", res.Body)
	}
	return plan
}

func (w CommandWitness) Propose(t *testing.T, words string, changes ...agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: words}, "")
	apitest.RequireCommandStatus(t, "start command run", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	client, request := E4Lease(t, w.Server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: words, Changes: changes}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("store real E4 proposal: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	var plan agentwire.PlanAnswer
	if err := json.Unmarshal(answer.Body, &plan); err != nil || len(plan.Rows) != len(changes) || len(plan.Run) != 0 {
		t.Fatalf("Ask proposal must store all rows and release none for execution: %s, %v", answer.Body, err)
	}
	_, err = client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: request.LeaseToken,
		Step: 2, Call: 1, Kind: agentwire.KindRoute, Tool: changes[0].Tool, Arguments: changes[0].Arguments,
		Row: &agentwire.PlanRow{Plan: plan.Plan, Row: 0}})
	apitest.RequireAgentCode(t, err, apicode.AgentWriteNotApproved.FrameName())
	return apitest.CommandBarRuns + "/" + id, client
}

func (w CommandWitness) Review(t *testing.T, path string, plan goingplan.Plan, rows ...apitest.CommandTick) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review", struct {
		Decision string                `json:"decision"`
		Plan     int                   `json:"plan"`
		Version  string                `json:"version"`
		Rows     []apitest.CommandTick `json:"rows,omitempty"`
	}{"approve", plan.Number, plan.Version, rows}, "")
}

const (
	CommandDocumentBefore      = "Harbour access.\n\nNorth gate opens at eight.\n\nSee the old ferry map.\n\nKeep the tide notice here.\n"
	CommandDocumentAfter       = "Harbour access.\n\nSee the current ferry map.\n\nNorth gate opens at nine.\n\nKeep the tide notice here.\n"
	CommandDocumentQuote       = "North gate opens at eight. See the old ferry map."
	CommandDocumentReplacement = "See the current ferry map.\n\nNorth gate opens at nine."
	CommandDocumentRationale   = "Put the map before the opening time. Give the updated time and map."
	CommandDocumentWords       = "Revise the spec so the current ferry map is before the north gate opening time, and change the time to nine."
	CommandDocumentSummary     = "Place the current map before the new opening time"
	CommandSuggestTool         = "dispatch_suggest"
	CommandDocumentEditTool    = "dispatch_doc_edit"
)

type CommandDocumentFixture struct {
	CommandWitness
	Issue, Artifact string
	Blocks          []apitest.DocumentPreconditionBlock
}

type CommandDocumentState struct {
	Markdown              string
	Version, VersionCount int
}

func SeedCommandDocument(t *testing.T, w CommandWitness) CommandDocumentFixture {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", CommandDocumentBefore)
	f := CommandDocumentFixture{CommandWitness: w, Issue: issue.Key, Artifact: issue.PrimaryArtifactID}
	f.RequireDocument(t, "seed", CommandDocumentState{CommandDocumentBefore, 1, 1})
	f.RequireSuggestions(t, 0, 0)
	f.Blocks = apitest.ReadDocumentPreconditionBlocks(t, w.Alice, f.Artifact)
	if len(f.Blocks) != 4 || f.Blocks[1].ID == f.Blocks[2].ID || f.Blocks[1].Token == f.Blocks[2].Token {
		t.Fatalf("seed must expose four blocks with two distinct guarded targets: %+v", f.Blocks)
	}
	return f
}

func (f CommandDocumentFixture) Document(t *testing.T) CommandDocumentState {
	t.Helper()
	path := strings.ReplaceAll(goingtools.Document, "{id}", f.Artifact)
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, path+"?include=text", nil, "")
	apitest.RequireCommandStatus(t, "read live spec and its version history count", res, http.StatusOK)
	got := apitest.DecodeBody[core.ArtifactV2ForTest](t, res)
	if got.ID != f.Artifact || got.Markdown == nil || got.LatestVersion == nil || got.VersionCount < 1 {
		t.Fatalf("read did not find the seeded versioned spec: %s", res.Body)
	}
	return CommandDocumentState{*got.Markdown, *got.LatestVersion, got.VersionCount}
}

func (f CommandDocumentFixture) RequireDocument(t *testing.T, stage string, want CommandDocumentState) {
	t.Helper()
	if got := f.Document(t); got != want {
		t.Fatalf("%s: spec markdown = %q, latest version = %d, versions = %d; want %q, %d, %d",
			stage, got.Markdown, got.Version, got.VersionCount, want.Markdown, want.Version, want.VersionCount)
	}
}

func (f CommandDocumentFixture) RequireSuggestions(t *testing.T, wantTotal, wantOpen int) {
	t.Helper()
	var total, open int
	if err := f.Db.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where not resolved and suggestion->>'accepted' is null and deleted_at is null)
		from comments where suggestion is not null and
		(issue_key = $1 or artifact_id::text = $2 or anchor->>'artifact_id' = $2)`, f.Issue, f.Artifact).
		Scan(&total, &open); err != nil {
		t.Fatalf("count stored suggestions: %v", err)
	}
	if total != wantTotal || open != wantOpen {
		t.Fatalf("spec has %d stored suggestions (%d open), want %d (%d open)", total, open, wantTotal, wantOpen)
	}
}

func (f CommandDocumentFixture) ReadSuggestion(t *testing.T, id string) model.Comment {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v1/comments/"+id, nil, "")
	apitest.RequireCommandStatus(t, "read stored suggestion", res, http.StatusOK)
	return apitest.DecodeBody[struct{ Comment model.Comment }](t, res).Comment
}

func (f CommandDocumentFixture) RequireOpenRevision(t *testing.T) string {
	t.Helper()
	var id string
	if err := f.Db.Pool.QueryRow(t.Context(), `select id::text from comments
		where anchor->>'artifact_id' = $1 and anchor->>'quote' = $2 and suggestion is not null`,
		f.Artifact, CommandDocumentQuote).Scan(&id); err != nil {
		t.Fatalf("find the suggestion on both target blocks: %v", err)
	}
	got := f.ReadSuggestion(t, id)
	if got.ID != id || got.Anchor == nil || got.Anchor.ArtifactID != f.Artifact || got.Anchor.Orphaned ||
		got.Suggestion == nil || got.Suggestion.ReplaceWith != CommandDocumentReplacement || got.Resolved || got.Suggestion.Accepted != nil {
		t.Fatalf("want a live, open replacement on the seeded spec, got %+v", got)
	}
	return id
}

func (f CommandDocumentFixture) Accept(t *testing.T, id string) {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodPut, "/api/v2/comments/"+id+"/state", map[string]string{"state": "accepted"}, "")
	apitest.RequireCommandStatus(t, "Accept the open suggestion", res, http.StatusOK)
	got := f.ReadSuggestion(t, id)
	if got.Suggestion == nil || got.Suggestion.Accepted == nil || !*got.Suggestion.Accepted || !got.Resolved {
		t.Fatalf("Accept did not settle the suggestion: %+v", got)
	}
}

func (f CommandDocumentFixture) DirectEdit() map[string]any {
	return map[string]any{
		"ops": []map[string]string{
			{"op": "move", "block": f.Blocks[2].ID, "before": "block:" + f.Blocks[1].ID},
			{"op": "replace", "find": "See the old ferry map.", "with": "See the current ferry map."},
			{"op": "replace", "find": "North gate opens at eight.", "with": "North gate opens at nine."},
		},
		"precondition": map[string][]apitest.DocumentPreconditionBlock{"blocks": f.Blocks[1:3]},
		"summary":      CommandDocumentSummary,
	}
}

func (f CommandDocumentFixture) SuggestChange(t *testing.T) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]string{
		"issue": f.Issue, "artifact": f.Artifact, "quote": CommandDocumentQuote,
		"replace_with": CommandDocumentReplacement, "body": CommandDocumentRationale,
	})}
}

func (f CommandDocumentFixture) ApproveDocument(t *testing.T, words string, change agentwire.PlanChange, openBefore int) goingplan.Plan {
	t.Helper()
	before := f.Document(t)
	path, client := f.Propose(t, words, change)
	plan := f.ReadPlan(t, path)
	if plan.State != agentwire.StateWaiting || len(plan.Rows) != 1 || plan.Rows[0].Tool != change.Tool || plan.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want one waiting %s row, got %+v", change.Tool, plan)
	}
	var preview struct {
		Diff string `json:"diff"`
	}
	if err := json.Unmarshal(plan.Rows[0].After, &preview); err != nil ||
		!strings.Contains(preview.Diff, "+See the current ferry map.\n") ||
		!strings.Contains(preview.Diff, "+North gate opens at nine.\n") ||
		strings.Index(preview.Diff, "+See the current ferry map.\n") > strings.Index(preview.Diff, "+North gate opens at nine.\n") {
		t.Fatalf("review must show the actual reordered document diff: %q (%v)", preview.Diff, err)
	}
	f.RequireDocument(t, "before Approve", before)
	f.RequireSuggestions(t, openBefore, openBefore)
	apitest.RequireCommandStatus(t, "approve only the displayed doc row", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	f.RequireDocument(t, "after Approve, before the leased worker runs", before)
	f.RequireSuggestions(t, openBefore, openBefore)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	return plan
}

func (f CommandDocumentFixture) PostSuggestion(t *testing.T, quote, replacement string) string {
	t.Helper()
	tool, ok := goingtools.Lookup(CommandSuggestTool)
	if !ok {
		t.Fatalf("%s is absent from the route inventory", CommandSuggestTool)
	}
	for _, route := range tool.Routes {
		if route.Path["key"] != "issue" {
			continue
		}
		path := strings.ReplaceAll(route.Pattern, "{key}", f.Issue)
		res := apitest.DispatchRequest(t, f.Alice, route.Method, path, map[string]any{
			"body":       CommandDocumentRationale,
			"anchor":     map[string]string{"artifact": f.Artifact, "quote": quote},
			"suggestion": map[string]string{"replace_with": replacement},
		}, "")
		apitest.RequireCommandStatus(t, "post a standard suggestion", res, http.StatusCreated)
		return apitest.DecodeBody[model.Comment](t, res).ID
	}
	t.Fatalf("%s has no registered issue route", CommandSuggestTool)
	return ""
}
