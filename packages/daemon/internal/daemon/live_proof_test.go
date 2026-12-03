// The harness this package's whole-daemon live proofs share: every *_live_test.go of this package
// that embeds liveProof, directly or through live_issue_proof_test.go's liveIssueProof, those that
// drive real Oh My Pi panes through liveAgentProof among them. The proofs that drive no agent and
// carry no build tag are ordinary tests of the package: CI's daemon-live job runs them by name,
// and admission_issues_live_test.go runs in the daemon-go job's `go test ./internal/daemon/` with
// the package's other tests. The proofs still built with `-tags e2e` build this file too, which is
// why it carries no build tag of its own.
//
// A driver embeds liveProof, which holds what every such proof needs before and around the daemon
// it boots: the configuration it boots with (newLiveProof takes the broker the package's other
// tests take, workflowNATS, and builds workflowConfig around it), the directory its logs go to
// (liveLogDir), the stand-ins for Dispatch and Envoy's listener, the store the daemon runs on, the
// seeding of a tree into the next free admission slots (admit), the reads and writes a step makes
// of them: the envelopes it publishes, the events it waits for the daemon to take, and the notices
// an issue's architect is told (architectNotices), and the daemon's own log as a step reads it
// back (recordingLog). What the driver keeps is what its own proof drives.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// liveLogDirEnv names the directory the logs of what a live proof runs go to, in a directory of
// each test's own (liveLogDir): the booted daemon's own log at debug, and the log of each process
// a driver starts beside it, such as a real Dispatch. CI's daemon-live job sets it under the
// runner's temporary directory and uploads it when the job fails. Unset, the daemon's log is
// dropped, as every other test in this package drops it.
const liveLogDirEnv = "LEGION_TEST_DAEMON_LOG_DIR"

// liveJob is the ci.yaml job that runs the whole-daemon proofs newLiveProof readies, and so the
// job a missing prerequisite of theirs names on GitHub Actions (testprereq.Require, and
// testdb.DSNFor for LEGION_TEST_PG_DSN).
const liveJob = "daemon-live"

// liveSettle is how long a step that must see nothing happen watches for it: what it must not see
// — the boot's sweep of merged pull requests, which runs behind the API, or a notice the outbox
// publishes after the fact that enqueued it commits — lands after the read that would otherwise
// end the step, so the step watches this long for it.
const liveSettle = 3 * time.Second

// composedRole is a role as prompts.Composer.Compose tells one composition from another: the
// role, and whether its issue is its tree's root, which only an architect's composition reads. It
// is false for every role but an architect.
type composedRole struct {
	role claim.Role
	root bool
}

// composedParts is, for each role it names, the parts of the composer's snapshot that
// prompts.Composer.Compose gives that role, in its order, as paths below the state directory's
// prompts/: at boot prompts.New writes shared/ from the role prompts the daemon embeds, and go/
// from the daemon's own parts. It is this package's one copy of the composer's lists, of which
// conflict_merger_live_test.go reads its merger's; the unit tests of internal/prompts hold the
// composer to their own.
var composedParts = map[composedRole][]string{
	{claim.RoleArchitect, true}:  {"shared/architect-root.md", "go/architect-root.md", "go/architect-common.md"},
	{claim.RoleArchitect, false}: {"shared/architect.md", "go/architect.md", "go/architect-common.md"},
	{claim.RolePlanner, false}:   {"shared/core/common.md", "shared/core/planner.md", "shared/mechanics/headless.md", "shared/planner.md", "go/planner.md", "go/worker-common.md"},
	{claim.RoleMerger, false}:    {"shared/mechanics/headless.md", "shared/merger.md", "go/merger.md", "go/worker-common.md"},
}

// liveProof is what a run of a live proof holds whatever it proves: the booted daemon, the
// configuration it was booted with, a JetStream client of the proof's broker, the Dispatch and
// Envoy listener stand-ins the steps read the daemon's own writes back from, and the daemon's own
// store, which seeds the fixture.
type liveProof struct {
	t       *testing.T
	cfg     config.Config
	d       *daemon
	js      jetstream.JetStream
	board   *liveDispatch
	notices *noticeListener
	st      *store.Store
	records record.Store
	project string
}

// newLiveProof is newLiveProofOn over the broker the package's other tests take (workflowNATS):
// the running server LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL name, or testnats' own
// container. It reads the PostgreSQL the daemon runs on first, as testConfig reads it again, so
// that on GitHub Actions a missing LEGION_TEST_PG_DSN fails the test naming liveJob, the job that
// gives it to these tests (testdb.DSNFor).
func newLiveProof(t *testing.T) liveProof {
	t.Helper()
	testdb.DSNFor(t, liveJob)
	return newLiveProofOn(t, workflowNATS(t))
}

// newLiveProofOn readies workflowConfig over natsURL for a driver to seed and boot: Dispatch and
// Envoy's listener answered by the run's own stand-ins, the stream the daemon's intake consumes,
// and the store opened and migrated. A driver whose proof needs more of the configuration sets it
// on cfg before it boots: nothing here reads more of it than the project and the store.
func newLiveProofOn(t *testing.T, natsURL string) liveProof {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	p := liveProof{t: t, cfg: cfg, board: newLiveDispatch(t, cfg.Project), notices: newNoticeListener(), records: record.NewStore()}
	p.cfg.DispatchURL = p.board.url
	envoyServer := httptest.NewServer(p.notices)
	t.Cleanup(envoyServer.Close)
	p.cfg.EnvoyURL = envoyServer.URL

	var err error
	if p.project, err = claim.ProjectToken(cfg.Project); err != nil {
		t.Fatal(err)
	}
	p.js = workflowJetStream(t, natsURL)
	testnats.CreateStream(t, p.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	ctx := context.Background()
	if p.st, err = store.Open(ctx, p.cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(p.st.Close)
	if _, err := p.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	return p
}

// log is where the booted daemon writes its own log: daemon.log in the test's log directory
// (liveLogDir), appended to across a restart, and nowhere when there is none.
func (p *liveProof) log() *slog.Logger {
	p.t.Helper()
	dir := liveLogDir(p.t)
	if dir == "" {
		return quietLogger()
	}
	path := filepath.Join(dir, "daemon.log")
	return slog.New(slog.NewTextHandler(evidenceFile(p.t, path), &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// turnStartRecorded is whether the store holds a start of token's turn at or after since, the
// moment a fake agent took just before it wrote that turn's agent_start. The store keeps
// LastTurnStart to the microsecond, so since is read at that precision too: a start stamped in
// the same microsecond is not taken for an earlier one. A read that fails answers false.
func (p *liveProof) turnStartRecorded(token claim.Token, since time.Time) bool {
	held, found, err := p.st.ReadClaim(context.Background(), token)
	return err == nil && found && !held.LastTurnStart.Before(since.Truncate(time.Microsecond))
}

// evidenceFile opens path, a file of the run's evidence, to append to, and closes it when the test
// ends: the daemon's own log, and the log of the Dispatch a driver starts beside it.
func evidenceFile(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open the evidence file %s: %v", path, err)
	}
	t.Cleanup(func() { file.Close() })
	return file
}

// liveLogDir is the test's own directory under the one liveLogDirEnv names, named for the test and
// made on first use, or "" when that variable is unset. A directory of each test's own keeps the
// logs of the several proofs one job runs apart, and finds a failed proof's by its name.
func liveLogDir(t *testing.T) string {
	t.Helper()
	root := os.Getenv(liveLogDirEnv)
	if root == "" {
		return ""
	}
	dir := filepath.Join(root, t.Name())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make the test's log directory %s: %v", dir, err)
	}
	return dir
}

// step runs one of the proof's steps between its `== name` and `ok name (<s>s)` lines, as the
// repository's live proofs print them.
func (p *liveProof) step(name string, body func()) {
	p.t.Helper()
	started := time.Now()
	fmt.Printf("== %s\n", name)
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

// note prints what a step drove or read, under its heading.
func (p *liveProof) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

// issue is key as GET /legion/v1/state shows it now.
func (p *liveProof) issue(key string) api.Issue {
	p.t.Helper()
	issue, ok := p.d.state().Issues[key]
	if !ok {
		p.t.Fatalf("the state records no issue %s", key)
	}
	return issue
}

// subjectRepo is liveRepo as a GitHub envelope's subject spells it.
func (p *liveProof) subjectRepo() string {
	return strings.ReplaceAll(liveRepo, "/", ".")
}

// publish puts one Envoy envelope from source on the stream the daemon consumes, and returns its
// event id. The event id carries the run's own project, since a processed event is deduplicated by
// its id across the shared database, and a proof's runs share one.
func (p *liveProof) publish(subject, source, eventID, payload string) string {
	p.t.Helper()
	eventID = p.cfg.Project + "-" + eventID
	envelope, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": source, "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": payload, "trace_id": eventID,
	})
	if err != nil {
		p.t.Fatalf("encode the %s envelope: %v", subject, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := p.js.Publish(ctx, subject, envelope); err != nil {
		p.t.Fatalf("publish %s: %v", subject, err)
	}
	return eventID
}

// publishMergeOf publishes GitHub's merge of the pull request numbered number, issue's, at head
// onto base, as Envoy relays a GitHub pull-request event closed with merged true (intake's
// decodePullRequest reads it), and returns its event id. The merge commit is named for the head.
func (p *liveProof) publishMergeOf(number int, issue, head, base string) string {
	p.t.Helper()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(number), "merged": "true",
		"merge_commit_sha": "merge-" + head, "head_sha": head, "base_ref": base, "head_ref": claim.IssueBranch(issue), "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		p.t.Fatalf("encode the merge payload: %v", err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d", p.subjectRepo(), number)
	return p.publish(subject, "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
}

// livePullRequestEvent is one GitHub event of a pull request as a live proof publishes it: its
// action, the pull request numbered number from issue's branch into base, titled title, at head,
// GitHub's clock of it (updated), for a "closed" event that merged it, the merge commit (merge, ""
// for any other event), and, for a synchronize made by a named account, that account (sender) and
// the head the move left (before), both "" for an event that names no sender, as Envoy's relay
// named none before it relayed one.
type livePullRequestEvent struct {
	action                   string
	number                   int
	issue, head, base, title string
	updated                  time.Time
	merge                    string
	before, sender           string
}

// publishPullRequest publishes event under eventID, as Envoy relays a GitHub pull-request event
// (intake's decodePullRequest reads it), and answers the published message for a caller that
// waits for the daemon to apply it (waitProcessed).
func (p *liveProof) publishPullRequest(event livePullRequestEvent, eventID string) string {
	p.t.Helper()
	fields := map[string]string{
		"action": event.action, "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(event.number),
		"head_sha": event.head, "base_ref": event.base, "head_ref": claim.IssueBranch(event.issue), "head_repo": liveRepo,
		"title":      event.title,
		"url":        "https://github.com/" + liveRepo + "/pull/" + strconv.Itoa(event.number),
		"updated_at": event.updated.Format(time.RFC3339),
	}
	if event.merge != "" {
		fields["merged"], fields["merge_commit_sha"] = "true", event.merge
	}
	if event.sender != "" {
		fields["before"], fields["sender"] = event.before, event.sender
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		p.t.Fatalf("encode the %s payload of pull request #%d: %v", event.action, event.number, err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d", p.subjectRepo(), event.number)
	return p.publish(subject, "github", eventID, string(payload))
}

// admit seeds issues, in order, into the next free admission slots in tx. Slot indexes are unique
// across the shared database, which a pod re-runs every live proof against, so each tree takes the
// next index after the highest any earlier run left taken.
func (p *liveProof) admit(ctx context.Context, tx pgx.Tx, issues ...string) error {
	taken, err := p.records.Slots(ctx, tx)
	if err != nil {
		return err
	}
	index := 0
	for _, slot := range taken {
		index = max(index, slot.Index+1)
	}
	for _, issue := range issues {
		if err := p.records.PutSlot(ctx, tx, record.Slot{Issue: issue, Index: index, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		index++
	}
	return nil
}

// admitReleased records token's claim of role on issue, of issue's own tree, as the release of an
// idle pod leaves it (supervise.SuspendedByReleased) at launch 1, with session kept, as the
// registration of its agent records it: the boot's resume by rule resumes no such claim, and a
// delivery the role is owed wakes it.
func (p *liveProof) admitReleased(token claim.Token, issue string, role claim.Role, session string) {
	p.t.Helper()
	if _, err := p.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: token, Project: p.project, Tree: issue, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: session, SessionFile: p.t.TempDir() + "/" + session + ".jsonl",
		BootTokenHash: supervise.HashBootToken("seeded-" + randomSuffix(p.t)), ServingGeneration: 1,
	}); err != nil {
		p.t.Fatalf("record the %s's released claim %s: %v", role, token, err)
	}
}

// waitProcessed waits for the daemon's processed_events row for the GitHub envelope eventID, which
// the intake writes in the transaction that applies the event, so what a step reads next follows
// that event. No route shows the row.
func (p *liveProof) waitProcessed(eventID string) {
	p.t.Helper()
	testwait.Eventually(p.t, "the daemon's processed_events row for github event "+eventID, func() bool {
		var taken bool
		if err := p.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = 'github' and event_id = $1)", eventID).Scan(&taken); err != nil {
			p.t.Fatalf("read the processed event %s: %v", eventID, err)
		}
		return taken
	})
}

// architectNotices is every notice of kind the daemon has published to the role topic of key's
// architect, each payload replaced by the notice's reason. Every notice a live proof reads is one
// an architect is told, so the topic is derived here, from the run's own project, and a step names
// only the issue it drove.
func (p *liveProof) architectNotices(key, kind string) []listenerPublish {
	p.t.Helper()
	architect, err := claim.NewToken(p.project, key, claim.RoleArchitect)
	if err != nil {
		p.t.Fatal(err)
	}
	var got []listenerPublish
	for _, published := range p.notices.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
		if noticeKind, reason := decodeNotice(p.t, published.Payload); noticeKind == kind {
			published.Payload = reason
			got = append(got, published)
		}
	}
	return got
}

// decodeNotice is the kind and the reason of payload, a notice as the outbox publishes it.
func decodeNotice(t testing.TB, payload string) (kind, reason string) {
	t.Helper()
	var notice struct {
		Kind   string `json:"kind"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(payload), &notice); err != nil {
		t.Fatalf("decode the notice payload %q: %v", payload, err)
	}
	return notice.Kind, notice.Reason
}

// waitArchitectNotices polls until the daemon has told key's architect count notices of kind, and
// returns them as architectNotices does. The wait's failure names the count, the kind and the
// issue, which is all a step would say of it.
func (p *liveProof) waitArchitectNotices(key, kind string, count int) []listenerPublish {
	p.t.Helper()
	var got []listenerPublish
	testwait.Eventually(p.t, fmt.Sprintf("%s's architect's %s notices to number %d", key, kind, count), func() bool {
		got = p.architectNotices(key, kind)
		return len(got) == count
	})
	return got
}

// ---- the daemon's log as a step reads it back ----------------------------------------------------

// loggedRecord is one record the daemon wrote, as a step reads it back: the message, its
// attributes decoded from JSON, and the moment it was written.
type loggedRecord struct {
	Message string
	Attrs   map[string]any
	at      time.Time
}

// recordingLog is the daemon's own log handler with every record also kept in memory, so a step
// can read what the daemon decided and when. The records still go wherever liveProof.log() sends
// them: daemon.log in the test's log directory (liveLogDir), or nowhere. A handler the daemon
// derives with WithAttrs or WithGroup is another recordingLog over the derived inner handler,
// keeping its records on the same keptRecords and carrying the derivation's attributes, so a step
// reads a claim's `claim` attribute whether the daemon set it per record or on the logger.
type recordingLog struct {
	*keptRecords
	inner slog.Handler
	attrs []slog.Attr
}

// keptRecords is the records the root handler and every handler derived from it share.
type keptRecords struct {
	mu      sync.Mutex
	records []loggedRecord
}

func newRecordingLog(logger *slog.Logger) *recordingLog {
	return &recordingLog{keptRecords: &keptRecords{}, inner: logger.Handler()}
}

func (l *recordingLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *recordingLog) Handle(ctx context.Context, record slog.Record) error {
	kept := loggedRecord{Message: record.Message, Attrs: map[string]any{}, at: time.Now()}
	for _, attr := range l.attrs {
		kept.Attrs[attr.Key] = decodeAttr(attr.Value)
	}
	record.Attrs(func(attr slog.Attr) bool {
		kept.Attrs[attr.Key] = decodeAttr(attr.Value)
		return true
	})
	l.mu.Lock()
	l.records = append(l.records, kept)
	l.mu.Unlock()
	if l.inner.Enabled(ctx, record.Level) {
		return l.inner.Handle(ctx, record)
	}
	return nil
}

// decodeAttr is one attribute as a step compares it: a number as float64, whatever its Go type, so
// a step's own literal need not match the daemon's; a duration and every other value as the text
// the log shows.
func decodeAttr(value slog.Value) any {
	switch value.Kind() {
	case slog.KindInt64:
		return float64(value.Int64())
	case slog.KindUint64:
		return float64(value.Uint64())
	case slog.KindFloat64:
		return value.Float64()
	case slog.KindBool:
		return value.Bool()
	default:
		return value.String()
	}
}

func (l *recordingLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &recordingLog{keptRecords: l.keptRecords, inner: l.inner.WithAttrs(attrs),
		attrs: append(append([]slog.Attr{}, l.attrs...), attrs...)}
}

func (l *recordingLog) WithGroup(name string) slog.Handler {
	return &recordingLog{keptRecords: l.keptRecords, inner: l.inner.WithGroup(name), attrs: l.attrs}
}

func (l *recordingLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.records)
}

func (l *recordingLog) matching(want func(loggedRecord) bool) []loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var matched []loggedRecord
	for _, kept := range l.records {
		if want(kept) {
			matched = append(matched, kept)
		}
	}
	return matched
}

// firstAfter is the first record written after the first from, matching want.
func (l *recordingLog) firstAfter(from int, want func(loggedRecord) bool) *loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := from; i < len(l.records); i++ {
		if want(l.records[i]) {
			kept := l.records[i]
			return &kept
		}
	}
	return nil
}
