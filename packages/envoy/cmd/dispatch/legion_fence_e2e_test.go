package main

// legion_fence_e2e_test.go holds the Legion fence and role-holder revisions to the served binary
// (TestTheServedFenceRefusesADeposedDaemonsWrites and TestTheServedRoleHolderSetIsRevised). Each
// test starts envoy-dispatch as
// cmdtest.Build makes it (startDispatchProcessWith) on a Postgres database of its own, with the
// secrets broker's introspection stood in by ciphertokentest's stub, which answers each project's
// daemon token as the broker mints one (session legion-daemon:<project>, the scope legion-status,
// the project scope named with that one project), and with each daemon request signed by the key
// that token is bound to (ciphertokentest.NewCaller), as the daemon's client signs it.
// internal/dispatch/api's tests hold the same rules to the handler in process; these hold them to
// the binary, its settings, its own pool, its file store and its /metrics.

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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// The fixture projects: servedFenceA, whose daemon writes; servedFenceB, a project whose issue
// that daemon writes too; servedFenceC, a project with no fence.
const (
	servedFenceA = "FENCEA"
	servedFenceB = "FENCEB"
	servedFenceC = "FENCEC"
)

// servedFenceOrigin is the origin the served process names as its own (DISPATCH_SERVER_URL), which
// each proof names in its htu: with one origin the verifier checks a proof against it whatever
// address the request reached (ciphertoken's atOrigin), so the test reaches the process at its
// loopback port.
const servedFenceOrigin = "http://dispatch.fence.example"

// servedFenceBucket is the bucket the process stores uploads in (DISPATCH_FILE_STORE_BUCKET), the
// fake S3 of filestest.ServeS3.
const servedFenceBucket = "example-fence-files"

// servedFenceWriteTables is every table the daemon writes of TestTheServedFenceRefusesADeposedDaemonsWrites
// store their own rows in, as a diff of every table of the database around each of them at
// FENCEA/2 reads: the issue and its events, the role-holder set with its revision and its
// project's mark, the project's gated steps, a document and its versions with what its settlement
// owes and records, a message and its blocks, an Idempotency-Key's row, and the fence itself. It
// leaves out the indexes and cursors the process's background passes keep (search_*, the
// document blocks and their search, text_trees, the node and tuple store, embeddings,
// issue_facts_cursor, event_horizon), which follow what committed before a request and so move
// between two reads of a refused one; each is derived from a row this list holds. dpop_proofs,
// where each request's spent proof is recorded before any refusal, is the caller's own
// bookkeeping and not the write's.
var servedFenceWriteTables = []string{
	"artifact_versions", "artifacts", "doc_pending_authors", "doc_settlements_pending", "document_edit_notices",
	"events", "issue_role_holder_revisions", "issue_role_holders", "issues", "legion_fences", "message_block_state",
	"message_blocks", "messages", "project_role_holder_marks", "projects", "request_keys",
}

// servedFence is one envoy-dispatch the fence's served tests drive: its database, the stub broker
// that answers each project's daemon token, the key every daemon token is bound to, and the fake
// bucket its uploads go to (nil for a process with no file store).
type servedFence struct {
	process  *dispatchProcess
	database *store.Store
	broker   *ciphertokentest.StubBroker
	daemon   *ciphertokentest.Caller
	bucket   *filestest.S3
}

// newServedFence is a servedFence on database with no process yet: a stub broker that answers the
// daemon token of each fixture project (servedDaemonToken), each bound to one key of the daemon's.
func newServedFence(t *testing.T, database *store.Store) *servedFence {
	t.Helper()
	served := &servedFence{database: database, broker: ciphertokentest.NewStubBroker(t), daemon: ciphertokentest.NewCaller(t)}
	for _, project := range []string{servedFenceA, servedFenceB, servedFenceC} {
		served.broker.Says(servedDaemonToken(project), servedDaemonAnswer(served.daemon.JKT(), project))
	}
	return served
}

// settings are what a process of this build takes to judge the daemon's broker tokens as
// production does: its own origin, which each proof names, the stub broker with an account token
// of Dispatch's own, and DISPATCH_LEGION_STATUS_SCOPE on.
func (s *servedFence) settings(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"DISPATCH_SERVER_URL":                       servedFenceOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                s.broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", "the-served-fence-account-token\n"),
		"DISPATCH_LEGION_STATUS_SCOPE":              "on",
	}
}

// startServedFence starts envoy-dispatch on a database of its own with the settings of a
// servedFence and a settle delay of an hour, so a document settles only when a write settles it.
// With bucket it stores uploads in that fake S3: the process's environment is built from a map
// (startDispatchProcessWith), so each AWS variable filestest.PointSDKAt set in the test's own
// environment is passed in it.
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

// servedDaemonToken is the token the stub broker answers as project's daemon's own.
func servedDaemonToken(project string) string { return "the-served-daemon-token-of-" + project }

// servedDaemonAnswer is the broker's answer for project's daemon's own token bound to jkt, as the
// broker mints it for the daemon's account entry: the fixed session legion-daemon:<project>, the
// entry's person, the project scope named with project alone, and the scope legion-status alone.
func servedDaemonAnswer(jkt, project string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active: true, Session: ciphertoken.LegionDaemonSessionPrefix + project, Person: dispatchTestLogin,
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project}, Scope: ciphertoken.ScopeLegionStatus,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: jkt,
	}
}

// servedDaemonActor is the actor project's daemon names in a body, as its client names it.
func servedDaemonActor(project string) map[string]string {
	return map[string]string{"kind": "session", "id": ciphertoken.LegionDaemonSessionPrefix + project}
}

// daemonWrite sends method path with body as project's daemon: its own broker token with a fresh
// proof of its key, Legion-Epoch epoch where epoch is not empty, and header's other fields.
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

// raise raises project's fence to epoch at /api/v1 as project's daemon and fails unless it
// answers 200 with that fence.
func (s *servedFence) raise(t *testing.T, project string, epoch int64) {
	t.Helper()
	answer := s.daemonWrite(t, project, http.MethodPut, "/api/v1/projects/"+project+"/legion/fence", "", nil, encodedBody(t, map[string]any{"epoch": epoch}))
	var fence struct {
		Project string `json:"project"`
		Epoch   int64  `json:"epoch"`
	}
	if err := json.Unmarshal(answer.body, &fence); err != nil || answer.status != http.StatusOK || fence.Project != project || fence.Epoch != epoch {
		t.Fatalf("the raise of %s's fence to %d by its daemon answered %s (%v), want 200 with the fence at %d", project, epoch, answer, err, epoch)
	}
}

// fenceChecks is each series of envoy_dispatch_legion_fence_checks_total on the process's own
// /metrics, by "<check>/<outcome>"; a series no check has reached is absent, which reads as 0.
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

// requireChecksMoved fails unless each series of the checks counter moved from before by moved,
// and every other series by nothing: check="request" by one for the request under
// its outcome, and check="transaction" by one for each transaction of a passed daemon write that
// wrote.
func (s *servedFence) requireChecksMoved(t *testing.T, what string, before, moved map[string]int64) {
	t.Helper()
	after := s.fenceChecks(t)
	series := maps.Clone(moved)
	for name := range after {
		series[name] += 0
	}
	for _, name := range slices.Sorted(maps.Keys(series)) {
		if got := after[name] - before[name]; got != moved[name] {
			t.Errorf("%s: envoy_dispatch_legion_fence_checks_total %s moved by %d, want %d", what, name, got, moved[name])
		}
	}
}

// fingerprint hashes every row of each table of servedFenceWriteTables, in one statement, so a test
// can tell a request stored nothing: no row inserted, updated or deleted.
func (s *servedFence) fingerprint(t *testing.T) map[string]string {
	t.Helper()
	digests := make([]string, 0, len(servedFenceWriteTables))
	for _, table := range servedFenceWriteTables {
		digests = append(digests, fmt.Sprintf(
			`select '%s' as name, (select count(*) || ':' || coalesce(md5(string_agg(t::text, ',' order by t::text)), '') from %s t) as digest`,
			table, pgx.Identifier{table}.Sanitize()))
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
	if err := rows.Err(); err != nil {
		t.Fatalf("fingerprint the writes' tables: %v", err)
	}
	return fingerprint
}

// requireNothingStored fails for each table whose rows differ from before, and for each object the
// bucket was asked to store since its requests numbered puts.
func (s *servedFence) requireNothingStored(t *testing.T, what string, before map[string]string, puts int) {
	t.Helper()
	after := s.fingerprint(t)
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if before[table] != after[table] {
			t.Errorf("%s changed the rows of %s", what, table)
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

// bucketRequests is how many requests the bucket has answered, 0 for a process with none.
func (s *servedFence) bucketRequests() int {
	if s.bucket == nil {
		return 0
	}
	return len(s.bucket.Requests())
}

// issueStatus is the stored status of issue.
func (s *servedFence) issueStatus(t *testing.T, issue string) string {
	t.Helper()
	var status string
	if err := s.database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", issue, err)
	}
	return status
}

// count answers query, a count(*) of args.
func (s *servedFence) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.database.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// servedFenceRefusal is one Legion-Epoch a write of FENCEA's daemon is refused at once FENCEA's
// fence stands at 2: its value ("" sends no header), the answer, and the outcome the request check
// counts it under.
type servedFenceRefusal struct {
	epoch   string
	status  int
	code    string
	outcome string
}

// servedFenceRefusals are the refused Legion-Epoch cases: an epoch below the fence and no header,
// STALE_EPOCH; an epoch above it, EPOCH_NOT_RAISED; and another project's epoch, 0, a sign, no
// number and no slash, EPOCH_INPUT.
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

// describeEpoch is a Legion-Epoch as a failure names it.
func describeEpoch(epoch string) string {
	if epoch == "" {
		return "no " + contracts.LegionEpochHeader
	}
	return contracts.LegionEpochHeader + " " + epoch
}

// servedDaemonWrite is one write of FENCEA's daemon that TestTheServedFenceRefusesADeposedDaemonsWrites
// sends at each refusal of servedFenceRefusals and then at FENCEA/2.
type servedDaemonWrite struct {
	name string
	// send sends the write at Legion-Epoch epoch, "" for none.
	send func(t *testing.T, epoch string) httpAnswer
	// status is the answer of the write at FENCEA/2, as the route answers it today.
	status int
	// transactions is how many transactions that write commits that wrote, each checked again
	// before its COMMIT and counted check="transaction" outcome="passed".
	transactions int64
	// unstored fails unless what the write stores is still absent, after a refusal named what;
	// the fingerprint holds every other row.
	unstored func(t *testing.T, what string)
	// stored fails unless the write at FENCEA/2 stored what it writes, so the refusals' checks are
	// of a write that would store something.
	stored func(t *testing.T, answer httpAnswer)
}

// TestTheServedFenceRefusesADeposedDaemonsWrites tests the served binary's fence enforcement:
// FENCEA's daemon raises its fence to 2, and then each of its writes, a role-holder set, a status
// PATCH, a close PATCH of an issue whose spec holds a person's live edit
// that only a settlement versions, a keyed message POST at /api/v2, an upload of a file, a
// gated-steps PUT that changes nothing and a status PATCH of an issue of FENCEB, whose fence stands
// at 5, is sent at FENCEA/1 and with no header (409 STALE_EPOCH), at FENCEA/3 (409
// EPOCH_NOT_RAISED), and at FENCEB/2, FENCEA/0, FENCEA/-1, FENCEA/x and FENCEA2 (400 EPOCH_INPUT).
// After each refusal every row of the tables the writes store in is as it stood before the write's
// first refusal (servedFenceWriteTables: the business rows, request_keys and the document versions
// among them), the bucket was asked to store no object, and each write's own rows, read by name,
// are absent: no tester, no status, no new version of the spec and its settlement still owed, no
// row of the message's key, no object or version of the refused bytes. A control upload first shows
// that an upload's object does reach the bucket. Then each is sent at FENCEA/2 and answers as today,
// storing what it writes, the FENCEB issue's status among them: the writer's fence decides, not the
// fence of the issue's project. A daemon of FENCEC, which has no fence, has a write at FENCEC/1
// refused 409 EPOCH_NOT_RAISED and its write with no header stored, and a person's write that
// carries FENCEA/1 is stored. Around each request /metrics is read: envoy_dispatch_legion_fence_checks_total
// moves by one under check="request" and the request's outcome, by one under check="transaction"
// outcome="passed" for each transaction of a passed daemon write that wrote, and by nothing else; a
// raise moves it by nothing.
func TestTheServedFenceRefusesADeposedDaemonsWrites(t *testing.T) {
	// Not parallel: filestest.ServeS3 points the process's AWS SDK at its bucket with t.Setenv.
	served := startServedFence(t, filestest.ServeS3(t, servedFenceBucket))
	process := served.process
	for _, project := range []string{servedFenceA, servedFenceB, servedFenceC} {
		process.createProject(t, project, "The fence's project "+project)
	}
	daemonIssue, _ := process.createIssueIn(t, servedFenceA, "Written by a deposed daemon", "The work.\n")
	// The close's issue's spec holds a person's live edit that only a settlement versions, and
	// under the hour's delay only a write settles it: the close is that write, so a refused close
	// that settled would leave a new version of it.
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
			`select coalesce((select session from issue_role_holders where issue_key = $1 and role = 'tester'), '')`, issue).Scan(&session); err != nil {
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
			send:         write(http.MethodPut, "/api/v1/issues/"+daemonIssue+"/role-holders", nil, map[string]any{"holders": []map[string]string{{"role": "tester", "session": "ses-a-deposed-tester"}}, "actor": actor}),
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
			before, puts := served.fingerprint(t), served.bucketRequests()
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
		before, checks := served.fingerprint(t), served.fenceChecks(t)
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

// TestTheServedRoleHolderSetIsRevised checks role-holder revisions on the served binary, at
// /api/v1 and at /api/v2,
// each on an issue of its own, written by FENCEA's daemon on its own broker token: a set never
// written reads revision 0; a PUT of new pairs that names no revision is stored with a higher one,
// and the revision it answers is the one a read gives; a PUT of the stored pairs leaves it; a PUT
// that names the stored revision as expected_revision is stored with a higher one; a PUT that names
// an older one answers 409 ROLE_HOLDERS_CHANGED and stores nothing, with other pairs and with the
// stored pairs both; two PUTs sent at once, each naming one revision, queued behind the issue's
// owner lock the test holds, give one stored set and one 409 ROLE_HOLDERS_CHANGED; and a change of
// a pair by a statement on issue_role_holders that names no revision, as the build before this one
// writes, raises the revision. At /api/v2, a PUT of the set by session
// (/api/v2/issues/{key}/role-holder-session-set) that leaves the per-role pairs leaves the revision,
// and one that changes them raises it, as a read of the per-role set gives it.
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
			path := fmt.Sprintf(route.path, issue)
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
				return served.daemonWrite(t, servedFenceA, http.MethodPut, path, "", nil, encodedBody(t, body))
			}
			// stores sends the PUT, requires that it stored holders, and answers the revision it
			// answered, which must be the one a read of the set gives.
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

			// Both PUTs wait on the issue's owner lock, which the test holds, so each reads the set
			// only once the lock is let go, one after the other.
			holder := lockIssue(t, served.database, issue)
			sets := [][]map[string]string{third, first}
			answers := make([]httpAnswer, len(sets))
			failures := make([]error, len(sets))
			var sent sync.WaitGroup
			for index, set := range sets {
				body := encodedBody(t, map[string]any{"holders": set, "actor": servedDaemonActor(servedFenceA), "expected_revision": stored})
				signed := served.daemon.Signed(t, http.MethodPut, servedFenceOrigin+path, servedDaemonToken(servedFenceA))
				header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
				sent.Go(func() { answers[index], failures[index] = served.process.trySend(http.MethodPut, path, body, header) })
			}
			storetest.WaitForLockWaiters(t, holder, len(sets))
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

			// The publication of the build before this one, which knows no revision: a statement that
			// changes a pair.
			if _, err := served.database.Pool.Exec(context.Background(),
				`update issue_role_holders set session = 'ses-changed-by-an-earlier-build' where issue_key = $1 and role = $2`, issue, pairs[0]["role"]); err != nil {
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
		// perRole reads the per-role set: its revision and its pairs, each "role=session".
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

		// A second session of the tester's role whose claim does not work the step, and claims on the
		// two holders the per-role set names: the set by session changes, its fold does not.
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

		// The tester's step moves to the second session: the per-role pair of the tester changes.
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

// sortedRoleHolders is holders sorted by role, as the comparisons read a set.
func sortedRoleHolders(holders []map[string]string) []map[string]string {
	return slices.SortedFunc(slices.Values(holders), func(a, b map[string]string) int { return strings.Compare(a["role"], b["role"]) })
}
