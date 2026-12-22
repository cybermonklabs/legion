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

// liveNATSURLEnv names the running nats-server the script hands the driver. Unset, a driver skips
// rather than starting a broker of its own, so `go vet -tags e2e ./...` and a plain `go test -tags
// e2e ./internal/daemon` still compile and run it.
const liveNATSURLEnv = "LEGION_E2E_NATS_URL"

// liveDaemonLogEnv names the file the booted daemon's own log is written to, at debug, for the
// run's evidence. Unset, the daemon's log is dropped, as every other test in this package drops
// it.
const liveDaemonLogEnv = "LEGION_E2E_DAEMON_LOG"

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

// liveProof is what a run of a live proof holds whatever it proves: the booted daemon, the
// configuration it was booted with, a JetStream client of the script's broker, the Dispatch and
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

// newLiveProof is newLiveProofOn over the broker liveNATSURLEnv names, which boot refuses to run
// without. With no broker named, the test skips, naming script, the driver's own script that
// starts one: a proof whose script owns a nats-server of its own is driven by that script alone.
func newLiveProof(t *testing.T, script string) liveProof {
	t.Helper()
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker to drive the daemon's intake through; %s starts a nats-server and sets it", liveNATSURLEnv, script)
	}
	return newLiveProofOn(t, natsURL)
}

// newLiveProofOn readies workflowConfig over natsURL for a driver to seed and boot: Dispatch and
// Envoy's listener answered by the run's own stand-ins, the stream the daemon's intake consumes,
// and the store opened and migrated. A driver whose proof needs more of the configuration sets it
// on cfg before it boots: nothing here reads more of it than the project and the store.
func newLiveProofOn(t *testing.T, natsURL string) liveProof {
	t.Helper()
	return newLiveProofWith(t, natsURL, true, true)
}

// newLiveProofWith is newLiveProofOn that creates the stream the daemon's intake consumes only
// where createStream is set, and migrates the store only where migrate is set: a run that starts a
// scratch Dispatch on natsURL gets the stream from startScratchDispatchOn, which provisions it
// through testnatsstream.Provision, and a create here with another configuration after that start
// is refused; a run that upgrades a store an earlier release migrated builds that store itself,
// which the daemon's boot then migrates.
func newLiveProofWith(t *testing.T, natsURL string, createStream, migrate bool) liveProof {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	if !migrate {
		cfg.PostgresDSN = testdb.Database(t, "legion_daemon_upgrade")
	}
	return newLiveProofWithConfig(t, cfg, createStream, migrate)
}

// newLiveProofWithConfig is newLiveProofWith over cfg, a configuration its caller built, such as
// one with a store of its own: any stream it creates is on cfg's first broker.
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

// log is where the booted daemon writes its own log: the file liveDaemonLogEnv names, appended to
// across a restart, and nowhere when it names none.
func (p *liveProof) log() *slog.Logger {
	p.t.Helper()
	path := os.Getenv(liveDaemonLogEnv)
	if path == "" {
		return quietLogger()
	}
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

// githubSubjectPrefix is the subject prefix the daemon's GitHub consumer hears liveRepo's
// envelopes under (intake.GitHubRepositoryPrefix).
func (p *liveProof) githubSubjectPrefix() string {
	return intake.GitHubRepositoryPrefix(ghrepo.MustParse(liveRepo))
}

// publishSettlementOf publishes CI's settlement of the pull request numbered number at head, as
// Envoy relays the listener's settlement (intake's decodeChecks reads it, which takes the subject
// as part of the fact's identity): one run of each name of passed and failed, those of failed
// named failing and none cancelled. seq numbers the settlement, and the runs' ids and snapshot are
// its own, so a head settled twice is the same checks re-run rather than the same report again
// (classify's redundantSettlement). Each run reaches the fence stamped with the head it ran on and
// the conclusion the settlement's lists give it (classify's stampedRuns), which is what makes it a
// run of this head's own.
func (p *liveProof) publishSettlementOf(number int, head string, seq int64, passed, failed []string) {
	p.t.Helper()
	names := append(append([]string{}, passed...), failed...)
	runs := make([]map[string]any, 0, len(names))
	for i, name := range names {
		runs = append(runs, map[string]any{"name": name, "id": int64(number)*1000 + seq*10 + int64(i) + 1})
	}
	group := func(names []string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(number), "sha": head, "check_runs": runs,
		"generation": 0, "snapshot": fmt.Sprintf("snapshot-%s-%d", head[:8], seq), "settled_at": time.Now().UnixMilli(),
		"failed": group(failed), "cancelled": group(nil), "running": group(nil), "queued": group(nil), "skipped": group(nil),
		"passed":         group(passed),
		"failing_checks": append([]string{}, failed...),
	})
	if err != nil {
		p.t.Fatalf("encode the checks payload: %v", err)
	}
	subject := fmt.Sprintf("%s.pr.%d.checks", p.githubSubjectPrefix(), number)
	p.waitProcessed(p.publish(subject, "github", fmt.Sprintf("checks-%d-%d", number, seq), string(payload)))
}

// publish puts one Envoy envelope from source on the stream the daemon consumes, and returns its
// event id. The event id carries the run's own project, since a processed event is deduplicated by
// its id across the shared database, and a proof's runs share one. A Dispatch event goes through
// publishDispatch, which numbers it as Dispatch does.
func (p *liveProof) publish(subject, source, eventID, payload string) string {
	p.t.Helper()
	eventID, err := p.tryPublish(subject, source, eventID, payload)
	if err != nil {
		p.t.Fatal(err)
	}
	return eventID
}

// tryPublish is publish answering what kept its envelope off the stream rather than ending the
// test: a fake's HTTP handler, which runs off the test's goroutine, where a test may not end,
// publishes the event its service sends through it (tasksRig.openPull).
func (p *liveProof) tryPublish(subject, source, eventID, payload string) (string, error) {
	eventID = p.cfg.Project + "-" + eventID
	if err := p.putEnvelope(subject, source, eventID, payload); err != nil {
		return "", err
	}
	return eventID, nil
}

// publishDispatch puts Dispatch's event on the stream the daemon consumes as Dispatch's publisher
// does, once the run's board stores it (liveDispatch.storeNext): under the board's next event id,
// which the event takes as its id, and the event id dispatch-<id>, which the daemon reads it back
// by. It returns that event id.
func (p *liveProof) publishDispatch(subject string, event map[string]any) string {
	p.t.Helper()
	stored, eventID := p.board.storeNext(event)
	p.publishEnvelope(subject, "dispatch", eventID, string(stored))
	return eventID
}

// publishEnvelope puts the Envoy envelope of payload from source on the stream the daemon
// consumes, under eventID as it is.
func (p *liveProof) publishEnvelope(subject, source, eventID, payload string) {
	p.t.Helper()
	if err := p.putEnvelope(subject, source, eventID, payload); err != nil {
		p.t.Fatal(err)
	}
}

// publishEnvelopeOn publishes through js and reports any failure to the test.
func publishEnvelopeOn(t testing.TB, js jetstream.JetStream, subject, source, eventID, payload string) {
	t.Helper()
	if err := putEnvelopeOn(js, subject, source, eventID, payload); err != nil {
		t.Fatal(err)
	}
}

// putEnvelope answers failures instead of ending the test, including in HTTP handlers.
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
	subject := fmt.Sprintf("%s.pr.%d", p.githubSubjectPrefix(), number)
	return p.publish(subject, "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
}

// livePullRequestEvent is one GitHub event of a pull request as a live proof publishes it: its
// action, the pull request numbered number from issue's branch into base, titled title, at head,
// GitHub's clock of it (updated), for a "closed" event that merged it, the merge commit (merge, ""
// for any other event) and GitHub's merged_at of that merge, which the daemon's merge snapshot
// keeps as the time a close waits since (mergedAt, zero for an event that carries none), and, for
// a synchronize made by a named account, that account (sender) and the head the move left
// (before), both "" for an event that names no sender, as Envoy's relay named none before it
// relayed one.
type livePullRequestEvent struct {
	action                   string
	number                   int
	issue, head, base, title string
	updated                  time.Time
	merge                    string
	mergedAt                 time.Time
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
