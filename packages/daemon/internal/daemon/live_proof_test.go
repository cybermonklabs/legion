// The harness this package's whole-daemon live proofs share: every *_live_test.go of this package
// that embeds liveProof, directly or through live_issue_proof_test.go's liveIssueProof, those that
// drive real Oh My Pi panes through liveAgentProof among them. Each one carrying the `e2e` build tag
// is built by a script of its own under scripts/e2e, which makes the same run around it through
// scripts/e2e/lib/live-daemon-proof.sh; admission_issues_live_test.go, which carries no build tag,
// runs in the ordinary `go test ./internal/daemon/` on the broker that package's other tests take
// (newLiveProofOn over workflowNATS), which is why this file carries no build tag of its own.
//
// A driver embeds liveProof, which holds what every such proof needs before and around the daemon
// it boots: the configuration it boots with (newLiveProof reads the broker LEGION_E2E_NATS_URL
// names, skips when it names none, and builds workflowConfig around it), the log file the script
// names, the stand-ins for Dispatch and Envoy's listener, the store the daemon runs on, the
// seeding of a tree into the next free admission slots (admit), and the reads and writes a step
// makes of them: the envelopes it publishes, the events it waits for the daemon to take, and the
// notices an issue's architect is told (architectNotices). What the driver keeps is what its own
// proof drives.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const liveNATSURLEnv = "LEGION_E2E_NATS_URL"

const liveDaemonLogEnv = "LEGION_E2E_DAEMON_LOG"

const liveSettle = 3 * time.Second

type composedRole struct {
	role claim.Role
	root bool
}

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

func newLiveProof(t *testing.T, script string) liveProof {
	t.Helper()
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker to drive the daemon's intake through; %s starts a nats-server and sets it", liveNATSURLEnv, script)
	}
	return newLiveProofOn(t, natsURL)
}

func newLiveProofOn(t *testing.T, natsURL string) liveProof {
	t.Helper()
	return newLiveProofWith(t, natsURL, true, true)
}

func newLiveProofWith(t *testing.T, natsURL string, createStream, migrate bool) liveProof {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	if !migrate {
		cfg.PostgresDSN = testdb.Database(t, "legion_daemon_upgrade")
	}
	return newLiveProofWithConfig(t, cfg, createStream, migrate)
}

func newLiveProofWithConfig(t *testing.T, cfg config.Config, createStream, migrate bool) liveProof {
	t.Helper()
	p := liveProof{t: t, cfg: cfg, board: newLiveDispatch(t, cfg.Project), notices: newNoticeListener(), records: record.NewStore()}
	p.cfg.DispatchURL = p.board.url
	envoyServer := httptest.NewServer(p.notices)
	t.Cleanup(envoyServer.Close)
	p.cfg.EnvoyURL = envoyServer.URL

	var err error
	if p.project, err = claim.ProjectToken(cfg.Project); err != nil {
		t.Fatal(err)
	}
	p.js = workflowJetStream(t, cfg.NatsURLs[0])
	if createStream {
		testnats.CreateStream(t, p.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	}
	ctx := context.Background()
	if p.st, err = testpg.OpenStore(ctx, p.cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(p.st.Close)
	if !migrate {
		return p
	}
	if _, err := p.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	return p
}

func (p *liveProof) log() *slog.Logger {
	p.t.Helper()
	path := os.Getenv(liveDaemonLogEnv)
	if path == "" {
		return quietLogger()
	}
	return slog.New(slog.NewTextHandler(evidenceFile(p.t, path), &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (p *liveProof) turnStartRecorded(token claim.Token, since time.Time) bool {
	held, found, err := p.st.ReadClaim(context.Background(), token)
	return err == nil && found && !held.LastTurnStart.Before(since.Truncate(time.Microsecond))
}

func evidenceFile(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open the evidence file %s: %v", path, err)
	}
	t.Cleanup(func() { file.Close() })
	return file
}

func (p *liveProof) step(name string, body func()) {
	p.t.Helper()
	started := time.Now()
	fmt.Printf("== %s\n", name)
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

func (p *liveProof) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

func (p *liveProof) issue(key string) api.Issue {
	p.t.Helper()
	issue, ok := p.d.state().Issues[key]
	if !ok {
		p.t.Fatalf("the state records no issue %s", key)
	}
	return issue
}

func (p *liveProof) githubSubjectPrefix() string {
	return intake.GitHubRepositoryPrefix(ghrepo.MustParse(liveRepo))
}

func (p *liveProof) publish(subject, source, eventID, payload string) string {
	p.t.Helper()
	eventID, err := p.tryPublish(subject, source, eventID, payload)
	if err != nil {
		p.t.Fatal(err)
	}
	return eventID
}

func (p *liveProof) tryPublish(subject, source, eventID, payload string) (string, error) {
	eventID = p.cfg.Project + "-" + eventID
	if err := p.putEnvelope(subject, source, eventID, payload); err != nil {
		return "", err
	}
	return eventID, nil
}

func (p *liveProof) publishDispatch(subject string, event map[string]any) string {
	p.t.Helper()
	stored, eventID := p.board.storeNext(event)
	p.publishEnvelope(subject, "dispatch", eventID, string(stored))
	return eventID
}

func (p *liveProof) publishEnvelope(subject, source, eventID, payload string) {
	p.t.Helper()
	if err := p.putEnvelope(subject, source, eventID, payload); err != nil {
		p.t.Fatal(err)
	}
}

func publishEnvelopeOn(t testing.TB, js jetstream.JetStream, subject, source, eventID, payload string) {
	t.Helper()
	if err := putEnvelopeOn(js, subject, source, eventID, payload); err != nil {
		t.Fatal(err)
	}
}

func (p *liveProof) putEnvelope(subject, source, eventID, payload string) error {
	return putEnvelopeOn(p.js, subject, source, eventID, payload)
}

func putEnvelopeOn(js jetstream.JetStream, subject, source, eventID, payload string) error {
	envelope, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": source, "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": payload, "trace_id": eventID,
	})
	if err != nil {
		return fmt.Errorf("encode the %s envelope: %w", subject, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := js.Publish(ctx, subject, envelope); err != nil {
		return fmt.Errorf("publish %s: %w", subject, err)
	}
	return nil
}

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
	subject := fmt.Sprintf("%s.pr.%d", p.githubSubjectPrefix(), number)
	return p.publish(subject, "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
}

type livePullRequestEvent struct {
	action                   string
	number                   int
	issue, head, base, title string
	updated                  time.Time
	merge                    string
	mergedAt                 time.Time
	before, sender           string
}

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
	if !event.mergedAt.IsZero() {
		fields["merged_at"] = event.mergedAt.Format(time.RFC3339)
	}
	if event.sender != "" {
		fields["before"], fields["sender"] = event.before, event.sender
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		p.t.Fatalf("encode the %s payload of pull request #%d: %v", event.action, event.number, err)
	}
	subject := fmt.Sprintf("%s.pr.%d", p.githubSubjectPrefix(), event.number)
	return p.publish(subject, "github", eventID, string(payload))
}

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

func (p *liveProof) waitArchitectNotices(key, kind string, count int) []listenerPublish {
	p.t.Helper()
	var got []listenerPublish
	testwait.Eventually(p.t, fmt.Sprintf("%s's architect's %s notices to number %d", key, kind, count), func() bool {
		got = p.architectNotices(key, kind)
		return len(got) == count
	})
	return got
}
