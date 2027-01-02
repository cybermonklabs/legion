package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const (
	servedFenceA = "FENCEA"
	servedFenceB = "FENCEB"
	servedFenceC = "FENCEC"
)

const servedFenceOrigin = "http://dispatch.fence.example"

const servedFenceBucket = "example-fence-files"

var servedFenceWriteTables = []string{
	"artifact_versions", "artifacts", "comment_block_state", "comment_blocks", "comment_deliveries", "comments", "delivery_rank_issue_revisions",
	"delivery_rank_order_wakes", "delivery_rank_project_revisions", "doc_pending_authors",
	"doc_settlements_pending", "document_edit_notices", "events", "issue_role_holder_revisions",
	"issue_role_session_holders", "issues", "legion_fences", "projects", "request_keys",
}

type servedFence struct {
	process  *dispatchProcess
	database *store.Store
	broker   *ciphertokentest.StubBroker
	daemon   *ciphertokentest.Caller
	bucket   *filestest.S3
}

func newServedFence(t *testing.T, database *store.Store) *servedFence {
	t.Helper()
	served := &servedFence{database: database, broker: ciphertokentest.NewStubBroker(t), daemon: ciphertokentest.NewCaller(t)}
	for _, project := range []string{servedFenceA, servedFenceB, servedFenceC} {
		served.broker.Says(servedDaemonToken(project), servedDaemonAnswer(served.daemon.JKT(), project))
	}
	return served
}

func (s *servedFence) settings(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"DISPATCH_SERVER_URL":                       servedFenceOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                s.broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", "the-served-fence-account-token\n"),
	}
}

func startServedFence(t *testing.T, bucket *filestest.S3) *servedFence {
	t.Helper()
	served := newServedFence(t, storetest.Open(t))
	served.bucket = bucket
	env := served.settings(t)
	if bucket != nil {
		env["DISPATCH_FILE_STORE_BUCKET"] = servedFenceBucket
		for _, entry := range os.Environ() {
			if name, value, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "AWS_") {
				env[name] = value
			}
		}
	}
	served.process = startDispatchProcessWith(t, served.database.Pool.Config().ConnString(), dispatchOptions{SettleDelay: time.Hour, Env: env})
	served.process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", served.process.Output.String())
		}
	})
	return served
}

func servedDaemonToken(project string) string { return "the-served-daemon-token-of-" + project }

func servedDaemonAnswer(jkt, project string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active: true, Session: cipheroauth.LegionDaemonSessionPrefix + project, Person: dispatchTestLogin,
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{project}, Scope: cipheroauth.ScopeLegionStatus,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID, Thumbprint: jkt,
	}
}

func servedDaemonActor(project string) map[string]string {
	return map[string]string{"kind": "session", "id": cipheroauth.LegionDaemonSessionPrefix + project}
}

func (s *servedFence) daemonWrite(t *testing.T, project, method, path, epoch string, header http.Header, body string) httpAnswer {
	t.Helper()
	signed := s.daemon.Signed(t, method, servedFenceOrigin+path, servedDaemonToken(project))
	sent := http.Header{}
	for name, values := range header {
		sent[name] = values
	}
	sent.Set("Authorization", signed.Header.Get("Authorization"))
	sent.Set("DPoP", signed.Header.Get("DPoP"))
	if epoch != "" {
		sent.Set(contracts.LegionEpochHeader, epoch)
	}
	return s.process.send(t, method, path, body, sent)
}

func (s *servedFence) raise(t *testing.T, project string, epoch int64) {
	t.Helper()
	answer := s.daemonWrite(t, project, http.MethodPut, "/api/v2/projects/"+project+"/legion/fence", "", nil, encodedBody(t, map[string]any{"epoch": epoch}))
	var fence struct {
		Project string `json:"project"`
		Epoch   int64  `json:"epoch"`
	}
	if err := json.Unmarshal(answer.body, &fence); err != nil || answer.status != http.StatusOK || fence.Project != project || fence.Epoch != epoch {
		t.Fatalf("the raise of %s's fence to %d by its daemon answered %s (%v), want 200 with the fence at %d", project, epoch, answer, err, epoch)
	}
}

func (s *servedFence) fenceChecks(t *testing.T) map[string]int64 {
	t.Helper()
	const metric = "envoy_dispatch_legion_fence_checks_total"
	scrape := s.process.send(t, http.MethodGet, "/metrics", "", nil)
	if scrape.status != http.StatusOK {
		t.Fatalf("GET /metrics answered %s", scrape)
	}
	counts := map[string]int64{}
	for line := range strings.Lines(string(scrape.body)) {
		labels, found := strings.CutPrefix(strings.TrimSpace(line), metric+"{")
		if !found {
			continue
		}
		labels, value, ok := strings.Cut(labels, "} ")
		count, err := strconv.ParseInt(value, 10, 64)
		if !ok || err != nil {
			t.Fatalf("read the sample %q of %s: %v", line, metric, err)
		}
		named := map[string]string{}
		for label := range strings.SplitSeq(labels, ",") {
			name, quoted, _ := strings.Cut(label, "=")
			named[name] = strings.Trim(quoted, `"`)
		}
		counts[named["check"]+"/"+named["outcome"]] = count
	}
	return counts
}

func (s *servedFence) requireChecksMoved(t *testing.T, what string, before, moved map[string]int64) {
	t.Helper()
	after := s.fenceChecks(t)
	series := maps.Clone(after)
	maps.Copy(series, moved)
	for _, name := range slices.Sorted(maps.Keys(series)) {
		if got := after[name] - before[name]; got != moved[name] {
			t.Errorf("%s: envoy_dispatch_legion_fence_checks_total %s moved by %d, want %d", what, name, got, moved[name])
		}
	}
}

func (s *servedFence) fingerprint(t *testing.T) map[string]string {
	t.Helper()
	digests := make([]string, 0, len(servedFenceWriteTables))
	for _, table := range servedFenceWriteTables {
		rows := pgx.Identifier{table}.Sanitize() + " t"
		switch table {
		case "comment_block_state":
			rows = `(select to_jsonb(s) - array['owed_at', 'windows_owed_at'] as written from comment_block_state s) t`
		case "artifact_versions":
			rows = `(select to_jsonb(v) - 'search' as written from artifact_versions v) t`
		}
		digests = append(digests, fmt.Sprintf(
			`select '%s' as name, (select count(*) || ':' || coalesce(md5(string_agg(t::text, ',' order by t::text)), '') from %s) as digest`,
			table, rows))
	}
	rows, err := s.database.Pool.Query(context.Background(), strings.Join(digests, " union all "))
	if err != nil {
		t.Fatalf("fingerprint the writes' tables: %v", err)
	}
	fingerprint := map[string]string{}
	for rows.Next() {
		var name, digest string
		if err := rows.Scan(&name, &digest); err != nil {
			t.Fatalf("fingerprint the writes' tables: %v", err)
		}
		fingerprint[name] = digest
	}
	for _, table := range []string{"events", "projects"} {
		var held string
		if err := s.database.Pool.QueryRow(context.Background(), `select coalesce(string_agg(to_jsonb(t)::text, chr(10) order by to_jsonb(t)::text), '') from `+table+` t`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		fingerprint["rows of "+table] = held
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("fingerprint the writes' tables: %v", err)
	}
	return fingerprint
}

func (s *servedFence) fingerprintWithEveryOrderPublished(t *testing.T) map[string]string {
	t.Helper()
	waitForEveryOrderPublished(t, s.database)
	return s.fingerprint(t)
}

func (s *servedFence) requireNothingStored(t *testing.T, what string, before map[string]string, puts int) {
	t.Helper()
	after := s.fingerprint(t)
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if before[table] != after[table] {
			if !strings.HasPrefix(table, "rows of ") {
				t.Errorf("%s changed the rows of %s", what, table)
				continue
			}
			old, now := strings.Split(before[table], "\n"), strings.Split(after[table], "\n")
			for _, row := range old {
				if !slices.Contains(now, row) {
					t.Logf("CHANGED %s GONE %s", table, row)
				}
			}
			for _, row := range now {
				if !slices.Contains(old, row) {
					t.Logf("CHANGED %s NEW %s", table, row)
				}
			}
		}
	}
	if s.bucket != nil {
		for _, request := range s.bucket.Requests()[puts:] {
			if strings.HasPrefix(request, http.MethodPut+" ") {
				t.Errorf("%s stored an object in the bucket: %s", what, request)
			}
		}
	}
}

func (s *servedFence) bucketRequests() int {
	if s.bucket == nil {
		return 0
	}
	return len(s.bucket.Requests())
}

func (s *servedFence) issueStatus(t *testing.T, issue string) string {
	t.Helper()
	var status string
	if err := s.database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", issue, err)
	}
	return status
}

func (s *servedFence) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.database.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

type servedFenceRefusal struct {
	epoch   string
	status  int
	code    string
	outcome string
}

var servedFenceRefusals = []servedFenceRefusal{
	{servedFenceA + "/1", http.StatusConflict, contracts.StaleEpochCode, "stale_epoch"},
	{"", http.StatusConflict, contracts.StaleEpochCode, "stale_epoch"},
	{servedFenceA + "/3", http.StatusConflict, contracts.EpochNotRaisedCode, "epoch_not_raised"},
	{servedFenceB + "/2", http.StatusBadRequest, apicode.EpochInput.Name(), "epoch_input"},
	{servedFenceA + "/0", http.StatusBadRequest, apicode.EpochInput.Name(), "epoch_input"},
	{servedFenceA + "/-1", http.StatusBadRequest, apicode.EpochInput.Name(), "epoch_input"},
	{servedFenceA + "/x", http.StatusBadRequest, apicode.EpochInput.Name(), "epoch_input"},
	{servedFenceA + "2", http.StatusBadRequest, apicode.EpochInput.Name(), "epoch_input"},
}

func describeEpoch(epoch string) string {
	if epoch == "" {
		return "no " + contracts.LegionEpochHeader
	}
	return contracts.LegionEpochHeader + " " + epoch
}

type servedDaemonWrite struct {
	name         string
	send         func(t *testing.T, epoch string) httpAnswer
	status       int
	transactions int64
	unstored     func(t *testing.T, what string)
	stored       func(t *testing.T, answer httpAnswer)
}

// TestTheServedFenceRefusesADeposedDaemonsWrites tests the served binary's fence enforcement:
// FENCEA's daemon raises its fence to 2, and then each of its writes, a role-holder set, a status
// PATCH, a close PATCH of an issue whose spec holds a person's live edit that only a settlement
// versions, a keyed message POST at /api/v2, an upload of a file, a gated-steps PUT that changes
// nothing and a status PATCH of an issue of FENCEB, whose fence stands at 5, is sent at FENCEA/1
// and with no header (409 STALE_EPOCH), at FENCEA/3 (409 EPOCH_NOT_RAISED), and at FENCEB/2,
// FENCEA/0, FENCEA/-1, FENCEA/x and FENCEA2 (400 EPOCH_INPUT). After each refusal every row of each
// table servedFenceWriteTables lists (the business rows, request_keys, the document versions and the
// project orders asked for among them), less the two columns of comment_block_state that the served
// process's block-index pass sets and clears on its own schedule (owed_at, windows_owed_at) and the
// search words of a document version, which the process makes after the save, is as it stood before
// the write's first refusal, and the bucket was asked to store no object. The publisher stores the
// event of a project's order after the write that moved it has answered, so the rows to compare with
// are read once no order waits for it. Each write's own rows, read
// by name, are absent: no tester, no status, no new version of the spec and its settlement still
// owed, no row of the message's key, no object or version of the refused bytes. A control upload
// first shows that an upload's object does reach the bucket. Then each is sent at FENCEA/2 and
// answers 200 or 201, storing what it writes, the FENCEB issue's status among them: the writer's
// fence decides, not the fence of the issue's project. A daemon of FENCEC, which has no fence, has
// a write at FENCEC/1 refused 409 EPOCH_NOT_RAISED and its write with no header stored, a daemon
// write that no route serves answers 404 NO_ROUTE at FENCEA/2
// and stores nothing, and a person's write that carries FENCEA/1 is stored. Around each request /metrics is read:
// envoy_dispatch_legion_fence_checks_total moves by one under check="request" and the request's
// outcome, by one under check="transaction" outcome="passed" for each transaction of a passed
// daemon write that wrote, and by nothing else; a raise, and the write that no route serves, which
// no layer of a route reaches, move it by nothing.
//
//nolint:paralleltest // it sets environment variables for the whole process (filestest.ServeS3).
func TestTheServedFenceRefusesADeposedDaemonsWrites(t *testing.T) {
	served := startServedFence(t, filestest.ServeS3(t, servedFenceBucket))
	process := served.process
	for _, project := range []string{servedFenceA, servedFenceB, servedFenceC} {
		process.createProject(t, project, "The fence's project "+project)
	}
	daemonIssue, _ := process.createIssueIn(t, servedFenceA, "Written by a deposed daemon", "The work.\n")
	closeIssue, closeSpec := process.createIssueIn(t, servedFenceA, "Closed by a deposed daemon", "before")
	editor := process.openEditor(t, closeSpec, "before\n")
	waitForSettlementOwed(t, served.database, closeSpec, true)
	marked := settlementMarkedAt(t, served.database, closeSpec)
	replaceText(t, editor, "before", "after")
	waitForSettlementMarkedAfter(t, served.database, closeSpec, marked)
	uploadIssue, _ := process.createIssueIn(t, servedFenceA, "Given files by a deposed daemon", "The files.\n")
	otherIssue, _ := process.createIssueIn(t, servedFenceB, "Another project's work", "The other work.\n")
	unfencedIssue, _ := process.createIssueIn(t, servedFenceC, "A project with no fence", "The unfenced work.\n")
	personIssue, _ := process.createIssueIn(t, servedFenceA, "Moved by a person", "The person's work.\n")

	checks := served.fenceChecks(t)
	served.raise(t, servedFenceA, 2)
	served.raise(t, servedFenceB, 5)
	served.requireChecksMoved(t, "the raises of FENCEA to 2 and FENCEB to 5", checks, nil)

	actor := servedDaemonActor(servedFenceA)
	write := func(method, path string, header http.Header, body map[string]any) func(t *testing.T, epoch string) httpAnswer {
		return func(t *testing.T, epoch string) httpAnswer {
			t.Helper()
			return served.daemonWrite(t, servedFenceA, method, path, epoch, header, encodedBody(t, body))
		}
	}
	upload := func(content []byte) func(t *testing.T, epoch string) httpAnswer {
		return func(t *testing.T, epoch string) httpAnswer {
			t.Helper()
			body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "notes.bin"}, "notes.bin", "application/octet-stream", content)
			if err != nil {
				t.Fatalf("build the upload: %v", err)
			}
			return served.daemonWrite(t, servedFenceA, http.MethodPost, "/api/v1/issues/"+uploadIssue+"/artifacts", epoch,
				http.Header{"Content-Type": {bodyType}}, body.String())
		}
	}
	tester := func(t *testing.T, issue string) string {
		t.Helper()
		var session string
		if err := served.database.Pool.QueryRow(context.Background(),
			`select coalesce((select session from issue_role_session_holders where issue_key = $1 and role = 'tester'), '')`, issue).Scan(&session); err != nil {
			t.Fatalf("read the tester of %s: %v", issue, err)
		}
		return session
	}
	requireStatus := func(issue, want string) func(t *testing.T, what string) {
		return func(t *testing.T, what string) {
			t.Helper()
			if got := served.issueStatus(t, issue); got != want {
				t.Errorf("%s: %s's status is %q, want %q", what, issue, got, want)
			}
		}
	}
	daemonOpen, closeOpen, otherOpen := served.issueStatus(t, daemonIssue), served.issueStatus(t, closeIssue), served.issueStatus(t, otherIssue)
	const keyedMessage = "a-deposed-daemons-keyed-message"
	keyRows := func(t *testing.T) int {
		t.Helper()
		return served.count(t, `select count(*) from request_keys where idempotency_key = $1`, keyedMessage)
	}
	specVersion, _, _ := latestVersion(t, served.database, closeSpec)
	control, refused := []byte("the control upload of a daemon that is not deposed\n"), []byte("the bytes a deposed daemon uploads\n")
	objectHeld := func(content []byte) bool {
		_, _, held := served.bucket.Object(files.Key(files.SHA256(content)))
		return held
	}
	gatedSteps := func(t *testing.T) []string {
		t.Helper()
		var steps []string
		if err := served.database.Pool.QueryRow(context.Background(), `select gated_steps from projects where key = $1`, servedFenceA).Scan(&steps); err != nil {
			t.Fatalf("read FENCEA's gated steps: %v", err)
		}
		return steps
	}
	storedSteps := gatedSteps(t)

	writes := []servedDaemonWrite{
		{
			name:         "a role-holder set",
			send:         write(http.MethodPut, "/api/v2/issues/"+daemonIssue+"/role-holder-set", nil, map[string]any{"holders": []map[string]string{{"role": "tester", "session": "ses-a-deposed-tester"}}, "actor": actor}),
			status:       http.StatusOK,
			transactions: 1,
			unstored: func(t *testing.T, what string) {
				if got := tester(t, daemonIssue); got != "" {
					t.Errorf("%s: %s's tester is %q, want none", what, daemonIssue, got)
				}
			},
			stored: func(t *testing.T, _ httpAnswer) {
				if got := tester(t, daemonIssue); got != "ses-a-deposed-tester" {
					t.Errorf("the role-holder set at FENCEA/2 stored the tester %q, want ses-a-deposed-tester", got)
				}
			},
		},
		{
			name:         "a status PATCH",
			send:         write(http.MethodPatch, "/api/v1/issues/"+daemonIssue, nil, map[string]any{"status": "in_progress", "actor": actor}),
			status:       http.StatusOK,
			transactions: 1,
			unstored:     requireStatus(daemonIssue, daemonOpen),
			stored: func(t *testing.T, _ httpAnswer) {
				requireStatus(daemonIssue, "in_progress")(t, "the status PATCH at FENCEA/2")
			},
		},
		{
			name:         "a close PATCH of an issue whose spec owes a settlement",
			send:         write(http.MethodPatch, "/api/v1/issues/"+closeIssue, nil, map[string]any{"status": "done", "actor": actor}),
			status:       http.StatusOK,
			transactions: 2,
			unstored: func(t *testing.T, what string) {
				requireStatus(closeIssue, closeOpen)(t, what)
				if number, _, _ := latestVersion(t, served.database, closeSpec); number != specVersion {
					t.Errorf("%s: the spec's latest version is %d, want %d: the refused close settled it", what, number, specVersion)
				}
				if !settlementOwed(t, served.database, closeSpec) {
					t.Errorf("%s: the spec owes no settlement any more: the refused close settled it", what)
				}
			},
			stored: func(t *testing.T, _ httpAnswer) {
				requireStatus(closeIssue, "done")(t, "the close at FENCEA/2")
				if number, markdown, _ := latestVersion(t, served.database, closeSpec); number != specVersion+1 || strings.TrimSpace(markdown) != "after" {
					t.Errorf("the close at FENCEA/2 left the spec's latest version %d holding %q, want %d holding the edit's %q", number, markdown, specVersion+1, "after")
				}
			},
		},
		{
			name: "a keyed message POST at /api/v2",
			send: write(http.MethodPost, "/api/v2/issues/"+daemonIssue+"/messages", http.Header{contracts.IdempotencyKeyHeader: {keyedMessage}},
				map[string]any{"body": "A keyed notice of a deposed daemon."}),
			status:       http.StatusCreated,
			transactions: 1,
			unstored: func(t *testing.T, what string) {
				if rows := keyRows(t); rows != 0 {
					t.Errorf("%s: request_keys holds %d rows of the key %s, want none: the refusal claimed it", what, rows, keyedMessage)
				}
			},
			stored: func(t *testing.T, answer httpAnswer) {
				if answer.header.Get(contracts.IdempotencyKeyHeader) != keyedMessage || keyRows(t) != 1 {
					t.Errorf("the keyed message at FENCEA/2 echoed the key %q and request_keys holds %d rows of it, want the key echoed and one row: the refusals before it, under the same key, left it unclaimed",
						answer.header.Get(contracts.IdempotencyKeyHeader), keyRows(t))
				}
			},
		},
		{
			name:         "an upload of a file",
			send:         upload(refused),
			status:       http.StatusCreated,
			transactions: 1,
			unstored: func(t *testing.T, what string) {
				if objectHeld(refused) {
					t.Errorf("%s: the bucket holds the refused upload's object", what)
				}
				if named := served.count(t, `select count(*) from artifact_versions where sha256 = $1`, files.SHA256(refused)); named != 0 {
					t.Errorf("%s: %d document versions name the refused upload's bytes, want none", what, named)
				}
			},
			stored: func(t *testing.T, _ httpAnswer) {
				if !objectHeld(refused) {
					t.Errorf("the upload at FENCEA/2 left no object of its bytes in the bucket")
				}
			},
		},
		{
			name:     "a gated-steps PUT that changes nothing",
			send:     write(http.MethodPut, "/api/v1/projects/"+servedFenceA+"/gated-steps", nil, map[string]any{"steps": storedSteps, "actor": actor}),
			status:   http.StatusOK,
			unstored: func(*testing.T, string) {},
			stored: func(t *testing.T, _ httpAnswer) {
				if got := gatedSteps(t); !slices.Equal(got, storedSteps) {
					t.Errorf("the gated-steps PUT at FENCEA/2 left %v, want the stored %v", got, storedSteps)
				}
			},
		},
		{
			name:         "a status PATCH of an issue of FENCEB, whose fence stands at 5",
			send:         write(http.MethodPatch, "/api/v1/issues/"+otherIssue, nil, map[string]any{"status": "in_progress", "actor": actor}),
			status:       http.StatusOK,
			transactions: 1,
			unstored:     requireStatus(otherIssue, otherOpen),
			stored: func(t *testing.T, _ httpAnswer) {
				requireStatus(otherIssue, "in_progress")(t, "FENCEA's daemon's status PATCH of a FENCEB issue at FENCEA/2")
			},
		},
	}

	t.Run("the control upload, at FENCEA/2", func(t *testing.T) {
		checks := served.fenceChecks(t)
		if answer := upload(control)(t, servedFenceA+"/2"); answer.status != http.StatusCreated {
			t.Fatalf("the control upload at FENCEA/2 answered %s, want 201", answer)
		}
		served.requireChecksMoved(t, "the control upload", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1})
		if !objectHeld(control) {
			t.Fatalf("the control upload left no object of its bytes in the bucket, so the bucket's listing proves nothing of a refused one")
		}
	})

	for _, daemonWrite := range writes {
		t.Run(daemonWrite.name, func(t *testing.T) {
			before, puts := served.fingerprintWithEveryOrderPublished(t), served.bucketRequests()
			for _, refusal := range servedFenceRefusals {
				what := daemonWrite.name + " at " + describeEpoch(refusal.epoch)
				checks := served.fenceChecks(t)
				if answer := daemonWrite.send(t, refusal.epoch); answer.status != refusal.status || answer.code() != refusal.code {
					t.Errorf("%s answered %s, want %d %s", what, answer, refusal.status, refusal.code)
				}
				served.requireChecksMoved(t, what, checks, map[string]int64{"request/" + refusal.outcome: 1})
				served.requireNothingStored(t, what, before, puts)
				daemonWrite.unstored(t, what)
			}
			checks := served.fenceChecks(t)
			answer := daemonWrite.send(t, servedFenceA+"/2")
			if answer.status != daemonWrite.status {
				t.Fatalf("%s at FENCEA/2 answered %s, want %d", daemonWrite.name, answer, daemonWrite.status)
			}
			moved := map[string]int64{"request/passed": 1}
			if daemonWrite.transactions > 0 {
				moved["transaction/passed"] = daemonWrite.transactions
			}
			served.requireChecksMoved(t, daemonWrite.name+" at FENCEA/2", checks, moved)
			daemonWrite.stored(t, answer)
		})
	}

	t.Run("a daemon of FENCEC, which has no fence", func(t *testing.T) {
		patch := encodedBody(t, map[string]any{"status": "in_progress", "actor": servedDaemonActor(servedFenceC)})
		before, checks := served.fingerprintWithEveryOrderPublished(t), served.fenceChecks(t)
		if answer := served.daemonWrite(t, servedFenceC, http.MethodPatch, "/api/v1/issues/"+unfencedIssue, servedFenceC+"/1", nil, patch); answer.status != http.StatusConflict || answer.code() != contracts.EpochNotRaisedCode {
			t.Errorf("FENCEC's daemon's write at FENCEC/1 answered %s, want 409 %s", answer, contracts.EpochNotRaisedCode)
		}
		served.requireChecksMoved(t, "FENCEC's daemon's write at FENCEC/1", checks, map[string]int64{"request/epoch_not_raised": 1})
		served.requireNothingStored(t, "FENCEC's daemon's write at FENCEC/1", before, served.bucketRequests())
		checks = served.fenceChecks(t)
		if answer := served.daemonWrite(t, servedFenceC, http.MethodPatch, "/api/v1/issues/"+unfencedIssue, "", nil, patch); answer.status != http.StatusOK {
			t.Fatalf("FENCEC's daemon's write with no %s answered %s, want 200", contracts.LegionEpochHeader, answer)
		}
		served.requireChecksMoved(t, "FENCEC's daemon's write with no header", checks, map[string]int64{"request/unfenced": 1, "transaction/passed": 1})
		requireStatus(unfencedIssue, "in_progress")(t, "FENCEC's daemon's write with no header")
	})

	t.Run("a daemon write that no route serves", func(t *testing.T) {
		const what = "FENCEA's daemon's write that no route serves at FENCEA/2"
		before, puts, checks := served.fingerprintWithEveryOrderPublished(t), served.bucketRequests(), served.fenceChecks(t)
		reply := encodedBody(t, map[string]any{"actor": actor, "attempt": 1, "target": "session:ses-a-deposed-tester", "body": "A reply of a deposed daemon."})
		if answer := served.daemonWrite(t, servedFenceA, http.MethodPost, "/api/v2/comments/c-of-no-route/no-such-write", servedFenceA+"/2", nil, reply); answer.status != http.StatusNotFound || answer.code() != "NO_ROUTE" {
			t.Errorf("%s answered %s, want 404 NO_ROUTE", what, answer)
		}
		served.requireChecksMoved(t, what, checks, map[string]int64{})
		served.requireNothingStored(t, what, before, puts)
	})

	t.Run("a person's write that carries FENCEA/1", func(t *testing.T) {
		checks := served.fenceChecks(t)
		header := asUser(dispatchTestLogin)
		header.Set(contracts.LegionEpochHeader, servedFenceA+"/1")
		if answer := process.send(t, http.MethodPatch, "/api/v1/issues/"+personIssue, `{"status":"in_progress"}`, header); answer.status != http.StatusOK {
			t.Fatalf("the person's write at FENCEA/1 answered %s, want 200", answer)
		}
		served.requireChecksMoved(t, "the person's write at FENCEA/1", checks, map[string]int64{"request/ignored": 1})
		requireStatus(personIssue, "in_progress")(t, "the person's write at FENCEA/1")
	})
}

// TestTheServedRoleHolderSetIsRevised checks role-holder revisions on the served binary, read
// at /api/v1 and at /api/v2,
// each on an issue of its own, written by FENCEA's daemon on its own broker token: a set never
// written reads revision 0; a PUT of new pairs that names no revision is stored with a higher one,
// and the revision it answers is the one a read gives; a PUT of the stored pairs leaves it; a PUT
// that names the stored revision as expected_revision is stored with a higher one; a PUT that names
// an older one answers 409 ROLE_HOLDERS_CHANGED and stores nothing, with other pairs and with the
// stored pairs both; two PUTs sent at once, each naming one revision, queued behind the issue's
// owner lock the test holds, give one stored set and one 409 ROLE_HOLDERS_CHANGED; and a change of
// a pair by a statement on issue_role_session_holders that names no revision raises the revision.
// At /api/v2, a PUT of the set by session (/api/v2/issues/{key}/role-holder-session-set) that leaves
// the per-role pairs leaves the revision, and one that changes them raises it, as a read of the
// per-role set gives it.
func TestTheServedRoleHolderSetIsRevised(t *testing.T) {
	t.Parallel()
	served := startServedFence(t, nil)
	served.process.createProject(t, servedFenceA, "The fence's project "+servedFenceA)
	first := []map[string]string{{"role": "implementer", "session": "ses-implementer-1"}, {"role": "tester", "session": "ses-tester-1"}}
	second := []map[string]string{{"role": "implementer", "session": "ses-implementer-2"}, {"role": "tester", "session": "ses-tester-1"}}
	third := []map[string]string{{"role": "reviewer", "session": "ses-reviewer-3"}}

	for _, route := range []struct{ version, path string }{
		{"v1", "/api/v1/issues/%s/role-holders"},
		{"v2", "/api/v2/issues/%s/role-holder-set"},
	} {
		t.Run(route.version, func(t *testing.T) {
			issue, _ := served.process.createIssueIn(t, servedFenceA, "Held at "+route.version, "The work.\n")
			path, setPath := fmt.Sprintf(route.path, issue), "/api/v2/issues/"+issue+"/role-holder-set"
			type roleHolders struct {
				Holders []struct {
					Role    string `json:"role"`
					Session string `json:"session"`
				} `json:"holders"`
				Revision *int64 `json:"revision"`
			}
			decode := func(t *testing.T, what string, answer httpAnswer) (int64, []map[string]string) {
				t.Helper()
				var set roleHolders
				if err := json.Unmarshal(answer.body, &set); err != nil || answer.status != http.StatusOK || set.Revision == nil {
					t.Fatalf("%s answered %s (%v), want 200 with the set and its revision", what, answer, err)
				}
				pairs := make([]map[string]string, 0, len(set.Holders))
				for _, holder := range set.Holders {
					pairs = append(pairs, map[string]string{"role": holder.Role, "session": holder.Session})
				}
				return *set.Revision, sortedRoleHolders(pairs)
			}
			read := func(t *testing.T) (int64, []map[string]string) {
				t.Helper()
				return decode(t, "the read of "+issue+"'s set", served.process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin)))
			}
			put := func(t *testing.T, holders []map[string]string, expected ...int64) httpAnswer {
				t.Helper()
				body := map[string]any{"holders": holders, "actor": servedDaemonActor(servedFenceA)}
				if len(expected) > 0 {
					body["expected_revision"] = expected[0]
				}
				return served.daemonWrite(t, servedFenceA, http.MethodPut, setPath, "", nil, encodedBody(t, body))
			}
			stores := func(t *testing.T, what string, holders []map[string]string, expected ...int64) int64 {
				t.Helper()
				revision, pairs := decode(t, what, put(t, holders, expected...))
				read, stored := read(t)
				if read != revision {
					t.Errorf("%s answered revision %d, and a read of the set answers %d", what, revision, read)
				}
				if want := sortedRoleHolders(holders); !slices.EqualFunc(pairs, want, maps.Equal) || !slices.EqualFunc(stored, want, maps.Equal) {
					t.Errorf("%s answered %v, and the issue stores %v, want %v", what, pairs, stored, want)
				}
				return revision
			}
			sequence := func(t *testing.T) int64 {
				t.Helper()
				var last int64
				if err := served.database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue).Scan(&last); err != nil {
					t.Fatalf("read %s's sequence: %v", issue, err)
				}
				return last
			}

			if revision, pairs := read(t); revision != 0 || len(pairs) != 0 {
				t.Fatalf("a set never written reads revision %d with %v, want 0 with no pair", revision, pairs)
			}
			stored := stores(t, "the PUT of new pairs naming no revision", first)
			if stored <= 0 {
				t.Fatalf("the PUT of new pairs naming no revision answered revision %d, want one above 0", stored)
			}
			if again := stores(t, "the PUT of the stored pairs", first); again != stored {
				t.Errorf("the PUT of the stored pairs answered revision %d, want the stored %d", again, stored)
			}
			older := stored
			stored = stores(t, fmt.Sprintf("the PUT of other pairs naming the stored revision %d", older), second, older)
			if stored <= older {
				t.Fatalf("the PUT naming the stored revision %d answered revision %d, want a higher one", older, stored)
			}

			for _, attempt := range []struct {
				name    string
				holders []map[string]string
			}{
				{"other pairs", third},
				{"the stored pairs", second},
			} {
				what := fmt.Sprintf("a PUT of %s naming the older revision %d", attempt.name, older)
				last := sequence(t)
				if answer := put(t, attempt.holders, older); answer.status != http.StatusConflict || answer.code() != contracts.RoleHoldersChangedCode {
					t.Errorf("%s answered %s, want 409 %s", what, answer, contracts.RoleHoldersChangedCode)
				}
				if revision, pairs := read(t); revision != stored || !slices.EqualFunc(pairs, sortedRoleHolders(second), maps.Equal) {
					t.Errorf("after %s, the set reads revision %d with %v, want %d with %v", what, revision, pairs, stored, second)
				}
				if after := sequence(t); after != last {
					t.Errorf("%s moved %s's sequence from %d to %d, want no event", what, issue, last, after)
				}
			}

			holder := lockIssue(t, served.database, issue)
			sets := [][]map[string]string{third, first}
			answers := make([]httpAnswer, len(sets))
			failures := make([]error, len(sets))
			var sent sync.WaitGroup
			for index, set := range sets {
				body := encodedBody(t, map[string]any{"holders": set, "actor": servedDaemonActor(servedFenceA), "expected_revision": stored})
				signed := served.daemon.Signed(t, http.MethodPut, servedFenceOrigin+setPath, servedDaemonToken(servedFenceA))
				header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
				sent.Go(func() {
					answers[index], failures[index] = served.process.trySend(http.MethodPut, setPath, body, header)
				})
			}
			storetest.WaitForLockWaiters(t, holder, 1)
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatalf("let %s's owner lock go: %v", issue, err)
			}
			sent.Wait()
			kept := -1
			for index, answer := range answers {
				switch {
				case failures[index] != nil:
					t.Fatalf("the PUT of %v naming revision %d: %v", sets[index], stored, failures[index])
				case answer.status == http.StatusOK && kept >= 0:
					t.Fatalf("both PUTs naming revision %d stored: %s and %s", stored, answers[kept], answer)
				case answer.status == http.StatusOK:
					kept = index
				case answer.status != http.StatusConflict || answer.code() != contracts.RoleHoldersChangedCode:
					t.Errorf("the PUT of %v naming revision %d answered %s, want 200 or 409 %s", sets[index], stored, answer, contracts.RoleHoldersChangedCode)
				}
			}
			if kept < 0 {
				t.Fatalf("neither PUT naming revision %d stored: %s and %s", stored, answers[0], answers[1])
			}
			revision, pairs := read(t)
			if revision <= stored || !slices.EqualFunc(pairs, sortedRoleHolders(sets[kept]), maps.Equal) {
				t.Fatalf("after the two PUTs naming revision %d, the set reads revision %d with %v, want a higher one with %v, the set of the one that stored",
					stored, revision, pairs, sets[kept])
			}

			if _, err := served.database.Pool.Exec(context.Background(),
				`update issue_role_session_holders set session = 'ses-changed-by-a-statement' where issue_key = $1 and role = $2`, issue, pairs[0]["role"]); err != nil {
				t.Fatalf("change a pair of %s by a statement: %v", issue, err)
			}
			if after, _ := read(t); after <= revision {
				t.Errorf("after a statement changed a pair of %s, the set reads revision %d, want one above %d", issue, after, revision)
			}
		})
	}

	t.Run("v2 by session", func(t *testing.T) {
		issue, _ := served.process.createIssueIn(t, servedFenceA, "Held by session", "The work.\n")
		setPath := fmt.Sprintf("/api/v2/issues/%s/role-holder-set", issue)
		sessionPath := fmt.Sprintf("/api/v2/issues/%s/role-holder-session-set", issue)
		type holder struct {
			Role      string `json:"role"`
			Session   string `json:"session"`
			Claim     string `json:"claim,omitempty"`
			WorksStep bool   `json:"works_step,omitempty"`
		}
		type answered struct {
			Holders  []holder `json:"holders"`
			Revision *int64   `json:"revision"`
		}
		get := func(t *testing.T, path string) answered {
			t.Helper()
			answer := served.process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
			var set answered
			if err := json.Unmarshal(answer.body, &set); err != nil || answer.status != http.StatusOK {
				t.Fatalf("the read of %s answered %s (%v), want 200", path, answer, err)
			}
			return set
		}
		perRole := func(t *testing.T) (int64, []string) {
			t.Helper()
			set := get(t, setPath)
			if set.Revision == nil {
				t.Fatalf("the read of %s answered no revision", setPath)
			}
			pairs := make([]string, 0, len(set.Holders))
			for _, h := range set.Holders {
				pairs = append(pairs, h.Role+"="+h.Session)
			}
			slices.Sort(pairs)
			return *set.Revision, pairs
		}
		put := func(t *testing.T, path string, holders []holder) {
			t.Helper()
			body := encodedBody(t, map[string]any{"holders": holders, "actor": servedDaemonActor(servedFenceA)})
			if answer := served.daemonWrite(t, servedFenceA, http.MethodPut, path, "", nil, body); answer.status != http.StatusOK {
				t.Fatalf("the PUT of %v to %s answered %s, want 200", holders, path, answer)
			}
		}
		claim := func(role string) string { return legionclaim.RoleToken(strings.ToLower(servedFenceA), issue, role) }

		put(t, setPath, []holder{{Role: "implementer", Session: "ses-implementer-1"}, {Role: "tester", Session: "ses-tester-1"}})
		start, pairs := perRole(t)
		if want := []string{"implementer=ses-implementer-1", "tester=ses-tester-1"}; start <= 0 || !slices.Equal(pairs, want) {
			t.Fatalf("after the per-role PUT the set reads revision %d with %v, want one above 0 with %v", start, pairs, want)
		}

		kept := []holder{
			{Role: "implementer", Session: "ses-implementer-1", Claim: claim("implementer"), WorksStep: true},
			{Role: "tester", Session: "ses-tester-1", Claim: claim("tester"), WorksStep: true},
			{Role: "tester", Session: "ses-tester-2"},
		}
		put(t, sessionPath, kept)
		if stored := get(t, sessionPath); len(stored.Holders) != len(kept) {
			t.Fatalf("after the by-session PUT that keeps the fold, the set by session holds %v, want the %d holders it named", stored.Holders, len(kept))
		}
		if revision, pairs := perRole(t); revision != start || !slices.Equal(pairs, []string{"implementer=ses-implementer-1", "tester=ses-tester-1"}) {
			t.Errorf("after the by-session PUT that keeps the per-role pairs, the set reads revision %d with %v, want %d with the same pairs", revision, pairs, start)
		}

		moved := []holder{
			{Role: "implementer", Session: "ses-implementer-1", Claim: claim("implementer"), WorksStep: true},
			{Role: "tester", Session: "ses-tester-1"},
			{Role: "tester", Session: "ses-tester-2", Claim: claim("tester"), WorksStep: true},
		}
		put(t, sessionPath, moved)
		if revision, pairs := perRole(t); revision != start+1 || !slices.Equal(pairs, []string{"implementer=ses-implementer-1", "tester=ses-tester-2"}) {
			t.Errorf("after the by-session PUT that moves the tester's pair, the set reads revision %d with %v, want %d with tester=ses-tester-2", revision, pairs, start+1)
		}
	})
}

func sortedRoleHolders(holders []map[string]string) []map[string]string {
	return slices.SortedFunc(slices.Values(holders), func(a, b map[string]string) int { return strings.Compare(a["role"], b["role"]) })
}
