package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

// issueContinuationCaptureDirEnv names a directory into which
// TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer writes its captured fixtures for
// the load client and judge (first, later and last pages, one 400 and one 410 with their headers
// and access-log lines, healthz-head.json, healthz-head-unannounced.json, and beside a base build
// base-refused-continuation.json and healthz-base.json). Unset, the test writes nothing.
const issueContinuationCaptureDirEnv = "ISSUE_CONTINUATION_CAPTURE_DIR"

// continuationAnnounceLock is startup.announceLock (internal/dispatch/startup/started.go): the
// transaction advisory lock the fleet build announcer tries with pg_try_advisory_xact_lock before
// inserting a server_build_announcements row. Holding it on a fresh database before the server
// starts keeps fleet_commit null so the test can capture healthz-head-unannounced.json.
const continuationAnnounceLock int64 = 0x44414E4E4F554E43

// builtContinuationItem is one item of a /api/v2 issue-list answer read on the built server.
type builtContinuationItem struct {
	Key         string  `json:"key"`
	Status      string  `json:"status"`
	Route       *string `json:"route"`
	RouteStatus *string `json:"route_status"`
	Parent      *string `json:"parent"`
	LastEventID *int64  `json:"last_event_id"`
}

// builtContinuationPage is one page of a /api/v2 issue-list answer read on the built server.
type builtContinuationPage struct {
	Items           []builtContinuationItem `json:"items"`
	Total           *int                    `json:"total"`
	Limit           int                     `json:"limit"`
	Offset          int                     `json:"offset"`
	ChangedThrough  *int64                  `json:"changed_through"`
	ChangedComplete *bool                   `json:"changed_complete"`
}

// keys are the page's item keys in its order.
func (p builtContinuationPage) keys() []string {
	keys := make([]string, len(p.Items))
	for i, item := range p.Items {
		keys[i] = item.Key
	}
	return keys
}

// decodeBuiltContinuationPage decodes answer as a 200 /api/v2 issue-list page.
func decodeBuiltContinuationPage(t *testing.T, what string, answer httpAnswer) builtContinuationPage {
	t.Helper()
	if answer.status != http.StatusOK {
		t.Fatalf("%s: %s, want 200", what, answer)
	}
	var page builtContinuationPage
	if err := json.Unmarshal(answer.body, &page); err != nil {
		t.Fatalf("%s: decode %s: %v", what, answer.body, err)
	}
	return page
}

// continuationNextLinks returns every Link header value whose rel is "next".
func continuationNextLinks(header http.Header) []string {
	var found []string
	for _, value := range header.Values("Link") {
		if strings.Contains(value, `rel="next"`) {
			found = append(found, value)
		}
	}
	return found
}

// continuationNextTarget parses the single Link: rel="next" target and decodes its page_token.
func continuationNextTarget(t *testing.T, what string, answer httpAnswer) (string, continuation.Token) {
	t.Helper()
	links := continuationNextLinks(answer.header)
	if len(links) != 1 {
		t.Fatalf("%s: Link rel=\"next\" values = %q, want exactly one", what, links)
	}
	link := links[0]
	if !strings.HasPrefix(link, "<") || !strings.HasSuffix(link, `>; rel="next"`) {
		t.Fatalf("%s: unexpected Link value %q", what, link)
	}
	target := strings.TrimSuffix(strings.TrimPrefix(link, "<"), `>; rel="next"`)
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("%s: parse Link target %q: %v", what, target, err)
	}
	rawToken := parsed.Query().Get("page_token")
	token, err := continuation.DecodeToken(rawToken)
	if err != nil {
		t.Fatalf("%s: decode page_token %q from %q: %v", what, rawToken, target, err)
	}
	return target, token
}

// continuationNextCursorTarget parses the single Link: rel="next" target of a changed_after page.
func continuationNextCursorTarget(t *testing.T, what string, answer httpAnswer) string {
	t.Helper()
	links := continuationNextLinks(answer.header)
	if len(links) != 1 {
		t.Fatalf("%s: Link rel=\"next\" values = %q, want exactly one", what, links)
	}
	link := links[0]
	if !strings.HasPrefix(link, "<") || !strings.HasSuffix(link, `>; rel="next"`) {
		t.Fatalf("%s: unexpected Link value %q", what, link)
	}
	return strings.TrimSuffix(strings.TrimPrefix(link, "<"), `>; rel="next"`)
}

// continuationReplaceToken replaces token's encoded value in target with replacement.
func continuationReplaceToken(t *testing.T, target string, oldToken, newToken continuation.Token) string {
	t.Helper()
	oldPart := "page_token=" + oldToken.Encode()
	if !strings.Contains(target, oldPart) {
		t.Fatalf("%s does not hold %s", target, oldPart)
	}
	return strings.Replace(target, oldPart, "page_token="+newToken.Encode(), 1)
}

// continuationTargetWith sets key=value on target's query.
func continuationTargetWith(t *testing.T, target, key, value string) string {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %s: %v", target, err)
	}
	query := parsed.Query()
	query.Set(key, value)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// continuationHeadCommit returns the git HEAD commit SHA of this checkout.
func continuationHeadCommit(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = "."
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("read HEAD commit with git rev-parse HEAD: %v", err)
	}
	commit := strings.TrimSpace(string(out))
	if len(commit) != 40 {
		t.Fatalf("git rev-parse HEAD = %q, want a 40-character commit SHA", commit)
	}
	return commit
}

// walkProjectSeed holds the keys written for project WALK: 120 issues with a 40-issue subtree
// under root, 20 routed issues (standing unknown without a listener), and 20 issues pinned by the
// reader.
type walkProjectSeed struct {
	project string
	root    string
	all     []string
}

// arrangeWalkProject inserts project WALK and its 120 issues by SQL alongside AccessTree and
// arrangeChangedAfterPages's padding so every walk fits one limit=250 read while spanning more
// than three pages at its walk limit.
func arrangeWalkProject(t *testing.T, database *store.Store, owner, reader string) walkProjectSeed {
	t.Helper()
	ctx := context.Background()
	const (
		project = "WALK"
		total   = 120
	)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, next_number)
		values ($1, 'Continuation walk', $2, $3)
	`, project, owner, total+1); err != nil {
		t.Fatalf("insert project %s: %v", project, err)
	}
	// WALK-1 is the root of a 40-issue subtree (WALK-2..WALK-41: 20 backlog, 20 todo).
	// WALK-42..WALK-61 are 20 routed open issues (10 backlog, 10 todo).
	// WALK-62..WALK-81 are 20 pinned open issues (10 backlog, 10 todo) for reader.
	// WALK-82..WALK-120 are 39 plain open issues (20 backlog, 19 todo).
	// Ranks use base-62 prefix 'm' so PATCH {"rank": {"before": ...}} always has room ahead of them.
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank, parent_key, route)
		select
			'WALK-' || n,
			'WALK',
			n,
			'Walk issue ' || n,
			case
				when n = 1 then 'todo'
				when n between 2 and 21 then 'backlog'
				when n between 22 and 41 then 'todo'
				when n between 42 and 51 then 'backlog'
				when n between 52 and 61 then 'todo'
				when n between 62 and 71 then 'backlog'
				when n between 72 and 81 then 'todo'
				when n between 82 and 101 then 'backlog'
				else 'todo'
			end,
			jsonb_build_object('kind', 'user', 'id', $1::text),
			'm' || lpad(n::text, 7, '0'),
			case when n between 2 and 41 then 'WALK-1' else null end,
			case when n between 42 and 61 then 'role:walk-unknown' else null end
		from generate_series(1, $2::int) as n
	`, owner, total); err != nil {
		t.Fatalf("insert issues for %s: %v", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_issue_state (login, issue_key, pinned)
		select $1, 'WALK-' || n, true
		from generate_series(62, 81) as n
		on conflict (login, issue_key) do update set pinned = true
	`, reader); err != nil {
		t.Fatalf("pin issues for %s: %v", reader, err)
	}
	all := make([]string, total)
	for i := range total {
		all[i] = fmt.Sprintf("%s-%d", project, i+1)
	}
	return walkProjectSeed{project: project, root: "WALK-1", all: all}
}

// continuationTablesCounts reads the row counts of both continuation tables.
func continuationTablesCounts(t *testing.T, database *store.Store) (continuations, keyRows int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from issue_continuations),
		       (select count(*) from issue_continuation_keys)
	`).Scan(&continuations, &keyRows); err != nil {
		t.Fatalf("count continuation tables: %v", err)
	}
	return continuations, keyRows
}

// continuationTablesDigest reads a deterministic digest of every row of both continuation tables so
// a refusal row can prove the request wrote nothing to either table.
func continuationTablesDigest(t *testing.T, database *store.Store) string {
	t.Helper()
	var digest string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(md5(
			(select coalesce(string_agg(id::text || '|' || owner || '|' || route || '|' || path || '|' || filters || '|' || total::text || '|' || extract(epoch from expires_at)::text, ',' order by id), '') from issue_continuations)
			|| '#' ||
			(select coalesce(string_agg(continuation_id::text || '|' || chunk::text || '|' || array_to_string(keys, ';'), ',' order by continuation_id, chunk), '') from issue_continuation_keys)
		), '')
	`).Scan(&digest); err != nil {
		t.Fatalf("digest continuation tables: %v", err)
	}
	return digest
}

// readHealthz reads GET /healthz from process and decodes its commit and fleet_commit.
type builtHealthz struct {
	OK          bool    `json:"ok"`
	DB          bool    `json:"db"`
	Commit      *string `json:"commit"`
	FleetCommit *string `json:"fleet_commit"`
}

func readBuiltHealthz(t *testing.T, process *dispatchProcess) (builtHealthz, []byte) {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/healthz", "", nil)
	if answer.status != http.StatusOK {
		t.Fatalf("GET /healthz: %s, want 200", answer)
	}
	var body builtHealthz
	if err := json.Unmarshal(answer.body, &body); err != nil {
		t.Fatalf("decode /healthz %s: %v", answer.body, err)
	}
	return body, answer.body
}

// waitForBuiltAccessLine waits for the single msg="dispatch: request" line in process's output
// carrying user_agent=userAgent and returns the raw line.
func waitForBuiltAccessLine(t *testing.T, process *dispatchProcess, userAgent string) string {
	t.Helper()
	needle := "user_agent=" + userAgent
	msgNeedle := `msg="` + accesslog.Message + `"`
	return testwait.Until(t, "access-log line for "+userAgent, func() (string, bool) {
		for line := range strings.SplitSeq(process.Output.String(), "\n") {
			if strings.Contains(line, msgNeedle) && strings.Contains(line, needle) {
				return line, true
			}
		}
		return "no access-log line for " + userAgent + " yet", false
	})
}

// TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer is check c-continuation on the
// built server: envoy-dispatch built from this tree and stamped with the head's commit, running
// with a 1 s maintenance sweep interval against AccessTree, arrangeChangedAfterPages's padding,
// and project WALK (120 issues: a 40-issue subtree, 20 routed issues, 20 pinned issues). It proves
// opt-in behaviour, single-page no-write, cut-token 403 AS_OF_TOKEN_NOT_SERVED through a stub
// broker with DPoP, whole-list continued walks under concurrent HTTP writers (plain,
// route_status=unknown, pinned=true, ancestor=, key= with next_number, and a read-only personal
// token) beside an offset negative control, every row of plan section 13's refusal table including
// the 1 s sweep's deletion of expired rows (row 7 and row 9 held FOR KEY SHARE), access loss
// between pages, the changed_after rel="next" cursor link, and beside DISPATCH_BASE_SERVER the
// base build's refusal of continuation=true. When ISSUE_CONTINUATION_CAPTURE_DIR is set, it also
// captures the load client and judge fixtures there.
//
// Base verdict: fails at the base commit (continuation=true and page_token are each 400
// QUERY_KEY_UNKNOWN on both /api/v2 issue-list routes).
func TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	captureDir := os.Getenv(issueContinuationCaptureDirEnv)
	baseServer := os.Getenv(filtersBaseServerEnv)
	if baseServer != "" {
		// The base's process starts while this tree's still serves.
		dispatchSlots.reserve(t, 2)
	}
	if captureDir != "" {
		if err := os.MkdirAll(captureDir, 0o755); err != nil {
			t.Fatalf("create %s: %v", captureDir, err)
		}
	}
	captureFile := func(t *testing.T, name string, data []byte) {
		t.Helper()
		if captureDir == "" {
			return
		}
		if err := os.WriteFile(filepath.Join(captureDir, name), data, 0o644); err != nil {
			t.Fatalf("write fixture %s to %s: %v", name, captureDir, err)
		}
	}
	captureResponse := func(t *testing.T, stem string, answer httpAnswer) {
		t.Helper()
		captureFile(t, stem+".json", answer.body)
		encodedHeaders, err := json.MarshalIndent(answer.header, "", "  ")
		if err != nil {
			t.Fatalf("encode headers for %s: %v", stem, err)
		}
		captureFile(t, stem+".headers.json", append(encodedHeaders, '\n'))
	}

	headCommit := continuationHeadCommit(t)
	headBinary := cmdtest.BuildStamped(t, "envoy-dispatch", headCommit)

	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	changedRows := arrangeChangedAfterPages(t, database)
	horizon := changedRows.ids[changedRows.padding[len(changedRows.padding)-1]]
	walkSeed := arrangeWalkProject(t, database, corpus.Owner, corpus.Member)

	owner, member, outsider := corpus.Owner, corpus.Member, corpus.Outsider
	broker := ciphertokentest.NewStubBroker(t)
	accountTokenFile := writeFile(t, "account-token", "dispatch-account-token\n")
	cutCaller := ciphertokentest.NewCaller(t)
	const cutTokenValue = "continuation-built-server-cut-token"
	cutAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	cutIntrospection := ciphertokentest.NarrowedAnswers(t, cutCaller.JKT(), "continuation-cut-session", time.Now().Add(time.Hour).Unix())["machine-login-with-a-cut"]
	if cutIntrospection.AsOf == "" {
		t.Fatal("the golden machine-login-with-a-cut answer names no cut")
	}
	cutIntrospection.AsOf = cutAt.Format(time.RFC3339)
	cutIntrospection.Person = member
	broker.Says(cutTokenValue, cutIntrospection)

	// Hold the announcer's advisory lock before starting envoy-dispatch so its first passes announce
	// nothing and /healthz reports fleet_commit: null (captured as healthz-head-unannounced.json).
	announceHoldTx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin announcer lock transaction: %v", err)
	}
	defer func() { _ = announceHoldTx.Rollback(context.Background()) }()
	if _, err := announceHoldTx.Exec(ctx, `select pg_advisory_xact_lock($1)`, continuationAnnounceLock); err != nil {
		t.Fatalf("hold announcer lock: %v", err)
	}

	const continuationServerOrigin = "https://dispatch.example.test"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: headBinary,
		Env: map[string]string{
			"DISPATCH_SERVER_URL":                       continuationServerOrigin,
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":  "1s",
			"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": accountTokenFile,
		},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})
	process.waitHealthy(t)

	// Read /healthz while the announcer's lock is held: commit is stamped, fleet_commit is null.
	unannounced, unannouncedRaw := readBuiltHealthz(t, process)
	if unannounced.Commit == nil || *unannounced.Commit != headCommit {
		t.Fatalf("unannounced /healthz commit = %v, want %s (%s)", unannounced.Commit, headCommit, unannouncedRaw)
	}
	if unannounced.FleetCommit != nil {
		t.Fatalf("unannounced /healthz fleet_commit = %v, want null while announceLock is held (%s)", *unannounced.FleetCommit, unannouncedRaw)
	}
	captureFile(t, "healthz-head-unannounced.json", unannouncedRaw)

	// Release the announcer's lock and wait until /healthz reports fleet_commit == headCommit.
	if err := announceHoldTx.Rollback(ctx); err != nil {
		t.Fatalf("release announcer lock: %v", err)
	}
	announcedRaw := testwait.Until(t, "/healthz fleet_commit to name the stamped commit", func() (string, bool) {
		health, raw := readBuiltHealthz(t, process)
		if health.Commit != nil && *health.Commit == headCommit && health.FleetCommit != nil && *health.FleetCommit == headCommit {
			return string(raw), true
		}
		return string(raw), false
	})
	captureFile(t, "healthz-head.json", []byte(announcedRaw))

	sendAs := func(t *testing.T, login, method, path, body string) httpAnswer {
		t.Helper()
		return process.send(t, method, path, body, asUser(login))
	}
	sendWithUA := func(t *testing.T, login, userAgent, path string) httpAnswer {
		t.Helper()
		header := asUser(login)
		header.Set("User-Agent", userAgent)
		return process.send(t, http.MethodGet, path, "", header)
	}
	sendBroker := func(t *testing.T, path string) httpAnswer {
		t.Helper()
		signed := cutCaller.Signed(t, http.MethodGet, continuationServerOrigin+path, cutTokenValue)
		header := http.Header{
			"Authorization": {signed.Header.Get("Authorization")},
			"Dpop":          {signed.Header.Get("DPoP")},
		}
		return process.send(t, http.MethodGet, path, "", header)
	}
	walkRoutes := []struct {
		name  string
		path  string
		query url.Values
	}{
		{"GET /api/v2/issues", "/api/v2/issues", url.Values{"project": {walkSeed.project}}},
		{"GET /api/v2/projects/{key}/issues", "/api/v2/projects/" + walkSeed.project + "/issues", url.Values{}},
	}

	t.Run("without continuation=true both routes send no rel=next and write no row", func(t *testing.T) {
		for _, route := range walkRoutes {
			for _, extra := range []string{"", "&continuation=false"} {
				q := url.Values{}
				for k, v := range route.query {
					q[k] = slices.Clone(v)
				}
				q.Set("limit", "10")
				target := route.path + "?" + q.Encode() + extra
				answer := sendAs(t, member, http.MethodGet, target, "")
				page := decodeBuiltContinuationPage(t, target, answer)
				if len(page.Items) != 10 || page.Total == nil || *page.Total != len(walkSeed.all) {
					t.Fatalf("%s: %d items, total=%v, want 10 of %d", target, len(page.Items), page.Total, len(walkSeed.all))
				}
				if links := continuationNextLinks(answer.header); len(links) != 0 {
					t.Fatalf("%s carried rel=\"next\" %q, want none", target, links)
				}
			}
		}
		conts, keys := continuationTablesCounts(t, database)
		if conts != 0 || keys != 0 {
			t.Fatalf("without continuation=true: continuation tables hold %d rows and %d key rows, want 0 and 0", conts, keys)
		}
	})

	t.Run("a list that fits one page with continuation=true sends no rel=next and writes no row", func(t *testing.T) {
		for _, route := range walkRoutes {
			q := url.Values{}
			for k, v := range route.query {
				q[k] = slices.Clone(v)
			}
			q.Set("limit", "25")
			q.Set("continuation", "true")
			q["key"] = []string{walkSeed.all[0], walkSeed.all[1], walkSeed.all[2]}
			target := route.path + "?" + q.Encode()
			answer := sendAs(t, member, http.MethodGet, target, "")
			page := decodeBuiltContinuationPage(t, target, answer)
			if len(page.Items) != 3 || page.Total == nil || *page.Total != 3 {
				t.Fatalf("%s: %d items, total=%v, want 3 of 3", target, len(page.Items), page.Total)
			}
			if links := continuationNextLinks(answer.header); len(links) != 0 {
				t.Fatalf("%s carried rel=\"next\" %q, want none", target, links)
			}
		}
		conts, keys := continuationTablesCounts(t, database)
		if conts != 0 || keys != 0 {
			t.Fatalf("single-page continuation=true: continuation tables hold %d rows and %d key rows, want 0 and 0", conts, keys)
		}
	})

	t.Run("a cut token is refused 403 AS_OF_TOKEN_NOT_SERVED on first and later pages of both routes", func(t *testing.T) {
		// Control: the built server accepts the broker-backed cut token on /api/v1/whoami and names
		// its cut, so a 403 below proves the cut refusal rather than an auth failure.
		whoami := sendBroker(t, "/api/v1/whoami")
		if whoami.status != http.StatusOK || !strings.Contains(string(whoami.body), cutAt.Format(time.RFC3339)) {
			t.Fatalf("cut token whoami control: %s, want 200 naming %s", whoami, cutAt.Format(time.RFC3339))
		}
		for _, route := range walkRoutes {
			q := url.Values{}
			for k, v := range route.query {
				q[k] = slices.Clone(v)
			}
			q.Set("limit", "10")
			q.Set("continuation", "true")
			firstPath := route.path + "?" + q.Encode()

			before := continuationTablesDigest(t, database)
			firstRefused := sendBroker(t, firstPath)
			if firstRefused.status != http.StatusForbidden || firstRefused.code() != apicode.AsOfTokenNotServed.Name() {
				t.Fatalf("cut token on %s: %s, want 403 %s", firstPath, firstRefused, apicode.AsOfTokenNotServed.Name())
			}
			if after := continuationTablesDigest(t, database); after != before {
				t.Fatalf("cut token on %s wrote to the continuation tables", firstPath)
			}

			// Create a live continuation as member, then present its Link target with the cut token.
			liveFirst := sendAs(t, member, http.MethodGet, firstPath, "")
			decodeBuiltContinuationPage(t, "live first page for cut check", liveFirst)
			laterTarget, _ := continuationNextTarget(t, "live first page for cut check", liveFirst)

			beforeLater := continuationTablesDigest(t, database)
			laterRefused := sendBroker(t, laterTarget)
			if laterRefused.status != http.StatusForbidden || laterRefused.code() != apicode.AsOfTokenNotServed.Name() {
				t.Fatalf("cut token on %s: %s, want 403 %s", laterTarget, laterRefused, apicode.AsOfTokenNotServed.Name())
			}
			if afterLater := continuationTablesDigest(t, database); afterLater != beforeLater {
				t.Fatalf("cut token on %s wrote to the continuation tables", laterTarget)
			}
		}
	})

	// Capture a clean 3-page walk (first page, later page, last page) and one 400 on WALK before
	// the writer walks mutate WALK's counts; the 410 fixture is captured in row 7 below, and all
	// five access-log lines are written together once every captured request has logged.
	capturedUAs := []string{
		"continuation-capture/first",
		"continuation-capture/later",
		"continuation-capture/last",
		"continuation-capture/400",
		"continuation-capture/410",
	}
	t.Run("capture first, later, last pages and one 400", func(t *testing.T) {
		first := sendWithUA(t, member, capturedUAs[0], "/api/v2/issues?project="+walkSeed.project+"&limit=50&continuation=true")
		p1 := decodeBuiltContinuationPage(t, "capture first page", first)
		if len(p1.Items) != 50 || p1.Total == nil || *p1.Total != len(walkSeed.all) {
			t.Fatalf("capture first page: %d items of %v", len(p1.Items), p1.Total)
		}
		secondTarget, _ := continuationNextTarget(t, "capture first page", first)
		captureResponse(t, "first-page", first)

		second := sendWithUA(t, member, capturedUAs[1], secondTarget)
		p2 := decodeBuiltContinuationPage(t, "capture later page", second)
		if len(p2.Items) != 50 || p2.Offset != 50 {
			t.Fatalf("capture later page: %d items at offset %d", len(p2.Items), p2.Offset)
		}
		thirdTarget, _ := continuationNextTarget(t, "capture later page", second)
		captureResponse(t, "later-page", second)

		third := sendWithUA(t, member, capturedUAs[2], thirdTarget)
		p3 := decodeBuiltContinuationPage(t, "capture last page", third)
		if len(p3.Items) != len(walkSeed.all)-100 || p3.Offset != 100 {
			t.Fatalf("capture last page: %d items at offset %d", len(p3.Items), p3.Offset)
		}
		if links := continuationNextLinks(third.header); len(links) != 0 {
			t.Fatalf("capture last page carried rel=\"next\" %q, want none", links)
		}
		captureResponse(t, "last-page", third)

		bad400 := sendWithUA(t, member, capturedUAs[3], "/api/v2/issues?project="+walkSeed.project+"&limit=50&page_token=not-a-valid-token")
		if bad400.status != http.StatusBadRequest || bad400.code() != apicode.PageTokenInvalid.Name() {
			t.Fatalf("capture 400: %s, want 400 %s", bad400, apicode.PageTokenInvalid.Name())
		}
		captureResponse(t, "refused-400", bad400)
	})

	// Check the changed_after rel="next" cursor link before the WALK writer walks append new
	// events past arrangeChangedAfterPages's horizon.
	t.Run("changed_after link on both routes", func(t *testing.T) {
		readUntil := func(t *testing.T, target string, want func(builtContinuationPage) bool) (httpAnswer, builtContinuationPage) {
			t.Helper()
			var last httpAnswer
			testwait.Until(t, "changed_after page "+target, func() (string, bool) {
				last = sendAs(t, owner, http.MethodGet, target, "")
				if last.status != http.StatusOK {
					return last.String(), false
				}
				page := decodeBuiltContinuationPage(t, target, last)
				return string(last.body), want(page)
			})
			return last, decodeBuiltContinuationPage(t, target, last)
		}

		// Incomplete page -> examined-none -> final-with-item following Link rel="next" on /api/v2/issues.
		start := "/api/v2/issues?status=todo&limit=50&changed_after=" + strconv.FormatInt(changedRows.cursor, 10)
		ans1, p1 := readUntil(t, start, func(p builtContinuationPage) bool {
			return p.Total == nil && p.ChangedThrough != nil && p.ChangedComplete != nil && !*p.ChangedComplete &&
				slices.Equal(p.keys(), []string{changedRows.first}) && *p.ChangedThrough == changedRows.ids[changedRows.padding[998]]
		})
		next1 := continuationNextCursorTarget(t, "changed_after page 1", ans1)
		parsed1, err := url.Parse(next1)
		if err != nil {
			t.Fatalf("parse %q: %v", next1, err)
		}
		if parsed1.Query().Get("changed_after") != strconv.FormatInt(*p1.ChangedThrough, 10) || parsed1.Query().Has("page_token") || parsed1.Query().Get("status") != "todo" {
			t.Fatalf("changed_after Link target %q does not advance changed_after to %d without page_token", next1, *p1.ChangedThrough)
		}

		ans2, p2 := readUntil(t, next1, func(p builtContinuationPage) bool {
			return p.Total == nil && p.ChangedThrough != nil && p.ChangedComplete != nil && !*p.ChangedComplete &&
				len(p.Items) == 0 && *p.ChangedThrough == changedRows.ids[changedRows.padding[1998]]
		})
		next2 := continuationNextCursorTarget(t, "changed_after page 2", ans2)
		if !strings.Contains(next2, "changed_after="+strconv.FormatInt(*p2.ChangedThrough, 10)) {
			t.Fatalf("changed_after Link target %q does not name changed_through %d", next2, *p2.ChangedThrough)
		}

		ans3, _ := readUntil(t, next2, func(p builtContinuationPage) bool {
			return p.Total == nil && p.ChangedThrough != nil && p.ChangedComplete != nil && *p.ChangedComplete &&
				slices.Equal(p.keys(), []string{changedRows.second}) && *p.ChangedThrough == horizon
		})
		if links := continuationNextLinks(ans3.header); len(links) != 0 {
			t.Fatalf("complete changed_after page carried rel=\"next\" %q, want none", links)
		}

		// Project route: incomplete page carries rel="next" naming its changed_through, complete empty carries none.
		projIncomplete := "/api/v2/projects/" + corpus.PublicProject + "/issues?limit=50&changed_after=0"
		projAns, projPage := readUntil(t, projIncomplete, func(p builtContinuationPage) bool {
			return len(p.Items) == 50 && p.ChangedThrough != nil && p.ChangedComplete != nil && !*p.ChangedComplete
		})
		projNext := continuationNextCursorTarget(t, "project route changed_after incomplete", projAns)
		if !strings.Contains(projNext, "changed_after="+strconv.FormatInt(*projPage.ChangedThrough, 10)) || strings.Contains(projNext, "page_token=") {
			t.Fatalf("project route changed_after Link target %q does not advance to %d without page_token", projNext, *projPage.ChangedThrough)
		}

		projEmpty := "/api/v2/projects/" + corpus.PublicProject + "/issues?status=todo&limit=50&changed_after=" + strconv.FormatInt(changedRows.ids[changedRows.second], 10)
		projDoneAns, _ := readUntil(t, projEmpty, func(p builtContinuationPage) bool {
			return len(p.Items) == 0 && p.ChangedThrough != nil && p.ChangedComplete != nil && *p.ChangedComplete && *p.ChangedThrough == horizon
		})
		if links := continuationNextLinks(projDoneAns.header); len(links) != 0 {
			t.Fatalf("complete empty project changed_after page carried rel=\"next\" %q, want none", links)
		}
	})

	// Mint a read-only personal token for member (scopes: read and person) as twobuild_read_token_test.go does.
	var mintedReadOnly struct {
		Token string `json:"token"`
	}
	mintResp := sendAs(t, member, http.MethodPost, "/api/v1/me/agent-tokens",
		`{"name":"continuation-built-reader","scopes":["`+model.ScopeRead+`","`+model.ScopePerson+`"]}`)
	if mintResp.status != http.StatusCreated || json.Unmarshal(mintResp.body, &mintedReadOnly) != nil || mintedReadOnly.Token == "" {
		t.Fatalf("mint read-only personal token: %s", mintResp)
	}
	readOnlyHeader := http.Header{"Authorization": {"Bearer " + mintedReadOnly.Token}}
	roWhoami := process.send(t, http.MethodGet, "/api/v1/whoami", "", readOnlyHeader)
	if roWhoami.status != http.StatusOK || !strings.Contains(string(roWhoami.body), `"`+model.ScopeRead+`"`) {
		t.Fatalf("read-only personal token whoami: %s, want 200 naming %s", roWhoami, model.ScopeRead)
	}

	// walkWriter makes concurrent HTTP mutations between pages of a walk on WALK: a status change
	// and a rank move that each pull an unread issue into the pages already read, a create, a
	// close, and under route_status or pinned an unroute or unpin.
	type walkWriterState struct {
		filters     url.Values
		listTarget  string
		wantCreated string
		kept        []builtContinuationItem
		sendRead    func(t *testing.T, target string) httpAnswer
		statusMoved string
		rankMoved   string
		created     string
		closed      string
		aside       string
	}
	needsAside := func(w *walkWriterState) bool {
		return w.filters.Has("route_status") || w.filters.Has("pinned")
	}
	writerDone := func(w *walkWriterState) bool {
		return w.statusMoved != "" && w.rankMoved != "" && w.created != "" && w.closed != "" && (w.aside != "" || !needsAside(w))
	}
	creates := 0
	mutateBetweenPages := func(t *testing.T, w *walkWriterState, readCount int) {
		t.Helper()
		unread := w.kept[min(readCount, len(w.kept)):]
		taken := func(key string) bool {
			return key == w.statusMoved || key == w.rankMoved || key == w.closed || key == w.aside || key == walkSeed.root
		}
		standingKeys := func() []string {
			whole := decodeBuiltContinuationPage(t, "standing list", w.sendRead(t, continuationTargetWith(t, w.listTarget, "limit", "250")))
			return whole.keys()
		}
		standingPage := func() builtContinuationPage {
			return decodeBuiltContinuationPage(t, "standing list", w.sendRead(t, continuationTargetWith(t, w.listTarget, "limit", "250")))
		}
		assertNowInReadPages := func(what, key string) {
			if place := slices.Index(standingKeys(), key); place < 0 || place >= readCount {
				t.Fatalf("%s: %s now stands at place %d, want one of the %d places already read", what, key, place, readCount)
			}
		}

		// 1. Status change: move an unread non-triage issue to triage (sorts first in
		//    IssueStatuses) once fewer than readCount issues stand in triage, pulling it across
		//    the boundary into the pages already read.
		if w.statusMoved == "" {
			cur := standingPage()
			triageCount := 0
			for _, item := range cur.Items {
				if item.Status == model.IssueStatusTriage {
					triageCount++
				}
			}
			if triageCount < readCount {
				for i := len(unread) - 1; i >= 0; i-- {
					cand := unread[i]
					if taken(cand.Key) || cand.Status == model.IssueStatusTriage || cand.Status == "done" {
						continue
					}
					ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+cand.Key, `{"status":"triage"}`)
					if ans.status != http.StatusOK {
						t.Fatalf("status move %s: %s", cand.Key, ans)
					}
					w.statusMoved = cand.Key
					assertNowInReadPages("status move", cand.Key)
					break
				}
			}
		}

		// 2. Rank move: pick an unread issue whose current status matches an issue currently inside
		//    the first readCount places, and move its rank before that issue over HTTP.
		if w.rankMoved == "" {
			cur := standingPage()
			readBoundary := min(readCount, len(cur.Items))
			firstByStatus := map[string]string{}
			for _, item := range cur.Items[:readBoundary] {
				if _, ok := firstByStatus[item.Status]; !ok {
					firstByStatus[item.Status] = item.Key
				}
			}
			for i := len(unread) - 1; i >= 0; i-- {
				cand := unread[i]
				if taken(cand.Key) || cand.Status == "done" {
					continue
				}
				beforeKey, ok := firstByStatus[cand.Status]
				if !ok || beforeKey == cand.Key {
					continue
				}
				body, _ := json.Marshal(map[string]any{"rank": map[string]string{"before": beforeKey}})
				ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+cand.Key, string(body))
				if ans.status != http.StatusOK {
					t.Fatalf("rank move %s before %s: %s", cand.Key, beforeKey, ans)
				}
				w.rankMoved = cand.Key
				assertNowInReadPages("rank move", cand.Key)
				break
			}
		}

		// 3. Create an issue of the list over HTTP (matching the list's filters).
		if w.created == "" {
			creates++
			payload := map[string]any{
				"project": walkSeed.project,
				"title":   fmt.Sprintf("Walk writer created issue %d", creates),
				"status":  "todo",
				"force":   true,
			}
			if w.filters.Has("ancestor") {
				payload["parent"] = walkSeed.root
			}
			raw, _ := json.Marshal(payload)
			ans := sendAs(t, owner, http.MethodPost, "/api/v1/issues", string(raw))
			if ans.status != http.StatusCreated {
				t.Fatalf("writer create: %s", ans)
			}
			var created struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(ans.body, &created); err != nil || created.Key == "" {
				t.Fatalf("decode writer create %s: %v", ans.body, err)
			}
			w.created = created.Key
			if w.wantCreated != "" && w.created != w.wantCreated {
				t.Fatalf("writer create answered %s, want %s (projects.next_number before the walk)", w.created, w.wantCreated)
			}
			if w.filters.Has("route_status") {
				patch := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+w.created, `{"route":"role:walk-unknown"}`)
				if patch.status != http.StatusOK {
					t.Fatalf("route created issue %s: %s", w.created, patch)
				}
			}
			if w.filters.Has("pinned") {
				pin := sendAs(t, member, http.MethodPut, "/api/v1/me/issues/"+w.created+"/state", `{"pinned":true}`)
				if pin.status != http.StatusOK {
					t.Fatalf("pin created issue %s: %s", w.created, pin)
				}
			}
		}

		// 4. Close an unread open issue over HTTP.
		if w.closed == "" {
			for i := len(unread) - 1; i >= 0; i-- {
				cand := unread[i]
				if taken(cand.Key) || cand.Status == "done" {
					continue
				}
				ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+cand.Key, `{"status":"done"}`)
				if ans.status != http.StatusOK {
					t.Fatalf("close %s: %s", cand.Key, ans)
				}
				w.closed = cand.Key
				break
			}
		}

		// 5. Under route_status or pinned, unroute or unpin an unread issue over HTTP so the walk
		//    proves kept membership stays frozen while the issue's current state is served.
		if needsAside(w) && w.aside == "" {
			for i := len(unread) - 1; i >= 0; i-- {
				cand := unread[i]
				if taken(cand.Key) || cand.Status == "done" {
					continue
				}
				if w.filters.Has("route_status") {
					ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+cand.Key, `{"route":""}`)
					if ans.status != http.StatusOK {
						t.Fatalf("clear route on %s: %s", cand.Key, ans)
					}
				} else {
					ans := sendAs(t, member, http.MethodPut, "/api/v1/me/issues/"+cand.Key+"/state", `{"pinned":false}`)
					if ans.status != http.StatusOK {
						t.Fatalf("unpin %s: %s", cand.Key, ans)
					}
				}
				w.aside = cand.Key
				break
			}
		}
	}

	readAsMember := func(t *testing.T, target string) httpAnswer {
		t.Helper()
		return sendAs(t, member, http.MethodGet, target, "")
	}
	readAsReadOnlyToken := func(t *testing.T, target string) httpAnswer {
		t.Helper()
		return process.send(t, http.MethodGet, target, "", readOnlyHeader)
	}

	walkCases := []struct {
		name    string
		filters url.Values
		limit   int
		keyWalk bool
		send    func(t *testing.T, target string) httpAnswer
	}{
		{"plain", url.Values{}, 25, false, readAsMember},
		{"route_status=unknown", url.Values{"route_status": {model.RouteUnknown}}, 4, false, readAsMember},
		{"pinned=true", url.Values{"pinned": {"true"}}, 4, false, readAsMember},
		{"ancestor=", url.Values{"ancestor": {walkSeed.root}}, 4, false, readAsMember},
		{"key=", url.Values{}, 4, true, readAsMember},
		{"read-only personal token", url.Values{}, 25, false, readAsReadOnlyToken},
	}

	for _, wc := range walkCases {
		for _, route := range walkRoutes {
			t.Run("walk "+wc.name+" on "+route.name, func(t *testing.T) {
				q := url.Values{}
				for k, v := range route.query {
					q[k] = slices.Clone(v)
				}
				for k, v := range wc.filters {
					q[k] = slices.Clone(v)
				}
				wantCreated := ""
				if wc.keyWalk {
					var nextNum int
					if err := database.Pool.QueryRow(ctx, `select next_number from projects where key = $1`, walkSeed.project).Scan(&nextNum); err != nil {
						t.Fatalf("read %s next_number: %v", walkSeed.project, err)
					}
					wantCreated = fmt.Sprintf("%s-%d", walkSeed.project, nextNum)
					keys := slices.Clone(walkSeed.all[:99])
					keys = append(keys, wantCreated)
					q["key"] = keys
				}

				listTarget := route.path + "?" + q.Encode()
				whole := decodeBuiltContinuationPage(t, "whole "+wc.name, wc.send(t, continuationTargetWith(t, listTarget, "limit", "250")))
				kept := whole.keys()
				if whole.Total == nil || *whole.Total != len(kept) {
					t.Fatalf("whole %s: %d items, total=%v (must fit one limit=250 read)", wc.name, len(kept), whole.Total)
				}
				if len(kept) <= 3*wc.limit {
					t.Fatalf("whole %s: %d items, want more than 3 pages at limit=%d", wc.name, len(kept), wc.limit)
				}

				firstTarget := continuationTargetWith(t, continuationTargetWith(t, listTarget, "limit", strconv.Itoa(wc.limit)), "continuation", "true")
				writer := &walkWriterState{
					filters:     q,
					listTarget:  listTarget,
					wantCreated: wantCreated,
					kept:        whole.Items,
					sendRead:    wc.send,
				}
				var gotItems []builtContinuationItem
				pages := 0
				target := firstTarget
				for {
					ans := wc.send(t, target)
					page := decodeBuiltContinuationPage(t, fmt.Sprintf("page %d of %s", pages+1, wc.name), ans)
					if page.Total == nil || *page.Total != len(kept) {
						t.Fatalf("page %d: total=%v, want %d", pages+1, page.Total, len(kept))
					}
					if page.Offset != len(gotItems) {
						t.Fatalf("page %d: offset=%d, want %d", pages+1, page.Offset, len(gotItems))
					}
					gotItems = append(gotItems, page.Items...)
					pages++
					nextLinks := continuationNextLinks(ans.header)
					if len(nextLinks) == 0 {
						break
					}
					nextTarget, _ := continuationNextTarget(t, fmt.Sprintf("page %d of %s", pages, wc.name), ans)
					if !writerDone(writer) {
						mutateBetweenPages(t, writer, len(gotItems))
					}
					target = nextTarget
				}
				if !writerDone(writer) {
					t.Fatalf("walk %s ended after %d pages before every writer change ran: status=%q rank=%q created=%q closed=%q aside=%q",
						wc.name, pages, writer.statusMoved, writer.rankMoved, writer.created, writer.closed, writer.aside)
				}
				if pages <= 3 {
					t.Fatalf("walk %s took %d pages, want more than 3", wc.name, pages)
				}
				gotKeys := make([]string, len(gotItems))
				for i, item := range gotItems {
					gotKeys[i] = item.Key
				}
				if !slices.Equal(gotKeys, kept) {
					t.Fatalf("walk %s keys differ from recorded whole list:\ngot:  %v\nwant: %v", wc.name, gotKeys, kept)
				}
				if slices.Contains(gotKeys, writer.created) {
					t.Fatalf("walk %s answered %s, which was created after its first page", wc.name, writer.created)
				}
				if place := slices.Index(gotKeys, writer.closed); place < 0 || gotItems[place].Status != "done" {
					t.Fatalf("walk %s: closed issue %s at place %d has status %q, want done", wc.name, writer.closed, place, gotItems[place].Status)
				}
				if q.Has("route_status") {
					place := slices.Index(gotKeys, writer.aside)
					if place < 0 || gotItems[place].RouteStatus != nil {
						t.Fatalf("walk %s: unrouted issue %s at place %d has route_status %v, want nil", wc.name, writer.aside, place, gotItems[place].RouteStatus)
					}
				}
				if q.Has("pinned") && !slices.Contains(gotKeys, writer.aside) {
					t.Fatalf("walk %s: unpinned issue %s missing from kept walk", wc.name, writer.aside)
				}
				t.Logf("walk %s on %s: %d keys in %d pages once in order (moved %s, %s; created %s; closed %s)",
					wc.name, route.name, len(gotKeys), pages, writer.statusMoved, writer.rankMoved, writer.created, writer.closed)
			})
		}
	}

	t.Run("negative control: offset paging with the same writer repeats or skips a key", func(t *testing.T) {
		const limit = 25
		listTarget := "/api/v2/issues?project=" + walkSeed.project
		whole := decodeBuiltContinuationPage(t, "whole before offset walk", readAsMember(t, continuationTargetWith(t, listTarget, "limit", "250")))
		kept := whole.keys()
		writer := &walkWriterState{
			filters:    url.Values{"project": {walkSeed.project}},
			listTarget: listTarget,
			kept:       whole.Items,
			sendRead:   readAsMember,
		}
		var got []string
		for offset := 0; ; offset += limit {
			ans := readAsMember(t, fmt.Sprintf("%s&limit=%d&offset=%d", listTarget, limit, offset))
			page := decodeBuiltContinuationPage(t, fmt.Sprintf("offset %d", offset), ans)
			got = append(got, page.keys()...)
			if len(page.Items) < limit {
				break
			}
			if !writerDone(writer) {
				mutateBetweenPages(t, writer, len(got))
			}
		}
		if !writerDone(writer) {
			t.Fatalf("offset walk ended before every writer change ran: status=%q rank=%q created=%q closed=%q",
				writer.statusMoved, writer.rankMoved, writer.created, writer.closed)
		}
		seen := map[string]int{}
		for _, k := range got {
			seen[k]++
		}
		var repeated, skipped []string
		for k, count := range seen {
			if count > 1 {
				repeated = append(repeated, k)
			}
		}
		for _, k := range kept {
			if seen[k] == 0 {
				skipped = append(skipped, k)
			}
		}
		if len(repeated) == 0 && len(skipped) == 0 {
			t.Fatalf("offset paging with concurrent writer neither repeated nor skipped any of %d keys", len(kept))
		}
		t.Logf("offset negative control: repeated=%v skipped=%v", repeated, skipped)
	})

	// Section 13 decision table (every row 1 through 18 on the built server).
	t.Run("section 13 decision table on the built server", func(t *testing.T) {
		issuesPath := "/api/v2/issues"
		paPath := "/api/v2/projects/" + corpus.PublicProject + "/issues"
		pbPath := "/api/v2/projects/" + corpus.PrivateProject + "/issues"
		routes := []struct{ name, path string }{
			{"GET /api/v2/issues", issuesPath},
			{"GET /api/v2/projects/{key}/issues", paPath},
		}
		type continued struct {
			target string
			token  continuation.Token
			total  int
		}
		firstPage := func(t *testing.T, login, path, query string) continued {
			t.Helper()
			ans := sendAs(t, login, http.MethodGet, path+"?"+query+"&continuation=true", "")
			page := decodeBuiltContinuationPage(t, "first page "+path+"?"+query, ans)
			target, token := continuationNextTarget(t, "first page "+path+"?"+query, ans)
			return continued{target: target, token: token, total: *page.Total}
		}
		requireRefusal := func(t *testing.T, row int, label, login, target string, wantStatus int, wantCode apicode.Code) httpAnswer {
			t.Helper()
			before := continuationTablesDigest(t, database)
			ans := sendAs(t, login, http.MethodGet, target, "")
			if ans.status != wantStatus || ans.code() != wantCode.Name() {
				t.Fatalf("row %d (%s): GET %s as %s answered %s, want %d %s", row, label, target, login, ans, wantStatus, wantCode.Name())
			}
			if links := continuationNextLinks(ans.header); len(links) != 0 {
				t.Fatalf("row %d (%s): refusal carried rel=\"next\" %q", row, label, links)
			}
			if after := continuationTablesDigest(t, database); after != before {
				t.Fatalf("row %d (%s): refusal wrote to continuation tables", row, label)
			}
			return ans
		}
		expireStored := func(t *testing.T, id uuid.UUID) {
			t.Helper()
			tag, err := database.Pool.Exec(ctx, `
				update issue_continuations
				set created_at = created_at - interval '1 hour', expires_at = created_at - interval '45 minutes'
				where id = $1::uuid
			`, id.String())
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("expire continuation %s: %v (%d rows)", id, err, tag.RowsAffected())
			}
		}
		waitSwept := func(t *testing.T, id uuid.UUID) {
			t.Helper()
			testwait.Until(t, "1s maintenance sweep to delete "+id.String(), func() (string, bool) {
				var rows, keyRows int
				if err := database.Pool.QueryRow(ctx, `
					select (select count(*) from issue_continuations where id = $1::uuid),
					       (select count(*) from issue_continuation_keys where continuation_id = $1::uuid)
				`, id.String()).Scan(&rows, &keyRows); err != nil {
					return err.Error(), false
				}
				return fmt.Sprintf("rows=%d keyRows=%d", rows, keyRows), rows == 0 && keyRows == 0
			})
		}

		lists := map[string]continued{}
		for _, route := range routes {
			lists[route.path] = firstPage(t, member, route.path, "limit=40")
		}

		// Row 1: malformed value beside page_token or continuation=true, and on hidden private project.
		for _, route := range routes {
			requireRefusal(t, 1, "offset=x beside page_token on "+route.name, member,
				route.path+"?offset=x&page_token="+lists[route.path].token.Encode(), http.StatusBadRequest, apicode.InvalidOffset)
			requireRefusal(t, 1, "offset=x beside continuation=true on "+route.name, member,
				route.path+"?continuation=true&offset=x", http.StatusBadRequest, apicode.InvalidOffset)
		}
		requireRefusal(t, 1, "offset=x beside page_token on hidden project", outsider,
			pbPath+"?offset=x&page_token="+lists[paPath].token.Encode(), http.StatusBadRequest, apicode.InvalidOffset)

		// Row 2: project route, project caller may not see, with/without token.
		for _, q := range []string{"page_token=" + lists[paPath].token.Encode(), "continuation=true&limit=5", "limit=5"} {
			requireRefusal(t, 2, "hidden project "+q, outsider, pbPath+"?"+q, http.StatusNotFound, apicode.ProjectNotFound)
		}

		// Row 3: changed_after with continuation=true, with page_token, with page_token and offset.
		for _, route := range routes {
			tok := lists[route.path].token.Encode()
			requireRefusal(t, 3, "changed_after+continuation=true on "+route.name, member, route.path+"?changed_after=0&continuation=true", http.StatusBadRequest, apicode.InvalidQuery)
			requireRefusal(t, 3, "changed_after+page_token on "+route.name, member, route.path+"?changed_after=0&page_token="+tok, http.StatusBadRequest, apicode.InvalidQuery)
			requireRefusal(t, 3, "changed_after+page_token+offset on "+route.name, member, route.path+"?changed_after=0&page_token="+tok+"&offset=0", http.StatusBadRequest, apicode.InvalidQuery)
		}

		// Row 4: changed_after with continuation=false answers 200 cursor page and writes no row.
		for _, route := range routes {
			before := continuationTablesDigest(t, database)
			target := route.path + "?changed_after=0&continuation=false&limit=5"
			testwait.Until(t, "row 4 cursor page on "+route.name, func() (string, bool) {
				ans := sendAs(t, member, http.MethodGet, target, "")
				if ans.status != http.StatusOK {
					return ans.String(), false
				}
				page := decodeBuiltContinuationPage(t, "row 4 on "+route.name, ans)
				return string(ans.body), page.Total == nil && page.ChangedThrough != nil && page.ChangedComplete != nil && len(page.Items) > 0
			})
			if after := continuationTablesDigest(t, database); after != before {
				t.Fatalf("row 4 on %s wrote to continuation tables", route.name)
			}
		}

		// Row 5: offset=0 beside page_token; offset=5 beside continuation=true; offset beside invalid token.
		for _, route := range routes {
			tok := lists[route.path].token.Encode()
			requireRefusal(t, 5, "offset=0+page_token on "+route.name, member, route.path+"?offset=0&page_token="+tok, http.StatusBadRequest, apicode.PageTokenOffset)
			requireRefusal(t, 5, "offset=5+continuation=true on "+route.name, member, route.path+"?continuation=true&offset=5", http.StatusBadRequest, apicode.PageTokenOffset)
			requireRefusal(t, 5, "offset=0+bad token on "+route.name, member, route.path+"?offset=0&page_token=not-a-token", http.StatusBadRequest, apicode.PageTokenOffset)
		}

		// Row 6: not base64url, 28 bytes, version byte 2.
		validEncoded := lists[issuesPath].token.Encode()
		rawBytes, err := base64.RawURLEncoding.DecodeString(validEncoded)
		if err != nil {
			t.Fatalf("decode valid token: %v", err)
		}
		versionTwo := slices.Clone(rawBytes)
		versionTwo[0] = 2
		for _, route := range routes {
			for _, bad := range []string{
				strings.Repeat("*", len(validEncoded)),
				base64.RawURLEncoding.EncodeToString(rawBytes[:28]),
				base64.RawURLEncoding.EncodeToString(versionTwo),
			} {
				requireRefusal(t, 6, "malformed token on "+route.name, member, route.path+"?limit=40&page_token="+bad, http.StatusBadRequest, apicode.PageTokenInvalid)
			}
		}

		// Row 7: forged past expiry against live row, then expire stored row, wait for the 1 s
		// sweep to delete the row and its key rows, and assert 410 again. Capture the first 410
		// with its User-Agent for the fixtures.
		captured410 := false
		for _, route := range routes {
			list := firstPage(t, member, route.path, "limit=40")
			forged := list.token
			forged.Expires = list.token.Expires.Add(-2 * continuation.Life)
			forgedTarget := continuationReplaceToken(t, list.target, list.token, forged)
			if !captured410 {
				before := continuationTablesDigest(t, database)
				ans := sendWithUA(t, member, capturedUAs[4], forgedTarget)
				if ans.status != http.StatusGone || ans.code() != apicode.PageTokenExpired.Name() {
					t.Fatalf("row 7 capture on %s: %s, want 410 %s", route.name, ans, apicode.PageTokenExpired.Name())
				}
				if after := continuationTablesDigest(t, database); after != before {
					t.Fatalf("row 7 capture on %s wrote to continuation tables", route.name)
				}
				captureResponse(t, "refused-410", ans)
				captured410 = true
			} else {
				requireRefusal(t, 7, "forged past expiry with live row on "+route.name, member, forgedTarget, http.StatusGone, apicode.PageTokenExpired)
			}
			expireStored(t, list.token.ID)
			waitSwept(t, list.token.ID)
			requireRefusal(t, 7, "forged past expiry after 1s sweep deleted row on "+route.name, member, forgedTarget, http.StatusGone, apicode.PageTokenExpired)
		}

		// Row 8: live expiry and id that names no row.
		for _, route := range routes {
			list := lists[route.path]
			ghost := continuation.Token{ID: uuid.New(), Place: list.token.Place, Expires: list.token.Expires}
			requireRefusal(t, 8, "unknown live id on "+route.name, member, continuationReplaceToken(t, list.target, list.token, ghost), http.StatusBadRequest, apicode.PageTokenInvalid)
		}

		// Row 9: hold the row FOR KEY SHARE on one connection while a second connection commits
		// the non-key update moving expires_at into the past so the 1 s sweep's DELETE waits
		// instead of turning the 410 into a 400; assert 410 with the first page's original token;
		// then release the lock and wait for the 1 s sweep to delete the row and its key rows.
		for _, route := range routes {
			list := firstPage(t, member, route.path, "limit=40")
			holdTx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("row 9 begin hold tx: %v", err)
			}
			var heldID string
			if err := holdTx.QueryRow(ctx, `select id::text from issue_continuations where id = $1::uuid for key share`, list.token.ID.String()).Scan(&heldID); err != nil {
				_ = holdTx.Rollback(ctx)
				t.Fatalf("row 9 lock FOR KEY SHARE: %v", err)
			}
			expireStored(t, list.token.ID)
			requireRefusal(t, 9, "stored expires_at passed while row held FOR KEY SHARE on "+route.name, member, list.target, http.StatusGone, apicode.PageTokenExpired)
			if err := holdTx.Rollback(ctx); err != nil {
				t.Fatalf("row 9 release FOR KEY SHARE: %v", err)
			}
			waitSwept(t, list.token.ID)
		}

		// Row 10: token whose expiry is not its row's expires_at.
		for _, route := range routes {
			list := lists[route.path]
			later := list.token
			later.Expires = list.token.Expires.Add(time.Minute)
			requireRefusal(t, 10, "mismatched future expiry on "+route.name, member, continuationReplaceToken(t, list.target, list.token, later), http.StatusBadRequest, apicode.PageTokenInvalid)
		}

		// Row 11: another route's token, another project path's token, another route's token from another caller.
		issuesTok, paTok := lists[issuesPath].token.Encode(), lists[paPath].token.Encode()
		requireRefusal(t, 11, "issues token on project route", member, paPath+"?limit=40&page_token="+issuesTok, http.StatusBadRequest, apicode.PageTokenInvalid)
		requireRefusal(t, 11, "project token on issues route", member, issuesPath+"?limit=40&page_token="+paTok, http.StatusBadRequest, apicode.PageTokenInvalid)
		requireRefusal(t, 11, "PA token on PB route", member, pbPath+"?limit=40&page_token="+paTok, http.StatusBadRequest, apicode.PageTokenInvalid)
		requireRefusal(t, 11, "issues token on project route from another caller", owner, paPath+"?limit=40&page_token="+issuesTok, http.StatusBadRequest, apicode.PageTokenInvalid)

		// Row 12: place 0, place equal to total, place above total.
		for _, route := range routes {
			list := lists[route.path]
			for _, place := range []uint32{0, uint32(list.total), uint32(list.total) + 1} {
				bad := list.token
				bad.Place = place
				requireRefusal(t, 12, fmt.Sprintf("place %d on %s", place, route.name), member,
					continuationReplaceToken(t, list.target, list.token, bad), http.StatusBadRequest, apicode.PageTokenInvalid)
			}
		}

		// Row 13: another owner's token, and with changed filters.
		for _, route := range routes {
			list := lists[route.path]
			requireRefusal(t, 13, "other owner on "+route.name, owner, list.target, http.StatusBadRequest, apicode.PageTokenCaller)
			requireRefusal(t, 13, "other owner with changed filter on "+route.name, owner, continuationTargetWith(t, list.target, "status", "todo"), http.StatusBadRequest, apicode.PageTokenCaller)
		}

		// Row 14: another filter value, moved alone added, repeated key values in another order.
		for _, route := range routes {
			tok := firstPage(t, member, route.path, "status=done&status=todo&limit=5").token.Encode()
			for _, q := range []string{"status=done&status=backlog", "status=done&status=todo&moved=true", "status=todo&status=done"} {
				requireRefusal(t, 14, q+" on "+route.name, member, route.path+"?"+q+"&limit=5&page_token="+tok, http.StatusBadRequest, apicode.PageTokenFilters)
			}
		}

		// Row 17: continuation=true beside page_token answers the same page without writing a row.
		for _, route := range routes {
			list := lists[route.path]
			before := continuationTablesDigest(t, database)
			with := sendAs(t, member, http.MethodGet, list.target+"&continuation=true", "")
			without := sendAs(t, member, http.MethodGet, list.target, "")
			withPage := decodeBuiltContinuationPage(t, "row 17 with", with)
			withoutPage := decodeBuiltContinuationPage(t, "row 17 without", without)
			if !slices.Equal(withPage.keys(), withoutPage.keys()) || *withPage.Total != *withoutPage.Total || withPage.Offset != withoutPage.Offset ||
				!slices.Equal(with.header.Values("Link"), without.header.Values("Link")) {
				t.Fatalf("row 17 on %s: with continuation=true differed from without", route.name)
			}
			if after := continuationTablesDigest(t, database); after != before {
				t.Fatalf("row 17 on %s wrote to continuation tables", route.name)
			}
		}

		// Rows 15, 16 and 18: access loss between pages. No HTTP route writes project visibility or
		// project_access yet, so this removes member from PB's access list through the server's own
		// access.RemovePrincipal writer in a transaction on database.Pool.
		pbList := firstPage(t, member, pbPath, "limit=5")
		allList := firstPage(t, member, issuesPath, "limit=3")
		secondAns := sendAs(t, member, http.MethodGet, allList.target, "")
		decodeBuiltContinuationPage(t, "row 15 second page before access loss", secondAns)
		thirdTarget, _ := continuationNextTarget(t, "row 15 second page before access loss", secondAns)

		// Find an unread page of allList that holds none of PB's issues.
		var keptKeys []string
		rows, err := database.Pool.Query(ctx, `select keys from issue_continuation_keys where continuation_id = $1::uuid order by chunk`, allList.token.ID.String())
		if err != nil {
			t.Fatalf("read kept keys for row 15: %v", err)
		}
		for rows.Next() {
			var chunk []string
			if err := rows.Scan(&chunk); err != nil {
				rows.Close()
				t.Fatalf("scan kept keys chunk: %v", err)
			}
			keptKeys = append(keptKeys, chunk...)
		}
		rows.Close()
		pbPrefix := corpus.PrivateProject + "-"
		elsewhere := -1
		for place := 6; place+3 <= len(keptKeys); place++ {
			if !slices.ContainsFunc(keptKeys[place:place+3], func(k string) bool { return strings.HasPrefix(k, pbPrefix) }) {
				elsewhere = place
				break
			}
		}
		if elsewhere < 0 {
			t.Fatalf("no unread 3-issue window of allList holds none of %s's issues", corpus.PrivateProject)
		}

		tag, err := database.Pool.Exec(ctx, `
			delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2
		`, corpus.PrivateProject, member)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove %s from %s access list: %v (%d rows)", member, corpus.PrivateProject, err, tag.RowsAffected())
		}

		// Row 15: next page, page with no PB issues, page already read, and next page again.
		requireRefusal(t, 15, "next page after access loss", member, thirdTarget, http.StatusGone, apicode.PageTokenExpired)
		elsewhereTok := continuation.Token{ID: allList.token.ID, Place: uint32(elsewhere), Expires: allList.token.Expires}
		requireRefusal(t, 15, "page holding no PB issues after access loss", member,
			continuationReplaceToken(t, allList.target, allList.token, elsewhereTok), http.StatusGone, apicode.PageTokenExpired)
		requireRefusal(t, 15, "already-read page after access loss", member, allList.target, http.StatusGone, apicode.PageTokenExpired)
		requireRefusal(t, 15, "next page again later after access loss", member, thirdTarget, http.StatusGone, apicode.PageTokenExpired)

		// Row 16: after 410, a new first page with continuation=true succeeds with a new continuation.
		for _, route := range routes {
			fresh := firstPage(t, member, route.path, "limit=3")
			if fresh.token.ID == allList.token.ID {
				t.Fatalf("row 16 on %s reused the 410 continuation id %s", route.name, fresh.token.ID)
			}
		}

		// Row 18: project route's token after losing that project answers 404 PROJECT_NOT_FOUND.
		requireRefusal(t, 18, "project route token after losing project", member, pbList.target, http.StatusNotFound, apicode.ProjectNotFound)
	})

	// Capture the access-log lines of the 5 captured requests (first, later, last, 400, 410) from
	// the built server's output and verify each carries continuation=first|later and no page_token
	// value.
	t.Run("capture access-log lines for first, later, last, 400 and 410", func(t *testing.T) {
		wantField := []string{
			"continuation=" + accesslog.ContinuationFirst,
			"continuation=" + accesslog.ContinuationLater,
			"continuation=" + accesslog.ContinuationLater,
			"continuation=" + accesslog.ContinuationLater,
			"continuation=" + accesslog.ContinuationLater,
		}
		var lines []string
		for i, ua := range capturedUAs {
			line := waitForBuiltAccessLine(t, process, ua)
			if !strings.Contains(line, wantField[i]) {
				t.Fatalf("access-log line for %s lacks %s:\n%s", ua, wantField[i], line)
			}
			if strings.Contains(line, "not-a-valid-token") {
				t.Fatalf("access-log line for %s leaked a page_token value:\n%s", ua, line)
			}
			lines = append(lines, line)
		}
		captureFile(t, "access-log.txt", []byte(strings.Join(lines, "\n")+"\n"))
	})

	t.Run("beside a base build the base refuses continuation=true and serves /healthz", func(t *testing.T) {
		if baseServer == "" {
			t.Logf("%s is unset: build envoy-dispatch at the base commit and name it there to read the base's refusal and /healthz", filtersBaseServerEnv)
			return
		}
		base := startDispatchProcessWith(t, storetest.Empty(t), dispatchOptions{Binary: baseServer})
		base.waitHealthy(t)

		baseHealth, baseHealthRaw := readBuiltHealthz(t, base)
		if baseHealth.Commit != nil && *baseHealth.Commit != "" {
			baseCommit := *baseHealth.Commit
			baseHealthRaw = []byte(testwait.Until(t, "base /healthz fleet_commit to name its stamped commit", func() (string, bool) {
				h, raw := readBuiltHealthz(t, base)
				if h.FleetCommit != nil && *h.FleetCommit == baseCommit {
					return string(raw), true
				}
				return string(raw), false
			}))
		}
		captureFile(t, "healthz-base.json", baseHealthRaw)

		refused := base.send(t, http.MethodGet, "/api/v2/issues?project="+corpus.PublicProject+"&limit=1&continuation=true", "", asUser(owner))
		var body struct {
			Code     string   `json:"code"`
			Key      string   `json:"key"`
			Declared []string `json:"declared"`
		}
		_ = json.Unmarshal(refused.body, &body)
		if refused.status != http.StatusBadRequest || body.Code != apicode.QueryKeyUnknown.Name() || body.Key != "continuation" || len(body.Declared) == 0 {
			t.Fatalf("base build answered continuation=true with %s, want 400 %s naming continuation with declared", refused, apicode.QueryKeyUnknown.Name())
		}
		captureFile(t, "base-refused-continuation.json", refused.body)
		t.Logf("the base build at %s refuses continuation=true with 400 %s (%d declared keys)", baseServer, body.Code, len(body.Declared))
	})
}
