package main

import (
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	botAppRepo = "acme/widgets"
	botAppHead = "1111111111111111111111111111111111111111"
	// botAppWorkflowNode is #8, a pull request whose change touches a workflow file.
	botAppWorkflowNode = "PR_8"
)

// botAppIdentity is one GitHub App of botAppGitHub: its name in the fake's record, the client ID
// its JWT names, its numeric ID and slug, its installation on acme/widgets and the key it signs
// with.
type botAppIdentity struct {
	name, clientID, slug string
	id, installation     int64
	key                  *rsa.PrivateKey
	pem                  string
}

// botAppToken is a token the fake minted: the App it was minted for, the permissions the mint
// asked for, and the repositories it named by name or by ID (neither for an installation-wide
// token).
type botAppToken struct {
	app           string
	permissions   map[string]string
	repositories  []string
	repositoryIDs []int64
}

// scoped is whether the token names acme/widgets alone, by name or by ID.
func (t botAppToken) scoped() bool {
	return slices.Equal(t.repositories, []string{"widgets"}) && len(t.repositoryIDs) == 0 ||
		len(t.repositories) == 0 && slices.Equal(t.repositoryIDs, []int64{11})
}

// botAppRequest is one request the fake was sent: its method and path, the App whose JWT or token
// carried it ("" for none), whether a JWT carried it, the token's mint where a token did, and the
// body.
type botAppRequest struct {
	method, path, app string
	jwt               bool
	token             botAppToken
	body              string
}

func (r botAppRequest) String() string {
	return fmt.Sprintf("%s %s as %s (jwt %t, token %+v)", r.method, r.path, r.app, r.jwt, r.token)
}

// botAppGitHub is a GitHub of one repository, acme/widgets, and two Apps installed on it with every
// write grant the merge bot needs: Dispatch's own and the merge bot's. It tells the Apps apart by
// the key that signed each JWT, and a token by the App it minted it for. It answers each App's
// installation lookup, grant, identity and token mints, the repository's read, the bot's writes (a
// check run's post and completion, a workflow dispatch, a run's cancel, a queue entry and removal)
// and the reads the test makes beside them: the workflow's runs, the head's check runs (one
// `merge-bot` run of each App, both with external ID "intent") and a pull request's queue
// timeline, whose one entry is the merge bot App's.
type botAppGitHub struct {
	t        *testing.T
	base     string
	dispatch botAppIdentity
	bot      botAppIdentity

	mu       sync.Mutex
	tokens   map[string]botAppToken
	requests []botAppRequest
}

func startBotAppGitHub(t *testing.T) *botAppGitHub {
	t.Helper()
	identity := func(name, clientID, slug string, id, installation int64) botAppIdentity {
		key, pem := githubapptest.Key(t)
		return botAppIdentity{name: name, clientID: clientID, slug: slug, id: id, installation: installation, key: key, pem: pem}
	}
	g := &botAppGitHub{t: t, tokens: map[string]botAppToken{},
		dispatch: identity("dispatch", "Iv1.dispatch", "dispatch-app", 101, 7),
		bot:      identity("merge-bot", "Iv1.merge-bot", "merge-bot-app", 202, 8),
	}
	g.base = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	return g
}

// dispatchClient is Dispatch's own App client, as main builds it.
func (g *botAppGitHub) dispatchClient(t *testing.T) *githubapp.Client {
	t.Helper()
	client, err := githubapp.New(&auth.AppConfig{ID: g.dispatch.id, ClientID: g.dispatch.clientID, PEM: g.dispatch.pem}, g.base)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// botEnvironment is the merge bot App's settings, pointed at the fake.
func (g *botAppGitHub) botEnvironment() map[string]string {
	return map[string]string{
		"DISPATCH_MERGE_BOT_APP_CLIENT_ID": g.bot.clientID,
		"DISPATCH_MERGE_BOT_APP_ID":        strconv.FormatInt(g.bot.id, 10),
		"DISPATCH_MERGE_BOT_APP_PEM_B64":   g.bot.pem,
		"DISPATCH_GITHUB_API_BASE":         g.base,
	}
}

func (g *botAppGitHub) sent() []botAppRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

func (g *botAppGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		g.t.Errorf("read the request body: %v", err)
	}
	request := botAppRequest{method: r.Method, path: r.URL.Path, body: string(body)}
	var app *botAppIdentity
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	for _, candidate := range []*botAppIdentity{&g.dispatch, &g.bot} {
		if issuer, ok := githubapptest.JWTIssuer(bearer, &candidate.key.PublicKey); ok && issuer == candidate.clientID {
			app, request.jwt = candidate, true
		}
	}
	g.mu.Lock()
	if !request.jwt {
		token, minted := g.tokens[bearer]
		if minted {
			request.token = token
			if token.app == g.bot.name {
				app = &g.bot
			} else {
				app = &g.dispatch
			}
		}
	}
	if app != nil {
		request.app = app.name
	}
	g.requests = append(g.requests, request)
	g.mu.Unlock()
	if app == nil {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	grant := map[string]string{"actions": "write", "checks": "write", "contents": "write", "pull_requests": "write", "workflows": "write", "metadata": "read"}
	installation := "/app/installations/" + strconv.FormatInt(app.installation, 10)
	repoPath := "/repos/" + botAppRepo
	encode := func(status int, value any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}
	switch route := r.Method + " " + r.URL.Path; {
	case request.jwt && (route == "GET "+repoPath+"/installation" || route == "GET "+installation):
		encode(http.StatusOK, map[string]any{"id": app.installation, "permissions": grant})
	case request.jwt && route == "GET /app":
		encode(http.StatusOK, map[string]any{"id": app.id, "slug": app.slug})
	case request.jwt && route == "POST "+installation+"/access_tokens":
		g.mint(w, app, body)
	case request.jwt:
		githubtest.Unexpected(g.t, w, r)
	case route == "GET "+repoPath:
		encode(http.StatusOK, map[string]any{"id": 11, "full_name": botAppRepo})
	case route == "POST "+repoPath+"/check-runs":
		encode(http.StatusCreated, map[string]any{"id": 501})
	case route == "PATCH "+repoPath+"/check-runs/501":
		encode(http.StatusOK, map[string]any{"id": 501})
	case route == "POST "+repoPath+"/actions/workflows/ci.yaml/dispatches" && strings.Contains(string(body), "return_run_details"):
		encode(http.StatusOK, map[string]any{"workflow_run_id": 701})
	case route == "POST "+repoPath+"/actions/workflows/ci.yaml/dispatches":
		w.WriteHeader(http.StatusNoContent)
	case route == "POST "+repoPath+"/actions/runs/800/cancel":
		w.WriteHeader(http.StatusAccepted)
	case route == "GET "+repoPath+"/actions/workflows/ci.yaml/runs":
		encode(http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	case route == "GET "+repoPath+"/commits/"+botAppHead+"/check-runs":
		runs := []map[string]any{
			{"id": 601, "name": "merge-bot", "head_sha": botAppHead, "external_id": "intent", "app": map[string]any{"id": g.dispatch.id}},
			{"id": 602, "name": "merge-bot", "head_sha": botAppHead, "external_id": "intent", "app": map[string]any{"id": g.bot.id}},
		}
		encode(http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
	case route == "POST /graphql":
		g.graphQL(w, body, request.token)
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// mint answers a token mint of app's installation: the token it asked for, named for its App and
// its order, with GitHub's implicit metadata read beside the permissions it asked for, and, for a
// mint that names its repository, that one repository.
func (g *botAppGitHub) mint(w http.ResponseWriter, app *botAppIdentity, body []byte) {
	var asked struct {
		Permissions   map[string]string `json:"permissions"`
		Repositories  []string          `json:"repositories"`
		RepositoryIDs []int64           `json:"repository_ids"`
	}
	if err := json.Unmarshal(body, &asked); err != nil {
		g.t.Errorf("decode the mint %s: %v", body, err)
	}
	g.mu.Lock()
	token := fmt.Sprintf("ghs_%s_%d", app.name, len(g.tokens)+1)
	g.tokens[token] = botAppToken{app: app.name, permissions: asked.Permissions, repositories: asked.Repositories, repositoryIDs: asked.RepositoryIDs}
	g.mu.Unlock()
	permissions := maps.Clone(asked.Permissions)
	permissions["metadata"] = "read"
	answer := map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC(), "permissions": permissions}
	if len(asked.Repositories) > 0 || len(asked.RepositoryIDs) > 0 {
		answer["repository_selection"] = "selected"
		answer["repositories"] = []map[string]any{{"id": 11, "full_name": botAppRepo}}
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(answer)
}

// graphQL answers a queue entry or removal as GitHub answers one it applied, and a timeline read
// with the merge bot App's one queue entry, whose actor GraphQL names by the App's bare login.
// botAppWorkflowNode changes a workflow file: as GitHub does, its entry is refused
// (UNPROCESSABLE) unless token holds Workflows write.
func (g *botAppGitHub) graphQL(w http.ResponseWriter, body []byte, token botAppToken) {
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		g.t.Errorf("decode the query %s: %v", body, err)
	}
	for _, operation := range []string{"enqueuePullRequest", "dequeuePullRequest"} {
		if strings.Contains(request.Query, operation) {
			if operation == "enqueuePullRequest" && request.Variables["id"] == botAppWorkflowNode && token.permissions["workflows"] != "write" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{operation: nil}, "errors": []any{map[string]any{
					"type": "UNPROCESSABLE", "message": "Pull request refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yaml` without `workflows` permission"}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{operation: map[string]any{
				"clientMutationId": request.Variables["intent"],
				"mergeQueueEntry":  map[string]any{"position": 1, "pullRequest": map[string]any{"id": request.Variables["id"], "headRefOid": botAppHead}},
			}}})
			return
		}
	}
	if strings.Contains(request.Query, "timelineItems") {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"timelineItems": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
			"nodes": []any{map[string]any{"__typename": "AddedToMergeQueueEvent", "createdAt": "2026-12-15T00:00:02Z",
				"actor": map[string]any{"__typename": "Bot", "login": g.bot.slug}}},
		}}}}})
		return
	}
	g.t.Errorf("unexpected query %s", request.Query)
	w.WriteHeader(http.StatusBadRequest)
}

// botWrite is one GitHub write of the merge bot: what it is, the request that makes it, a route and
// text its body holds, and the exact permissions its token must hold. A push the staging worker
// sends has no route here: minted is the token driveMergeBot minted for it.
type botWrite struct {
	name, route, body string
	permissions       map[string]string
	minted            func(botDrive) string
}

// madeBy is whether r is a request of the write. A queue write's body is a GraphQL mutation; the
// timeline read the same route serves is a query, and no write.
func (w botWrite) madeBy(r botAppRequest) bool {
	return w.route != "" && r.method+" "+r.path == w.route && strings.Contains(r.body, w.body)
}

// botWrites is every GitHub write of the merge bot.
var botWrites = []botWrite{
	{"the merge-bot check run's post", "POST /repos/acme/widgets/check-runs", "", map[string]string{"checks": "write"}, nil},
	{"the merge-bot check run's completion", "PATCH /repos/acme/widgets/check-runs/501", "", map[string]string{"checks": "write"}, nil},
	{"the queue entry and removal", "POST /graphql", `"id":"PR_7"`, map[string]string{"contents": "write", "pull_requests": "write"}, nil},
	{"the queue entry of a workflow change", "POST /graphql", `"id":"` + botAppWorkflowNode + `"`, map[string]string{"contents": "write", "pull_requests": "write", "workflows": "write"}, nil},
	{"the staging push", "", "", map[string]string{"contents": "write"}, func(d botDrive) string { return d.pushToken }},
	{"the staging push of a workflow change", "", "", map[string]string{"contents": "write", "workflows": "write"}, func(d botDrive) string { return d.workflowsToken }},
}

// botDrive is what driving the bot answered: the staging worker's push tokens, of a push and of a
// push of a workflow change, and the token of a fetch that writes nothing, the check runs the
// tree-check read takes for the bot's own, and the queue timeline's state.
type botDrive struct {
	pushToken      string
	workflowsToken string
	fetchToken     string
	ownChecks      []int64
	queued         string
}

// driveMergeBot makes every GitHub write of bot through the fields it makes them through, and the
// reads beside them that tell the bot's own App: the staging runs, the tree check's own check runs
// and the queue timeline.
func driveMergeBot(t *testing.T, bot *mergebot.Bot) botDrive {
	t.Helper()
	ctx := t.Context()
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	_, err := bot.Writes.PostCheck(ctx, botAppRepo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: botAppHead, ExternalID: "intent", Status: "in_progress"})
	must("post the merge-bot check", err)
	must("complete the merge-bot check", bot.Writes.CompleteCheck(ctx, botAppRepo, 501, "success", "tested", "tested"))
	queue, ok := bot.Writes.(mergebot.QueueWrites)
	if !ok {
		t.Fatal("the bot's writes make no queue writes")
	}
	_, err = queue.Enqueue(ctx, botAppRepo, "PR_7", botAppHead, "intent", false)
	must("enter the queue", err)
	_, err = queue.Enqueue(ctx, botAppRepo, botAppWorkflowNode, botAppHead, "intent", true)
	must("enter the queue with a workflow change", err)
	_, err = queue.Dequeue(ctx, botAppRepo, "PR_7", botAppHead, "intent")
	must("leave the queue", err)
	var drive botDrive
	drive.pushToken, err = bot.Tokens.ContentsWriteToken(ctx, botAppRepo)
	must("mint the staging push token", err)
	drive.workflowsToken, err = bot.Tokens.WorkflowsWriteToken(ctx, botAppRepo)
	must("mint the staging push token of a workflow change", err)
	drive.fetchToken, err = bot.Tokens.FetchToken(ctx, botAppRepo)
	must("mint the person-order fetch token", err)
	_, err = bot.StagingGitHub.EventRuns(ctx, botAppRepo, botAppHead, mergebot.StagingRunEvent)
	must("read the staging's push runs", err)
	drive.ownChecks, err = bot.TreeGitHub.CheckRunsByExternalID(ctx, botAppRepo, botAppHead, "intent")
	must("read the tree check's own check runs", err)
	queueReads, ok := bot.StagingGitHub.(mergebot.QueueReads)
	if !ok {
		t.Fatal("the bot's staging reads make no queue reads")
	}
	drive.queued, _, err = queueReads.QueueHistory(ctx, botAppRepo, 7, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	must("read the queue timeline", err)
	return drive
}

// misrouted is each write of botWrites that some request of it, or the token minted for it, did
// not make with a token of app with exactly that write's permissions on acme/widgets alone: named
// by its name where byName, as a repository writer names it, and by name or by ID otherwise, as
// Dispatch's own App client names it by the ID it reads first.
func misrouted(requests []botAppRequest, tokens map[string]botAppToken, drive botDrive, app string, byName bool) []string {
	exact := func(token botAppToken, permissions map[string]string) bool {
		scoped := token.scoped()
		if byName {
			scoped = slices.Equal(token.repositories, []string{"widgets"})
		}
		return token.app == app && maps.Equal(token.permissions, permissions) && scoped
	}
	var faults []string
	for _, write := range botWrites {
		if write.minted != nil {
			if !exact(tokens[write.minted(drive)], write.permissions) {
				faults = append(faults, write.name)
			}
			continue
		}
		made := false
		for _, r := range requests {
			if !write.madeBy(r) {
				continue
			}
			made = true
			if !exact(r.token, write.permissions) {
				faults = append(faults, write.name)
				break
			}
		}
		if !made {
			faults = append(faults, write.name+" (never sent)")
		}
	}
	slices.Sort(faults)
	return slices.Compact(faults)
}

// strayed is each request other than a write of botWrites that carried a token of app, and each
// token of app that names no repository by its name: an installation-wide token, or one named by
// the ID an installation-wide token read.
func strayed(requests []botAppRequest, tokens map[string]botAppToken, app string) []string {
	var faults []string
	for _, r := range requests {
		written := slices.ContainsFunc(botWrites, func(write botWrite) bool { return write.madeBy(r) })
		if !written && r.app == app && !r.jwt {
			faults = append(faults, "a read as "+app+": "+r.String())
		}
	}
	for _, token := range tokens {
		if token.app == app && len(token.repositories) == 0 {
			faults = append(faults, fmt.Sprintf("a token of %s that names no repository by its name: %+v", app, token))
		}
	}
	slices.Sort(faults)
	return faults
}

// With the DISPATCH_MERGE_BOT_APP_* settings, every GitHub write of the merge bot main wires
// (wireMergeWindow) goes through the merge bot's App: the staging push's token, the staging
// dispatch, the merge-bot check run's post and completion, the tree check's CI dispatch and cancel,
// and the queue entry and removal. Each is made with a token that App minted by the repository's
// name for that repository alone, with exactly the permissions the write needs, and that App mints
// no installation-wide token. Nothing else goes through that App: every read beside the writes is
// Dispatch's own App's, and the merge window's evaluator main wires posts through Dispatch's own
// client, not the writer. The tree-check and queue-timeline reads take the bot's own check runs and
// queue entries to be the merge bot App's, and the boot line names that App. With no setting, every
// write goes through Dispatch's own App as before, the merge bot App is sent nothing, and the boot
// line names Dispatch's App.
//
// The person-order coverage check's fetch writes nothing, so its token is Dispatch's own App's,
// with Contents read alone, whatever the setting.
//
// The planted faults each leave one of the bot's writers on Dispatch's own App, as a wiring that
// forgot it would, and the check names that write and only it: so the check sees each writer. One
// more moves the fetch token onto the merge bot's App.
func TestEveryMergeBotWriteGoesThroughItsOwnApp(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	type plant func(bot *mergebot.Bot, dispatch, writer *githubapp.Client)
	for _, row := range []struct {
		name  string
		unset bool
		plant plant
		// faults is what misrouted names: nothing, or the writes the planted fault left behind.
		faults []string
		// fetchedAsBot is whether the fetch token is planted on the merge bot's App.
		fetchedAsBot bool
	}{
		{name: "the merge bot's App"},
		{name: "planted: the land writes left on Dispatch's App",
			plant: func(bot *mergebot.Bot, dispatch, _ *githubapp.Client) {
				bot.Writes = mergebotgithub.NewLandWrites(dispatch, dispatch, database.Pool)
			},
			faults: []string{"the merge-bot check run's completion", "the merge-bot check run's post", "the queue entry and removal", "the queue entry of a workflow change"}},
		{name: "planted: the staging push token left on Dispatch's App",
			plant: func(bot *mergebot.Bot, dispatch, _ *githubapp.Client) {
				bot.Tokens = mergeBotTokens{writer: dispatch, reader: dispatch}
			},
			faults: []string{"the staging push", "the staging push of a workflow change"}},
		{name: "planted: the fetch token on the merge bot's App",
			plant: func(bot *mergebot.Bot, _, writer *githubapp.Client) {
				bot.Tokens = mergeBotTokens{writer: writer, reader: writer}
			},
			fetchedAsBot: true},
		{name: "no setting: Dispatch's own App", unset: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := startBotAppGitHub(t)
			dispatch := fake.dispatchClient(t)
			environment := map[string]string{"DISPATCH_GITHUB_API_BASE": fake.base}
			if !row.unset {
				environment = fake.botEnvironment()
			}
			boot := resolveWith(t, environment)
			wired, err := boot.wireMergeWindow(database.Pool, dispatch, fake.dispatch.id, nil, nil, api.Deps{}, nil, []string{botAppRepo}, nil)
			if err != nil {
				t.Fatal(err)
			}
			bot := wired.bot
			if wired.evaluator.GitHub != dispatch {
				t.Errorf("the merge window's evaluator posts through %p, want Dispatch's own client %p", wired.evaluator.GitHub, dispatch)
			}
			wantAppID := fake.bot.id
			if row.unset {
				wantAppID = fake.dispatch.id
			}
			if wired.botAppID != wantAppID {
				t.Errorf("the boot line names App %d as the bot's, want %d", wired.botAppID, wantAppID)
			}
			if row.plant != nil {
				writer, err := boot.mergeBotWriter(dispatch, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				row.plant(bot, dispatch, writer)
			}
			drive := driveMergeBot(t, bot)
			fake.mu.Lock()
			tokens := maps.Clone(fake.tokens)
			fake.mu.Unlock()
			requests := fake.sent()
			fetch := tokens[drive.fetchToken]
			fetchedAsDispatch := fetch.app == fake.dispatch.name && maps.Equal(fetch.permissions, map[string]string{"contents": "read"}) && fetch.scoped()
			if fetchedAsDispatch == row.fetchedAsBot {
				t.Errorf("the fetch token is %+v; Dispatch's own App's with Contents read alone is %t, want %t", fetch, fetchedAsDispatch, !row.fetchedAsBot)
			}

			if row.unset {
				if faults := misrouted(requests, tokens, drive, fake.dispatch.name, false); len(faults) != 0 {
					t.Errorf("with no setting, writes not made as Dispatch's own App as before: %q", faults)
				}
				if slices.ContainsFunc(requests, func(r botAppRequest) bool { return r.app == fake.bot.name }) {
					t.Errorf("with no setting, the merge bot App was sent a request: %v", requests)
				}
				if !slices.Equal(drive.ownChecks, []int64{601}) || drive.queued != "ambiguous" {
					t.Errorf("with no setting, the bot's own check runs %v and queue state %q; want Dispatch's run 601, and the other App's entry ambiguous", drive.ownChecks, drive.queued)
				}
				return
			}
			if faults := misrouted(requests, tokens, drive, fake.bot.name, true); !slices.Equal(faults, row.faults) {
				t.Errorf("misrouted writes %q, want %q; requests:\n%v", faults, row.faults, requests)
			}
			if faults := strayed(requests, tokens, fake.bot.name); len(faults) != 0 {
				t.Errorf("the merge bot App made more than the bot's writes: %q", faults)
			}
			if row.plant == nil && (!slices.Equal(drive.ownChecks, []int64{602}) || drive.queued != "added") {
				t.Errorf("the bot's own check runs %v and queue state %q; want the merge bot App's run 602 and its entry added", drive.ownChecks, drive.queued)
			}
		})
	}
}
