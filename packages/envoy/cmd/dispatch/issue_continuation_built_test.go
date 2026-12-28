package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issueContinuationCaptureDirEnv = "ISSUE_CONTINUATION_CAPTURE_DIR"

func continuationNextLinks(header http.Header) []string {
	var found []string
	for _, value := range header.Values("Link") {
		if strings.Contains(value, `rel="next"`) {
			found = append(found, value)
		}
	}
	return found
}

func continuationNextTarget(t *testing.T, what string, answer httpAnswer) (string, continuation.Token) {
	t.Helper()
	target := continuationNextCursorTarget(t, what, answer)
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

func continuationReplaceToken(t *testing.T, target string, oldToken, newToken continuation.Token) string {
	t.Helper()
	oldPart := "page_token=" + oldToken.Encode()
	if !strings.Contains(target, oldPart) {
		t.Fatalf("%s does not hold %s", target, oldPart)
	}
	return strings.Replace(target, oldPart, "page_token="+newToken.Encode(), 1)
}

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

type walkProjectSeed struct {
	project  string
	root     string
	all      []string
	label    string
	priority string
	advances string
	word     string
	orphan   string
	ref      []string
}

const (
	walkLiveSession = "walk-live"
	walkGoneSession = "walk-gone"
	walkNumber      = "owner/repo#7641"
)

func arrangeWalkProject(t *testing.T, database *store.Store, owner, reader, advances, hiddenParent string) walkProjectSeed {
	t.Helper()
	ctx := context.Background()
	const (
		project = "WALK"
		total   = 120
		label   = "walk-label"
		word    = "walkword"
		orphan  = "WALK-119"
	)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, next_number)
		values ($1, 'Continuation walk', $2, $3)
	`, project, owner, total+1); err != nil {
		t.Fatalf("insert project %s: %v", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank, parent_key, route, labels, priority)
		select
			'WALK-' || n,
			'WALK',
			n,
			'Walk issue ' || n || case when n % 4 = 0 then ' ' || $4::text else '' end,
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
			case when n between 2 and 41 then 'WALK-1' when n between 98 and 113 then 'WALK-' || (n - 16) when 'WALK-' || n = $5::text then $6::text end,
			case when n between 42 and 61 then 'role:walk-unknown' else null end,
			case when n % 5 = 0 then array[$3::text] else '{}'::text[] end,
			case when n % 4 = 0 then 1::smallint end
		from generate_series(1, $2::int) as n
	`, owner, total, label, word, orphan, hiddenParent); err != nil {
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
	if _, err := database.Pool.Exec(ctx, `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select $1, 'WALK-' || n, $2, $3, $4, now(), jsonb_build_object('kind', 'user', 'id', $5::text), $6, true
		from generate_series(82, 97) as n
	`, prioritystore.KindIssue, prioritystore.RelationAdvances, prioritystore.KindPriority, advances, owner, prioritystore.NoEvent); err != nil {
		t.Fatalf("state %s on WALK-82..WALK-97: %v", advances, err)
	}
	ref := []string{"WALK-114", "WALK-116"}
	for what, statement := range map[string]string{
		"claim every third issue by the live session and every fifth of the rest by one that is gone": `
			update issues set claimed_at = now(), claimed_by = jsonb_build_object('kind', 'session', 'id',
				case when number % 3 = 0 then '` + walkLiveSession + `' else '` + walkGoneSession + `' end)
			where project_key = 'WALK' and (number % 3 = 0 or number % 5 = 0)`,
		"link two issues to one number": `
			insert into issue_external_links (issue_key, url, kind)
			values ('WALK-114', 'https://github.com/owner/repo/issues/7641', 'url'), ('WALK-116', 'https://github.com/owner/repo/pull/7641', 'url')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_issue_state (login, issue_key, last_read_seq)
		select $1, key, 1000 from issues where project_key = 'WALK' and number % 7 = 0
		on conflict (login, issue_key) do update set last_read_seq = excluded.last_read_seq`, reader); err != nil {
		t.Fatalf("read every seventh issue as %s: %v", reader, err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set last_seq = greatest(last_seq, 1) where project_key = 'WALK'`); err != nil {
		t.Fatalf("give each issue a last_seq of an event: %v", err)
	}
	all := make([]string, total)
	for i := range total {
		all[i] = fmt.Sprintf("%s-%d", project, i+1)
	}
	return walkProjectSeed{project: project, root: "WALK-1", all: all, label: label, priority: "1", advances: advances, word: word, orphan: orphan, ref: ref}
}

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

func builtTotalText(total *int) string {
	if total == nil {
		return "none"
	}
	return strconv.Itoa(*total)
}

// TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer walks the continued lists of an
// envoy-dispatch built from this tree (cmdtest.Build), running with a 1 s maintenance sweep interval
// against AccessTree, arrangeChangedAfterPages's padding, project WALK (arrangeWalkProject) and a
// listener that lists one claiming session live. It proves opt-in behaviour, single-page no-write,
// cut-token 403 AS_OF_TOKEN_NOT_SERVED through a stub broker with DPoP, and whole-list continued
// walks under concurrent HTTP writers, each compared with the same filters' list read whole just
// before its first page: the plain list in each sort, each filter of the two lists, and the
// Board's filters in sort=status and sort=rank, roots=true as a reader who may not read the parent
// of one of the project's issues; and ref= of a number that names two issues. Before each time
// window's read it updates, closes and reopens an issue of WALK over HTTP, with the bound taken
// from the database's times so that each write moves its issue across the window's edge (the close
// and the reopen alone under a closed window, whose edge no update moves), and holds that read to
// the new times. Beside the walks stand an offset negative control and a window control: with
// issue_list_times's update trigger dropped, the same writes make each window's continued walk
// differ from its list read whole, after which the trigger is made again as its migration made it
// and the table synced. It also proves each refusal of a continued list, the 1 s sweep's deletion
// of expired rows, access loss between pages, and the changed_after rel="next" cursor link. When
// ISSUE_CONTINUATION_CAPTURE_DIR is set, it also captures the load client and judge fixtures there.
// Parts 2 and 3 take the walks of the lists between them, each on a server and a database of its
// own, so that none holds Bazel's 60 s case cap; this one takes everything else.
func TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer(t *testing.T) {
	t.Parallel()
	v2IssueContinuationReadsTheWholeListOnceOnABuiltServer(t, 0)
}

func TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServerPart2(t *testing.T) {
	t.Parallel()
	v2IssueContinuationReadsTheWholeListOnceOnABuiltServer(t, 1)
}

func TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServerPart3(t *testing.T) {
	t.Parallel()
	v2IssueContinuationReadsTheWholeListOnceOnABuiltServer(t, 2)
}

const v2ContinuationWalkParts = 2

func v2IssueContinuationReadsTheWholeListOnceOnABuiltServer(t *testing.T, part int) {
	once := func(name string, run func(*testing.T)) {
		if part == 0 {
			t.Run(name, run)
		}
	}
	ctx := context.Background()
	captureDir := os.Getenv(issueContinuationCaptureDirEnv)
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

	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	changedRows := arrangeChangedAfterPages(t, database)
	horizon := changedRows.ids[changedRows.padding[len(changedRows.padding)-1]]
	if len(corpus.Priorities) == 0 {
		t.Fatal("AccessTree names no priority for WALK's issues to advance")
	}
	walkSeed := arrangeWalkProject(t, database, corpus.Owner, corpus.Member, corpus.Priorities[0].ID, corpus.HiddenMiddle)
	roster := startV1Roster(t, []string{walkLiveSession, "walk-unresponsive", walkGoneSession})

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

	const continuationServerOrigin = "https://dispatch.example.test"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{
			"ENVOY_URL":           roster.server.URL,
			"DISPATCH_SERVER_URL": continuationServerOrigin,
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

	once("without continuation=true both routes send no rel=next and write no row", func(t *testing.T) {
		for _, route := range walkRoutes {
			for _, extra := range []string{"", "&continuation=false"} {
				q := url.Values{}
				for k, v := range route.query {
					q[k] = slices.Clone(v)
				}
				q.Set("limit", "10")
				target := route.path + "?" + q.Encode() + extra
				answer := sendAs(t, member, http.MethodGet, target, "")
				page := builtPage(t, target, answer)
				if len(page.Items) != 10 || page.Total == nil || *page.Total != len(walkSeed.all) {
					t.Fatalf("%s: %d items, total=%s, want 10 of %d", target, len(page.Items), builtTotalText(page.Total), len(walkSeed.all))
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

	once("a list that fits one page with continuation=true sends no rel=next and writes no row", func(t *testing.T) {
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
			page := builtPage(t, target, answer)
			if len(page.Items) != 3 || page.Total == nil || *page.Total != 3 {
				t.Fatalf("%s: %d items, total=%s, want 3 of 3", target, len(page.Items), builtTotalText(page.Total))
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

	once("a cut token is refused 403 AS_OF_TOKEN_NOT_SERVED on first and later pages of both routes", func(t *testing.T) {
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

			liveFirst := sendAs(t, member, http.MethodGet, firstPath, "")
			builtPage(t, "live first page for cut check", liveFirst)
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

	capturedUAs := []string{
		"continuation-capture/first",
		"continuation-capture/later",
		"continuation-capture/last",
		"continuation-capture/400",
		"continuation-capture/410",
	}
	once("capture first, later, last pages and one 400", func(t *testing.T) {
		first := sendWithUA(t, member, capturedUAs[0], "/api/v2/issues?project="+walkSeed.project+"&limit=50&continuation=true")
		p1 := builtPage(t, "capture first page", first)
		if len(p1.Items) != 50 || p1.Total == nil || *p1.Total != len(walkSeed.all) {
			t.Fatalf("capture first page: %d items of %v", len(p1.Items), p1.Total)
		}
		secondTarget, _ := continuationNextTarget(t, "capture first page", first)
		captureResponse(t, "first-page", first)

		second := sendWithUA(t, member, capturedUAs[1], secondTarget)
		p2 := builtPage(t, "capture later page", second)
		if len(p2.Items) != 50 || p2.Offset != 50 {
			t.Fatalf("capture later page: %d items at offset %d", len(p2.Items), p2.Offset)
		}
		thirdTarget, _ := continuationNextTarget(t, "capture later page", second)
		captureResponse(t, "later-page", second)

		third := sendWithUA(t, member, capturedUAs[2], thirdTarget)
		p3 := builtPage(t, "capture last page", third)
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

	once("changed_after link on both routes", func(t *testing.T) {
		readUntil := func(t *testing.T, target string, want func(builtIssuePage) bool) (httpAnswer, builtIssuePage) {
			t.Helper()
			var last httpAnswer
			testwait.Until(t, "changed_after page "+target, func() (string, bool) {
				last = sendAs(t, owner, http.MethodGet, target, "")
				if last.status != http.StatusOK {
					return last.String(), false
				}
				page := builtPage(t, target, last)
				return string(last.body), want(page)
			})
			return last, builtPage(t, target, last)
		}

		start := "/api/v2/issues?status=todo&limit=50&changed_after=" + strconv.FormatInt(changedRows.cursor, 10)
		ans1, p1 := readUntil(t, start, func(p builtIssuePage) bool {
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

		ans2, p2 := readUntil(t, next1, func(p builtIssuePage) bool {
			return p.Total == nil && p.ChangedThrough != nil && p.ChangedComplete != nil && !*p.ChangedComplete &&
				len(p.Items) == 0 && *p.ChangedThrough == changedRows.ids[changedRows.padding[1998]]
		})
		next2 := continuationNextCursorTarget(t, "changed_after page 2", ans2)
		if !strings.Contains(next2, "changed_after="+strconv.FormatInt(*p2.ChangedThrough, 10)) {
			t.Fatalf("changed_after Link target %q does not name changed_through %d", next2, *p2.ChangedThrough)
		}

		ans3, _ := readUntil(t, next2, func(p builtIssuePage) bool {
			return p.Total == nil && p.ChangedThrough != nil && p.ChangedComplete != nil && *p.ChangedComplete &&
				slices.Equal(p.keys(), []string{changedRows.second}) && *p.ChangedThrough == horizon
		})
		if links := continuationNextLinks(ans3.header); len(links) != 0 {
			t.Fatalf("complete changed_after page carried rel=\"next\" %q, want none", links)
		}

		projIncomplete := "/api/v2/projects/" + corpus.PublicProject + "/issues?limit=50&changed_after=0"
		projAns, projPage := readUntil(t, projIncomplete, func(p builtIssuePage) bool {
			return len(p.Items) == 50 && p.ChangedThrough != nil && p.ChangedComplete != nil && !*p.ChangedComplete
		})
		projNext := continuationNextCursorTarget(t, "project route changed_after incomplete", projAns)
		if !strings.Contains(projNext, "changed_after="+strconv.FormatInt(*projPage.ChangedThrough, 10)) || strings.Contains(projNext, "page_token=") {
			t.Fatalf("project route changed_after Link target %q does not advance to %d without page_token", projNext, *projPage.ChangedThrough)
		}

		projEmpty := "/api/v2/projects/" + corpus.PublicProject + "/issues?status=todo&limit=50&changed_after=" + strconv.FormatInt(changedRows.ids[changedRows.second], 10)
		projDoneAns, _ := readUntil(t, projEmpty, func(p builtIssuePage) bool {
			return len(p.Items) == 0 && p.ChangedThrough != nil && p.ChangedComplete != nil && *p.ChangedComplete && *p.ChangedThrough == horizon
		})
		if links := continuationNextLinks(projDoneAns.header); len(links) != 0 {
			t.Fatalf("complete empty project changed_after page carried rel=\"next\" %q, want none", links)
		}
	})

	// Each ask appends events, which would move the horizon the changed_after pages above end at.
	for n := 1; n < len(walkSeed.all); n += 2 {
		key := walkSeed.all[n]
		if ans := sendAs(t, owner, http.MethodPost, "/api/v1/issues/"+key+"/asks", `{"question":"Which way?"}`); ans.status != http.StatusCreated {
			t.Fatalf("ask an open question on %s: %s", key, ans)
		}
	}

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

	type walkWriterState struct {
		filters     url.Values
		listTarget  string
		wantCreated string
		kept        []builtIssueItem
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
	closedWindow := func(w *walkWriterState) bool {
		return w.filters.Has("closed_from") || w.filters.Has("closed_to")
	}
	creates := 0
	mutateBetweenPages := func(t *testing.T, w *walkWriterState, readCount int) {
		t.Helper()
		unread := w.kept[min(readCount, len(w.kept)):]
		taken := func(key string) bool {
			return key == w.statusMoved || key == w.rankMoved || key == w.closed || key == w.aside || key == walkSeed.root
		}
		standingPage := func() builtIssuePage {
			return builtPage(t, "standing list", w.sendRead(t, continuationTargetWith(t, w.listTarget, "limit", "250")))
		}
		standingKeys := func() []string { return standingPage().keys() }
		assertNowInReadPages := func(what, key string) {
			if place := slices.Index(standingKeys(), key); place < 0 || place >= readCount {
				t.Fatalf("%s: %s now stands at place %d, want one of the %d places already read", what, key, place, readCount)
			}
		}
		assertLeftTheList := func(what, key string) {
			if place := slices.Index(standingKeys(), key); place >= 0 {
				t.Fatalf("%s: %s still stands at place %d, want none: the write moved it out of the walk's window", what, key, place)
			}
		}
		closedList := closedWindow(w)

		sort := w.filters.Get("sort")
		rankOrder := sort == "rank" || sort == "-rank"
		statuses := slices.Clone(model.IssueStatuses)
		if sort == "-status" {
			slices.Reverse(statuses)
		}

		if w.statusMoved == "" {
			cur := standingPage()
			target := ""
			if rankOrder {
				target = model.IssueStatusTriage
			} else {
				before := 0
				for _, status := range statuses {
					for _, item := range cur.Items {
						if item.Status == status {
							before++
						}
					}
					if status != "done" && before < readCount {
						target = status
						break
					}
				}
			}
			if target != "" {
				for i := len(unread) - 1; i >= 0; i-- {
					cand := unread[i]
					if taken(cand.Key) || cand.Status == target || (cand.Status == "done") != closedList {
						continue
					}
					ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+cand.Key, `{"status":"`+target+`"}`)
					if ans.status != http.StatusOK {
						t.Fatalf("status move %s: %s", cand.Key, ans)
					}
					w.statusMoved = cand.Key
					switch {
					case closedList || w.filters.Has("updated_to") || w.filters.Has("status"):
						assertLeftTheList("status move", cand.Key)
					case !rankOrder:
						assertNowInReadPages("status move", cand.Key)
					}
					break
				}
			}
		}

		if w.rankMoved == "" {
			cur := standingPage()
			read := cur.Items[:min(readCount, len(cur.Items))]
			side := "before"
			if sort == "-status" || sort == "-rank" {
				side = "after"
			}
			for i := len(unread) - 1; i >= 0; i-- {
				cand := unread[i]
				if taken(cand.Key) || (cand.Status == "done") != closedList {
					continue
				}
				at := slices.IndexFunc(read, func(item builtIssueItem) bool { return rankOrder || item.Status == cand.Status })
				if at < 0 || read[at].Key == cand.Key {
					continue
				}
				body, _ := json.Marshal(map[string]any{"rank": map[string]string{side: read[at].Key}})
				ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+cand.Key, string(body))
				if ans.status != http.StatusOK {
					t.Fatalf("rank move %s %s %s: %s", cand.Key, side, read[at].Key, ans)
				}
				w.rankMoved = cand.Key
				if w.filters.Has("updated_to") {
					assertLeftTheList("rank move", cand.Key)
				} else {
					assertNowInReadPages("rank move", cand.Key)
				}
				break
			}
		}

		if w.created == "" {
			creates++
			payload := map[string]any{
				"project": walkSeed.project,
				"title":   fmt.Sprintf("Walk writer created issue %d of the %s", creates, walkSeed.word),
				"status":  "todo",
				"force":   true,
			}
			if w.filters.Has("ancestor") || w.filters.Has("parent") {
				payload["parent"] = walkSeed.root
			}
			if w.filters.Has("label") {
				payload["labels"] = []string{walkSeed.label}
			}
			if w.filters.Has("priority") {
				payload["priority"] = json.RawMessage(walkSeed.priority)
			}
			if w.filters.Has("advances") {
				payload["advances"] = []string{walkSeed.advances}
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

		if w.closed == "" {
			candidates := unread
			if closedList {
				candidates = builtPage(t, "open issues of "+walkSeed.project,
					w.sendRead(t, "/api/v2/projects/"+walkSeed.project+"/issues?open=true&limit=250")).Items
			}
			for i := len(candidates) - 1; i >= 0; i-- {
				cand := candidates[i]
				if taken(cand.Key) || cand.Status == "done" {
					continue
				}
				ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+cand.Key, `{"status":"done"}`)
				if ans.status != http.StatusOK {
					t.Fatalf("close %s: %s", cand.Key, ans)
				}
				w.closed = cand.Key
				if w.filters.Has("status") || w.filters.Has("open") || w.filters.Has("open_asks") {
					assertLeftTheList("close", cand.Key)
				}
				break
			}
		}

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
	readAsOutsider := func(t *testing.T, target string) httpAnswer {
		t.Helper()
		return sendAs(t, outsider, http.MethodGet, target, "")
	}
	readAsReadOnlyToken := func(t *testing.T, target string) httpAnswer {
		t.Helper()
		return process.send(t, http.MethodGet, target, "", readOnlyHeader)
	}

	type walkIssueTimes struct {
		key       string
		updatedAt time.Time
		closedAt  *time.Time
	}
	walkTimes := func(t *testing.T) []walkIssueTimes {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select key, updated_at, closed_at from issues where project_key = $1 order by updated_at, number
		`, walkSeed.project)
		if err != nil {
			t.Fatalf("read the times of %s's issues: %v", walkSeed.project, err)
		}
		defer rows.Close()
		var times []walkIssueTimes
		for rows.Next() {
			var it walkIssueTimes
			if err := rows.Scan(&it.key, &it.updatedAt, &it.closedAt); err != nil {
				t.Fatalf("scan the times of %s's issues: %v", walkSeed.project, err)
			}
			times = append(times, it)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the times of %s's issues: %v", walkSeed.project, err)
		}
		return times
	}
	inWindow := func(param string, bound time.Time, it walkIssueTimes) bool {
		switch param {
		case "updated_from":
			return !it.updatedAt.Before(bound)
		case "updated_to":
			return it.updatedAt.Before(bound)
		case "closed_from":
			return it.closedAt != nil && !it.closedAt.Before(bound)
		}
		return it.closedAt != nil && it.closedAt.Before(bound)
	}
	type windowWrite struct {
		what, key string
		kept      bool
	}
	arrangeWindow := func(t *testing.T, param string) (time.Time, []windowWrite) {
		t.Helper()
		const atTheEdge = 16
		openAndClosed := func() (open, closed []walkIssueTimes) {
			for _, it := range walkTimes(t) {
				switch {
				case it.key == walkSeed.root:
				case it.closedAt == nil:
					open = append(open, it)
				default:
					closed = append(closed, it)
				}
			}
			return open, closed
		}
		open, closed := openAndClosed()
		for n := len(closed); n < atTheEdge && n < len(open); n++ {
			key := open[len(open)-1-n].key
			if ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+key, `{"status":"done"}`); ans.status != http.StatusOK {
				t.Fatalf("close %s: %s", key, ans)
			}
		}
		open, closed = openAndClosed()
		if len(open) < 2 || len(closed) < atTheEdge {
			t.Fatalf("%s holds %d open and %d closed issues besides its root, want 2 and %d", walkSeed.project, len(open), len(closed), atTheEdge)
		}
		updated, closing, reopened := open[0], open[1], closed[0]
		var bound time.Time
		switch param {
		case "updated_from", "updated_to":
			bound = reopened.updatedAt.Add(time.Microsecond)
		case "closed_from":
			byClose := slices.Clone(closed)
			slices.SortFunc(byClose, func(a, b walkIssueTimes) int { return b.closedAt.Compare(*a.closedAt) })
			reopened = byClose[atTheEdge-1]
			bound = *reopened.closedAt
		}
		for _, write := range []struct{ key, body string }{
			{updated.key, `{"title":"Walk issue updated before the ` + param + ` walk"}`},
			{closing.key, `{"status":"done"}`},
			{reopened.key, `{"status":"todo"}`},
		} {
			if ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+write.key, write.body); ans.status != http.StatusOK {
				t.Fatalf("PATCH %s %s: %s", write.key, write.body, ans)
			}
		}
		now := map[string]walkIssueTimes{}
		for _, it := range walkTimes(t) {
			now[it.key] = it
		}
		if param == "closed_to" {
			bound = now[closing.key].closedAt.Add(time.Microsecond)
		}
		var written []windowWrite
		for _, w := range []struct {
			what string
			was  walkIssueTimes
		}{{"updated", updated}, {"closed", closing}, {"reopened", reopened}} {
			is := now[w.was.key]
			if !is.updatedAt.After(w.was.updatedAt) {
				t.Fatalf("the %s issue %s kept updated_at %s", w.what, is.key, is.updatedAt)
			}
			before, after := inWindow(param, bound, w.was), inWindow(param, bound, is)
			if before == after && (strings.HasPrefix(param, "updated_") || w.what != "updated") {
				t.Fatalf("the %s issue %s stands in the %s=%s window: %v both before and after its write (updated_at %s then %s, closed_at %v then %v)",
					w.what, is.key, param, bound, after, w.was.updatedAt, is.updatedAt, w.was.closedAt, is.closedAt)
			}
			written = append(written, windowWrite{what: w.what, key: is.key, kept: after})
		}
		return bound, written
	}
	requireWindowList := func(t *testing.T, what string, kept []string, written []windowWrite) {
		t.Helper()
		for _, w := range written {
			if slices.Contains(kept, w.key) != w.kept {
				t.Fatalf("%s holds the %s issue %s: %v, want %v as its new times say", what, w.what, w.key, !w.kept, w.kept)
			}
		}
	}

	walkCases := []struct {
		name    string
		filters url.Values
		limit   int
		keyWalk bool
		send    func(t *testing.T, target string) httpAnswer
		window  string
	}{
		{"plain", url.Values{}, 25, false, readAsMember, ""},
		{"plain sort=status", url.Values{"sort": {"status"}}, 25, false, readAsMember, ""},
		{"plain sort=-status", url.Values{"sort": {"-status"}}, 25, false, readAsMember, ""},
		{"plain sort=rank", url.Values{"sort": {"rank"}}, 25, false, readAsMember, ""},
		{"plain sort=-rank", url.Values{"sort": {"-rank"}}, 25, false, readAsMember, ""},
		{"route_status=no_holder", url.Values{"route_status": {model.RouteNoHolder}}, 4, false, readAsMember, ""},
		{"pinned=true", url.Values{"pinned": {"true"}}, 4, false, readAsMember, ""},
		{"ancestor=", url.Values{"ancestor": {walkSeed.root}}, 4, false, readAsMember, ""},
		{"parent=", url.Values{"parent": {walkSeed.root}}, 4, false, readAsMember, ""},
		{"key=", url.Values{}, 4, true, readAsMember, ""},
		{"status=", url.Values{"status": {"backlog", "todo"}}, 4, false, readAsMember, ""},
		{"open=true", url.Values{"open": {"true"}}, 4, false, readAsMember, ""},
		{"read-only personal token", url.Values{}, 25, false, readAsReadOnlyToken, ""},
		{"priority=", url.Values{"priority": {walkSeed.priority}}, 4, false, readAsMember, ""},
		{"advances=", url.Values{"advances": {walkSeed.advances}}, 4, false, readAsMember, ""},
		{"advances= with own=true", url.Values{"advances": {walkSeed.advances}, "own": {"true"}}, 4, false, readAsMember, ""},
		{"label=", url.Values{"label": {walkSeed.label}}, 4, false, readAsMember, ""},
		{"updated_from=", url.Values{}, 4, false, readAsMember, "updated_from"},
		{"updated_to=", url.Values{}, 4, false, readAsMember, "updated_to"},
		{"closed_from=", url.Values{}, 4, false, readAsMember, "closed_from"},
		{"closed_to=", url.Values{}, 4, false, readAsMember, "closed_to"},
	}
	boardCases := []struct {
		name, key, value string
		send             func(t *testing.T, target string) httpAnswer
	}{
		{"q=", "q", walkSeed.word, readAsMember},
		{"open_asks=true", "open_asks", "true", readAsMember},
		{"unread=true", "unread", "true", readAsMember},
		{"claim=takeable", "claim", "takeable", readAsMember},
		{"claim=unclaimed", "claim", "unclaimed", readAsMember},
		{"roots=true as a reader who may not read a parent", "roots", "true", readAsOutsider},
	}
	for _, board := range boardCases {
		for _, sort := range []string{"status", "rank"} {
			filters := url.Values{board.key: {board.value}, "sort": {sort}}
			walkCases = append(walkCases, struct {
				name    string
				filters url.Values
				limit   int
				keyWalk bool
				send    func(t *testing.T, target string) httpAnswer
				window  string
			}{board.name + " sort=" + sort, filters, 4, false, board.send, ""})
		}
	}

	once("each of the Board's filters leaves out an issue of the project", func(t *testing.T) {
		list := "/api/v2/projects/" + walkSeed.project + "/issues?limit=250"
		whole := builtPage(t, list, readAsMember(t, list)).keys()
		for _, board := range boardCases {
			target := list + "&" + board.key + "=" + board.value
			if kept := builtPage(t, target, board.send(t, target)).keys(); len(kept) >= len(whole) {
				t.Errorf("%s answers %d issues of the project's %d, so its walks would show nothing of the filter", target, len(kept), len(whole))
			}
		}
		roots := list + "&roots=true"
		if slices.Contains(builtPage(t, roots, readAsMember(t, roots)).keys(), walkSeed.orphan) || !slices.Contains(builtPage(t, roots, readAsOutsider(t, roots)).keys(), walkSeed.orphan) {
			t.Errorf("%s answers %s, whose parent is private, to the member or not to the outsider, want it to the outsider alone", roots, walkSeed.orphan)
		}
	})

	once("advances= and advances= with own=true read different lists", func(t *testing.T) {
		lists := map[string][]string{}
		for _, own := range []string{"", "&own=true"} {
			target := "/api/v2/projects/" + walkSeed.project + "/issues?limit=250&advances=" + url.QueryEscape(walkSeed.advances) + own
			lists[own] = builtPage(t, target, readAsMember(t, target)).keys()
			if len(lists[own]) <= 12 {
				t.Fatalf("%s answers %d issues, too few for more than three pages of 4", target, len(lists[own]))
			}
		}
		if slices.Equal(lists[""], lists["&own=true"]) {
			t.Fatalf("advances= and advances= with own=true answer the same %d issues, so the two walks would read one list", len(lists[""]))
		}
		t.Logf("advances= keeps %d issues and with own=true %d", len(lists[""]), len(lists["&own=true"]))
	})

	once("negative control: offset paging with the same writer repeats or skips a key", func(t *testing.T) {
		const limit = 25
		listTarget := "/api/v2/issues?project=" + walkSeed.project
		whole := builtPage(t, "whole before offset walk", readAsMember(t, continuationTargetWith(t, listTarget, "limit", "250")))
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
			page := builtPage(t, fmt.Sprintf("offset %d", offset), ans)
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

	for at, wc := range walkCases {
		if part == 0 || at%v2ContinuationWalkParts != part-1 {
			continue
		}
		for _, route := range walkRoutes {
			t.Run("walk "+wc.name+" on "+route.name, func(t *testing.T) {
				// The writer moves an issue to triage, which must stand inside the pages already read, so
				// the issues that earlier walks left there would leave a later walk no place to move to.
				if _, err := database.Pool.Exec(context.Background(), `update issues set status = 'todo' where project_key = $1 and status = 'triage'`, walkSeed.project); err != nil {
					t.Fatalf("empty triage: %v", err)
				}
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
				var written []windowWrite
				if wc.window != "" {
					var bound time.Time
					bound, written = arrangeWindow(t, wc.window)
					q.Set(wc.window, bound.UTC().Format(time.RFC3339Nano))
				}

				listTarget := route.path + "?" + q.Encode()
				whole := builtPage(t, "whole "+wc.name, wc.send(t, continuationTargetWith(t, listTarget, "limit", "250")))
				kept := whole.keys()
				if whole.Total == nil || *whole.Total != len(kept) {
					t.Fatalf("whole %s: %d items, total=%s (must fit one limit=250 read)", wc.name, len(kept), builtTotalText(whole.Total))
				}
				if len(kept) <= 3*wc.limit {
					t.Fatalf("whole %s: %d items, want more than 3 pages at limit=%d", wc.name, len(kept), wc.limit)
				}
				if wc.window != "" {
					requireWindowList(t, "whole "+wc.name, kept, written)
					t.Logf("%s=%s: %d issues read whole after %+v", wc.window, q.Get(wc.window), len(kept), written)
				}

				firstTarget := continuationTargetWith(t, continuationTargetWith(t, listTarget, "limit", strconv.Itoa(wc.limit)), "continuation", "true")
				writer := &walkWriterState{
					filters:     q,
					listTarget:  listTarget,
					wantCreated: wantCreated,
					kept:        whole.Items,
					sendRead:    wc.send,
				}
				var gotItems []builtIssueItem
				pages := 0
				target := firstTarget
				for {
					ans := wc.send(t, target)
					page := builtPage(t, fmt.Sprintf("page %d of %s", pages+1, wc.name), ans)
					if page.Total == nil || *page.Total != len(kept) {
						t.Fatalf("page %d: total=%s, want %d", pages+1, builtTotalText(page.Total), len(kept))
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
				switch place := slices.Index(gotKeys, writer.closed); {
				case closedWindow(writer):
					if place >= 0 {
						t.Fatalf("walk %s answered %s, an issue outside its list that the writer closed between its pages", wc.name, writer.closed)
					}
				case place < 0:
					t.Fatalf("walk %s did not answer %s, which it kept and the writer closed between its pages", wc.name, writer.closed)
				case gotItems[place].Status != "done":
					t.Fatalf("walk %s: closed issue %s at place %d has status %q, want done", wc.name, writer.closed, place, gotItems[place].Status)
				}
				if q.Has("route_status") {
					switch place := slices.Index(gotKeys, writer.aside); {
					case place < 0:
						t.Fatalf("walk %s did not answer %s, the issue the writer unrouted between its pages", wc.name, writer.aside)
					case gotItems[place].RouteStatus != nil:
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

	once("walk ref= of a number that names two issues on GET /api/v2/issues", func(t *testing.T) {
		list := "/api/v2/issues?ref=" + url.QueryEscape(walkNumber)
		statusOf := func(key, status string) {
			if ans := sendAs(t, owner, http.MethodPatch, "/api/v1/issues/"+key, `{"status":"`+status+`"}`); ans.status != http.StatusOK {
				t.Fatalf("set %s to %s: %s", key, status, ans)
			}
		}
		statusOf(walkSeed.ref[0], "backlog")
		statusOf(walkSeed.ref[1], "todo")
		kept := builtPage(t, "whole ref=", readAsMember(t, list+"&limit=250")).keys()
		if !slices.Equal(kept, walkSeed.ref) {
			t.Fatalf("ref= names %v, want %v", kept, walkSeed.ref)
		}
		first := readAsMember(t, list+"&limit=1&continuation=true")
		got := builtPage(t, "page 1 of ref=", first).keys()
		secondTarget, _ := continuationNextTarget(t, "page 1 of ref=", first)
		statusOf(walkSeed.ref[1], model.IssueStatusTriage)
		if today := builtPage(t, "ref= as it stands", readAsMember(t, list+"&limit=250")).keys(); len(today) != 2 || today[0] != walkSeed.ref[1] {
			t.Fatalf("after the status change ref= names %v, want %s first", today, walkSeed.ref[1])
		}
		second := readAsMember(t, secondTarget)
		got = append(got, builtPage(t, "page 2 of ref=", second).keys()...)
		if links := continuationNextLinks(second.header); !slices.Equal(got, kept) || len(links) != 0 {
			t.Errorf("the walk of ref= answers %v and then links %v, want %v in two pages", got, links, kept)
		}
	})

	once("negative control: without the update trigger of issue_list_times each window walk differs from its list read whole", func(t *testing.T) {
		const trigger = "issues_issue_list_times_update"
		triggerDefinition := func() (string, error) {
			var definition string
			err := database.Pool.QueryRow(ctx, `
				select pg_get_triggerdef(oid) from pg_trigger where tgrelid = 'issues'::regclass and tgname = $1
			`, trigger).Scan(&definition)
			return definition, err
		}
		definition, err := triggerDefinition()
		if err != nil {
			t.Fatalf("read the definition of %s: %v", trigger, err)
		}
		if _, err := database.Pool.Exec(ctx, `drop trigger `+trigger+` on issues`); err != nil {
			t.Fatalf("drop %s: %v", trigger, err)
		}
		t.Cleanup(func() {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Errorf("begin making %s again: %v", trigger, err)
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, definition); err != nil {
				t.Errorf("make %s again: %v", trigger, err)
				return
			}
			if _, err := tx.Exec(ctx, `
				insert into issue_list_times as l (key, updated_at, closed_at)
				select key, updated_at, closed_at from issues
				on conflict (key) do update set updated_at = excluded.updated_at, closed_at = excluded.closed_at
				where l.updated_at is distinct from excluded.updated_at or l.closed_at is distinct from excluded.closed_at
			`); err != nil {
				t.Errorf("sync issue_list_times with issues: %v", err)
				return
			}
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("commit %s and the sync: %v", trigger, err)
				return
			}
			if again, err := triggerDefinition(); err != nil || again != definition {
				t.Errorf("%s made again: %q, %v; want %q", trigger, again, err, definition)
			}
			var drifted int
			if err := database.Pool.QueryRow(ctx, `
				select count(*)::int
				from issues i full join issue_list_times l on l.key = i.key
				where i.key is null or l.key is null or l.updated_at <> i.updated_at or l.closed_at is distinct from i.closed_at
			`).Scan(&drifted); err != nil || drifted != 0 {
				t.Errorf("after the sync %d issues or rows of issue_list_times disagree (%v)", drifted, err)
			}
		})

		route := walkRoutes[0]
		for _, param := range []string{"updated_from", "updated_to", "closed_from", "closed_to"} {
			t.Run(param, func(t *testing.T) {
				bound, written := arrangeWindow(t, param)
				q := url.Values{}
				for k, v := range route.query {
					q[k] = slices.Clone(v)
				}
				q.Set(param, bound.UTC().Format(time.RFC3339Nano))
				listTarget := route.path + "?" + q.Encode()
				kept := builtPage(t, "whole "+param, readAsMember(t, continuationTargetWith(t, listTarget, "limit", "250"))).keys()
				requireWindowList(t, "whole "+param, kept, written)

				var got []string
				pages := 0
				target := continuationTargetWith(t, continuationTargetWith(t, listTarget, "limit", "4"), "continuation", "true")
				for {
					what := fmt.Sprintf("page %d of %s", pages+1, param)
					ans := readAsMember(t, target)
					got = append(got, builtPage(t, what, ans).keys()...)
					pages++
					if len(continuationNextLinks(ans.header)) == 0 {
						break
					}
					target, _ = continuationNextTarget(t, what, ans)
				}
				if slices.Equal(got, kept) {
					t.Fatalf("without %s the %s=%s walk answered the %d keys of its list read whole after %+v", trigger, param, q.Get(param), len(kept), written)
				}
				var missing, extra []string
				for _, key := range kept {
					if !slices.Contains(got, key) {
						missing = append(missing, key)
					}
				}
				for _, key := range got {
					if !slices.Contains(kept, key) {
						extra = append(extra, key)
					}
				}
				t.Logf("without %s, %s=%s after %+v: the walk answered %d keys in %d pages, the list read whole %d; missing %v, extra %v",
					trigger, param, q.Get(param), written, len(got), pages, len(kept), missing, extra)
			})
		}
	})

	once("each refusal on the built server", func(t *testing.T) {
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
			page := builtPage(t, "first page "+path+"?"+query, ans)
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

		for _, route := range routes {
			requireRefusal(t, 1, "offset=x beside page_token on "+route.name, member,
				route.path+"?offset=x&page_token="+lists[route.path].token.Encode(), http.StatusBadRequest, apicode.InvalidOffset)
			requireRefusal(t, 1, "offset=x beside continuation=true on "+route.name, member,
				route.path+"?continuation=true&offset=x", http.StatusBadRequest, apicode.InvalidOffset)
		}
		requireRefusal(t, 1, "offset=x beside page_token on hidden project", outsider,
			pbPath+"?offset=x&page_token="+lists[paPath].token.Encode(), http.StatusBadRequest, apicode.InvalidOffset)

		for _, q := range []string{"page_token=" + lists[paPath].token.Encode(), "continuation=true&limit=5", "limit=5"} {
			requireRefusal(t, 2, "hidden project "+q, outsider, pbPath+"?"+q, http.StatusNotFound, apicode.ProjectNotFound)
		}

		for _, route := range routes {
			tok := lists[route.path].token.Encode()
			requireRefusal(t, 3, "changed_after+continuation=true on "+route.name, member, route.path+"?changed_after=0&continuation=true", http.StatusBadRequest, apicode.InvalidQuery)
			requireRefusal(t, 3, "changed_after+page_token on "+route.name, member, route.path+"?changed_after=0&page_token="+tok, http.StatusBadRequest, apicode.InvalidQuery)
			requireRefusal(t, 3, "changed_after+page_token+offset on "+route.name, member, route.path+"?changed_after=0&page_token="+tok+"&offset=0", http.StatusBadRequest, apicode.InvalidQuery)
		}

		for _, route := range routes {
			before := continuationTablesDigest(t, database)
			target := route.path + "?changed_after=0&continuation=false&limit=5"
			testwait.Until(t, "row 4 cursor page on "+route.name, func() (string, bool) {
				ans := sendAs(t, member, http.MethodGet, target, "")
				if ans.status != http.StatusOK {
					return ans.String(), false
				}
				page := builtPage(t, "row 4 on "+route.name, ans)
				return string(ans.body), page.Total == nil && page.ChangedThrough != nil && page.ChangedComplete != nil && len(page.Items) > 0
			})
			if after := continuationTablesDigest(t, database); after != before {
				t.Fatalf("row 4 on %s wrote to continuation tables", route.name)
			}
		}

		for _, route := range routes {
			tok := lists[route.path].token.Encode()
			requireRefusal(t, 5, "offset=0+page_token on "+route.name, member, route.path+"?offset=0&page_token="+tok, http.StatusBadRequest, apicode.PageTokenOffset)
			requireRefusal(t, 5, "offset=5+continuation=true on "+route.name, member, route.path+"?continuation=true&offset=5", http.StatusBadRequest, apicode.PageTokenOffset)
			requireRefusal(t, 5, "offset=0+bad token on "+route.name, member, route.path+"?offset=0&page_token=not-a-token", http.StatusBadRequest, apicode.PageTokenOffset)
		}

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

		for _, route := range routes {
			list := lists[route.path]
			ghost := continuation.Token{ID: uuid.New(), Place: list.token.Place, Expires: list.token.Expires}
			requireRefusal(t, 8, "unknown live id on "+route.name, member, continuationReplaceToken(t, list.target, list.token, ghost), http.StatusBadRequest, apicode.PageTokenInvalid)
		}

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

		for _, route := range routes {
			list := lists[route.path]
			later := list.token
			later.Expires = list.token.Expires.Add(time.Minute)
			requireRefusal(t, 10, "mismatched future expiry on "+route.name, member, continuationReplaceToken(t, list.target, list.token, later), http.StatusBadRequest, apicode.PageTokenInvalid)
		}

		issuesTok, paTok := lists[issuesPath].token.Encode(), lists[paPath].token.Encode()
		requireRefusal(t, 11, "issues token on project route", member, paPath+"?limit=40&page_token="+issuesTok, http.StatusBadRequest, apicode.PageTokenInvalid)
		requireRefusal(t, 11, "project token on issues route", member, issuesPath+"?limit=40&page_token="+paTok, http.StatusBadRequest, apicode.PageTokenInvalid)
		requireRefusal(t, 11, "PA token on PB route", member, pbPath+"?limit=40&page_token="+paTok, http.StatusBadRequest, apicode.PageTokenInvalid)

		for _, route := range routes {
			list := lists[route.path]
			for _, place := range []uint32{0, uint32(list.total), uint32(list.total) + 1} {
				bad := list.token
				bad.Place = place
				requireRefusal(t, 12, fmt.Sprintf("place %d on %s", place, route.name), member,
					continuationReplaceToken(t, list.target, list.token, bad), http.StatusBadRequest, apicode.PageTokenInvalid)
			}
		}

		for _, route := range routes {
			list := lists[route.path]
			requireRefusal(t, 13, "other owner on "+route.name, owner, list.target, http.StatusBadRequest, apicode.PageTokenCaller)
			requireRefusal(t, 13, "other owner with changed filter on "+route.name, owner, continuationTargetWith(t, list.target, "status", "todo"), http.StatusBadRequest, apicode.PageTokenCaller)
			for _, place := range []uint32{uint32(list.total), uint32(list.total) + 1} {
				past := list.token
				past.Place = place
				requireRefusal(t, 13, fmt.Sprintf("other owner at place %d of %d on %s", place, list.total, route.name), owner,
					continuationReplaceToken(t, list.target, list.token, past), http.StatusBadRequest, apicode.PageTokenCaller)
			}
		}
		requireRefusal(t, 13, "issues token on project route from another caller", owner, paPath+"?limit=40&page_token="+issuesTok, http.StatusBadRequest, apicode.PageTokenCaller)

		for _, route := range routes {
			list := firstPage(t, member, route.path, "status=done&status=todo&limit=5")
			tok := list.token.Encode()
			for _, place := range []uint32{uint32(list.total), uint32(list.total) + 1} {
				past := list.token
				past.Place = place
				requireRefusal(t, 14, fmt.Sprintf("another filter at place %d of %d on %s", place, list.total, route.name), member,
					route.path+"?status=done&status=backlog&limit=5&page_token="+past.Encode(), http.StatusBadRequest, apicode.PageTokenFilters)
			}
			for _, q := range []string{"status=done&status=backlog", "status=done&status=todo&moved=true", "status=todo&status=done", "status=done&status=todo&sort=rank"} {
				requireRefusal(t, 14, q+" on "+route.name, member, route.path+"?"+q+"&limit=5&page_token="+tok, http.StatusBadRequest, apicode.PageTokenFilters)
			}
		}

		for _, route := range routes {
			list := lists[route.path]
			before := continuationTablesDigest(t, database)
			with := sendAs(t, member, http.MethodGet, list.target+"&continuation=true", "")
			without := sendAs(t, member, http.MethodGet, list.target, "")
			withPage := builtPage(t, "row 17 with", with)
			withoutPage := builtPage(t, "row 17 without", without)
			if !slices.Equal(withPage.keys(), withoutPage.keys()) || *withPage.Total != *withoutPage.Total || withPage.Offset != withoutPage.Offset ||
				!slices.Equal(with.header.Values("Link"), without.header.Values("Link")) {
				t.Fatalf("row 17 on %s: with continuation=true differed from without", route.name)
			}
			if after := continuationTablesDigest(t, database); after != before {
				t.Fatalf("row 17 on %s wrote to continuation tables", route.name)
			}
		}

		pbList := firstPage(t, member, pbPath, "limit=5")
		allList := firstPage(t, member, issuesPath, "limit=3")
		secondAns := sendAs(t, member, http.MethodGet, allList.target, "")
		builtPage(t, "row 15 second page before access loss", secondAns)
		thirdTarget, _ := continuationNextTarget(t, "row 15 second page before access loss", secondAns)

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

		requireRefusal(t, 15, "next page after access loss", member, thirdTarget, http.StatusGone, apicode.PageTokenExpired)
		elsewhereTok := continuation.Token{ID: allList.token.ID, Place: uint32(elsewhere), Expires: allList.token.Expires}
		requireRefusal(t, 15, "page holding no PB issues after access loss", member,
			continuationReplaceToken(t, allList.target, allList.token, elsewhereTok), http.StatusGone, apicode.PageTokenExpired)
		requireRefusal(t, 15, "already-read page after access loss", member, allList.target, http.StatusGone, apicode.PageTokenExpired)
		requireRefusal(t, 15, "next page again later after access loss", member, thirdTarget, http.StatusGone, apicode.PageTokenExpired)

		for _, route := range routes {
			fresh := firstPage(t, member, route.path, "limit=3")
			if fresh.token.ID == allList.token.ID {
				t.Fatalf("row 16 on %s reused the 410 continuation id %s", route.name, fresh.token.ID)
			}
		}

		requireRefusal(t, 18, "project route token after losing project", member, pbList.target, http.StatusNotFound, apicode.ProjectNotFound)
	})

	once("capture access-log lines for first, later, last, 400 and 410", func(t *testing.T) {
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
}
