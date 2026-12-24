//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	refusedPadMargin    = 64 << 10
	refusedTextSlack    = 8 << 10
	listenerBodyLimit   = 4 << 20
	natsRefusal         = "too large to publish whole"
	refusedProbePrefix  = "RIG-REFUSED-LARGE-"
	refusedWithin       = 5 * time.Minute
	refusedSettle       = 2*outboxLease + 10*time.Second
	refusedRoundReasons = "the live proof of the listener's refusal opens this round so that an update ask has a round to ask about"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive(t *testing.T) {
	p := &refusalProof{}
	front, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close() })
	r := startRig(t, rigOptions{script: "scripts/e2e/message-refused-rig.sh", model: rigModelStandin, dispatch: true,
		headListener: true, frontListener: front, listenerEnv: sharedScratchBroker().listenerEnv("http://" + front.Addr().String()),
		supervising: p.supervising})
	p.rig = r
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Notice refusal proof"}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, nil)
	p.key = firstMessageIssue(t, r, "Notice refusal proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+p.key, map[string]any{"status": "in_progress"}, nil)
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = r.scratch.base, r.rt.dispatchTokenFile
	r.cfg.DispatchTokenBroker = true
	r.rt.environment = append(r.rt.environment, "ENVOY_TOKEN_FILE="+r.cfg.EnvoyTokenFile)
	useScratchBrokerListener(&r.cfg)
	p.merger, p.architect, p.controller = r.token(p.key, claim.RoleMerger), r.token(p.key, claim.RoleArchitect), claim.ControllerToken(r.project)
	r.seed(rigSeed{issue: p.key, phase: phase.Merging, role: claim.RoleMerger, task: rigSmokeTask})
	p.seedArchitect()
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	p.publishes = r.front.recordPublishes()
	p.alerts = &pubsubStandin{}
	server := httptest.NewServer(p.alerts)
	t.Cleanup(server.Close)
	route, err := alertline.NewRoute(t.Context(), slog.New(r.daemon), r.cfg.Project, "projects/scratch/topics/notice-fallback",
		option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	r.bootWith(func(o *overrides) { o.noticeAlerts = route })
	r.step("the-merger-the-architect-and-the-controller-hold-their-roles", p.rolesHeld)
	r.step("each-kind-is-set-up-to-reach-its-publish-past-the-max-payload", p.setUp)
	r.step("the-listener-answers-each-large-publish-413-once", p.refusedOnce)
	r.step("each-large-row-leaves-the-outbox", p.rowsLeft)
	r.step("each-refused-notice-goes-on-its-issue-once", p.fallbacks)
	r.step("a-small-role-message-reaches-the-mergers-session", p.smallDelivered)
	r.step("no-operator-alerts", func() { requireNoOperatorAlerts(r, p.alerts) })
	r.step("the-controller-got-only-its-explicit-request", p.noControllerCopies)
}

type refusalProof struct {
	*rig
	key                           string
	merger, architect, controller claim.Token
	publishes                     *rigPublishes
	alerts                        *pubsubStandin
	marker                        string

	mu  sync.Mutex
	sup *supervisor

	rows []refusedRow
}

type refusedRow struct {
	id      int64
	kind    record.OutboxKind
	topic   string
	key     string
	held    bool
	notice  record.NoticeKind
	carried string
}

func (row refusedRow) publishedUnder(key string) bool {
	if row.held {
		return strings.HasPrefix(key, row.key+":")
	}
	return key == row.key
}

func (p *refusalProof) supervising(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sup = sup
}

func (p *refusalProof) heldSupervisor() *supervisor {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sup
}

func (p *refusalProof) seedArchitect() {
	t := p.t
	t.Helper()
	writePrompt(t, p.cfg, p.admitLaunching(p.key, claim.RoleArchitect))
	p.note("seeded %s's architect %s mid-launch, with no task pending", p.key, p.architect)
}

func (p *refusalProof) rolesHeld() {
	for _, token := range []claim.Token{p.merger, p.architect, p.controller} {
		session := p.registered("registration", token)
		var holder, state string
		var err error
		if !testwait.Holds(time.Minute, time.Second, func() bool {
			holder, state, err = p.roleHolder(token)
			return err == nil && holder == session && state == notify.StateLive
		}) {
			p.fails("role-holder", "the listener names %q (%q) the holder of %s, want its session %s, live (%v)", holder, state, token, session, err)
		}
		p.note("GET /v1/roles/%s names %s, %s", token, holder, state)
	}
	for _, token := range []claim.Token{p.merger, p.architect} {
		var held api.OperatorClaim
		if !testwait.Holds(paneReady, time.Second, func() bool {
			held = p.claim(token)
			return held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle)
		}) {
			p.fails("ready", "%s is %s after %s, want ready or idle; its workers' output is under %s", token, held.State, paneReady, p.rt.paneLogs)
		}
		p.note("%s is %s in session %s", token, held.State, held.Session)
	}
}

func (p *refusalProof) setUp() {
	maxPayload := p.nats.js.Conn().MaxPayload()
	if maxPayload <= 0 {
		p.fails("max-payload", "the rig's nats-server answers a max payload of %d bytes", maxPayload)
	}
	p.marker = refusedProbePrefix + randomSuffix(p.t)
	pad := p.marker + strings.Repeat("x", int(maxPayload)+refusedPadMargin)
	request := 2 * (len(pad) + refusedTextSlack)
	if request >= listenerBodyLimit {
		p.fails("http-limit", "a message past the max payload of %d bytes makes a request of up to %d bytes, which the listener's body bound of %d bytes refuses before NATS is asked",
			maxPayload, request, listenerBodyLimit)
	}
	p.note("the rig's nats-server takes a message of at most %d bytes whole; each large row's padded field is %d bytes, and its request at most %d of the listener's %d",
		maxPayload, len(pad), request, listenerBodyLimit)

	sup := p.heldSupervisor()
	if sup == nil {
		p.fails("update-round", "the boot handed the proof no supervisor")
	}
	pod := "rig-refusal-" + strings.ToLower(randomSuffix(p.t))
	round := supervise.PodRound(pod)
	if !sup.post(p.merger, supervise.PodUpdateOpen{Claim: p.merger, Round: round, Reasons: refusedRoundReasons}) {
		p.fails("update-round", "the supervisor took no event for %s", p.merger)
	}
	var recorded string
	if !testwait.Holds(time.Minute, time.Second, func() bool {
		recorded = p.claim(p.merger).UpdateRound
		return recorded == round
	}) {
		p.fails("update-round", "%s records the update round %q a minute after the post of %s", p.merger, recorded, round)
	}
	p.note("%s records the update round %s", p.merger, round)

	forward, conflict := "rig-forward-"+pad, "rig-conflict-"+pad
	now := time.Now()
	removed := record.PullRequest{
		Issue: p.key, Repo: liveRepo, Number: 86, Branch: claim.IssueBranch(p.key), Base: "main",
		HeadSHA: forward, HeadUpdatedAt: now, State: record.PullRequestOpen, Failing: []string{}, CheckRuns: []record.AttemptRun{},
		ConflictingHead: forward, Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		MergeForward: &record.MergeForward{Head: forward, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
			Why: record.ConflictMergeNext, AskedAt: now},
	}
	conflicting := record.PullRequest{
		Issue: p.key, Repo: liveRepo, Number: 87, Branch: "rig-refusal-conflict", Base: "main",
		HeadSHA: conflict, HeadUpdatedAt: now, State: record.PullRequestOpen, Failing: []string{}, CheckRuns: []record.AttemptRun{},
		ConflictingHead: conflict, Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ConflictNotice: &record.ConflictNoticeState{Head: conflict, Generation: 1, Phase: phase.Merging, Owner: p.merger},
	}
	ctx := context.Background()
	if err := store.Transact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := p.records.PutPullRequest(ctx, tx, removed); err != nil {
			return err
		}
		return p.records.PutPullRequest(ctx, tx, conflicting)
	}); err != nil {
		p.fails("pull-requests", "record pull requests 86 and 87 of %s: %v", p.key, err)
	}
	p.note("recorded %s#86 on %s, conflicting at a head of %d bytes with the merger's merge forward asked there, and %s#87, conflicting at a head of %d bytes with its conflict notice assigned to %s",
		liveRepo, removed.Branch, len(forward), liveRepo, len(conflict), p.merger)

	mergerTopic := notify.RoleTopicPrefix + string(p.merger)
	large := []struct {
		payload record.OutboxPayload
		topic   string
		padded  int
		notice  record.NoticeKind
		carried string
	}{
		{record.Notice{Kind: "phase-finished", Role: claim.RoleMerger, Phase: phase.Merging, Reason: pad},
			notify.RoleTopicPrefix + string(p.architect), len(pad), "phase-finished", p.marker},
		{record.ControllerNotice{Kind: "held", Role: claim.RoleMerger, Phase: phase.Merging, Reason: pad},
			notify.RoleTopicPrefix + string(p.controller), len(pad), "held", p.marker},
		{record.MergeQueueRemoval{Number: 86, Head: forward}, mergerTopic, len(forward),
			record.RoleMessageUndeliveredNotice, "rig-forward-" + p.marker},
		{record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: forward, Base: "main",
			Phase: phase.Merging, PullRequest: 86, Why: record.ConflictMergeNext}, mergerTopic, len(forward),
			record.RoleMessageUndeliveredNotice, "rig-forward-" + p.marker},
		{record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleMerger, From: phase.Reviewing, To: phase.Implementing,
			Count: 1, Counts: map[string]int{phase.Pair(phase.Reviewing, phase.Implementing): 1}, Prompt: pad}, mergerTopic, len(pad),
			record.RoleMessageUndeliveredNotice, p.marker},
		{record.PhaseEnded{Role: claim.RoleMerger, From: phase.Merging, To: phase.AwaitingChildren, Reason: pad}, mergerTopic, len(pad),
			record.RoleMessageUndeliveredNotice, p.marker},
		{record.CapPrompt{Role: claim.RoleMerger, Claim: p.merger, Body: pad}, mergerTopic, len(pad),
			record.RoleMessageUndeliveredNotice, p.marker},
		{record.RoleMessage{Role: string(p.merger), Body: record.ConflictNotice(&conflicting), Conflict: &record.ConflictDelivery{
			Generation: 1, Phase: phase.Merging, Repo: liveRepo, Number: 87, Head: conflict}}, mergerTopic, len(conflict),
			record.RoleMessageUndeliveredNotice, "rig-conflict-" + p.marker},
		{record.UpdateAsk{Role: claim.RoleMerger, Claim: p.merger, Round: round, Pod: pod, Text: pad}, mergerTopic, len(pad),
			record.RoleMessageUndeliveredNotice, p.marker},
	}
	rows := make([]record.OutboxRow, 0, len(large))
	for _, each := range large {
		row, err := record.NewOutboxRow(p.key, each.payload, time.Now())
		if err != nil {
			p.fails("payload", "a %s row of %s: %v", each.payload.OutboxKind(), p.key, err)
		}
		rows = append(rows, row)
	}
	p.rows = make([]refusedRow, len(rows))
	if err := store.Transact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for at, row := range rows {
			id, err := p.records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			var createdAt time.Time
			if err := tx.QueryRow(ctx, `select created_at from outbox where id = $1`, id).Scan(&createdAt); err != nil {
				return err
			}
			key, held := record.OutboxPublishKey(id, createdAt), false
			switch payload := large[at].payload.(type) {
			case record.UpdateAsk:
				key = record.UpdateAskKey(payload.Claim, id, createdAt)
			case record.MergeQueueRemoval, record.MergeForwardMessage:
				held = true
			}
			p.rows[at] = refusedRow{id: id, kind: row.Kind, topic: large[at].topic, key: key, held: held,
				notice: large[at].notice, carried: large[at].carried}
		}
		return nil
	}); err != nil {
		p.fails("enqueue", "put the nine rows of %s on the outbox: %v", p.key, err)
	}
	for at, row := range p.rows {
		p.note("row %d (%s), its padded field %d bytes, publishes to %s", row.id, row.kind, large[at].padded, row.topic)
	}
}

func (p *refusalProof) refusedOnce() {
	if len(p.rows) != 9 {
		p.fails("publish", "the proof put %d large rows on the outbox, want nine", len(p.rows))
	}
	testwait.Holds(refusedWithin, time.Second, func() bool {
		for _, row := range p.rows {
			if len(p.publishes.matching(row.publishedUnder)) == 0 {
				return false
			}
		}
		return true
	})
	var missing []string
	for _, row := range p.rows {
		if len(p.publishes.matching(row.publishedUnder)) == 0 {
			missing = append(missing, p.rowState(row))
		}
	}
	if len(missing) > 0 {
		p.keepPublishes()
		p.fails("publish", "no publish of %d of the nine rows reached the front within %s: %s", len(missing), refusedWithin, strings.Join(missing, "; "))
	}
	var last time.Time
	for _, row := range p.rows {
		first := p.publishes.matching(row.publishedUnder)[0]
		switch {
		case first.topic != row.topic:
			p.fails("topic", "row %d (%s) was published to %s, want %s", row.id, row.kind, first.topic, row.topic)
		case first.size >= listenerBodyLimit:
			p.fails("http-limit", "row %d (%s) was a request of %d bytes, past the listener's body bound of %d", row.id, row.kind, first.size, listenerBodyLimit)
		case first.status != http.StatusRequestEntityTooLarge:
			p.fails("413", "the listener answered row %d (%s) %d, want 413: %s", row.id, row.kind, first.status, first.answer)
		case !strings.Contains(first.answer, natsRefusal):
			p.fails("nats-refusal", "the listener's 413 for row %d (%s) is %s, which is not NATS's refusal of a message too large (%q)",
				row.id, row.kind, first.answer, natsRefusal)
		}
		if first.at.After(last) {
			last = first.at
		}
		p.note("row %d (%s): a request of %d bytes to %s, answered %d at %s: %s",
			row.id, row.kind, first.size, first.topic, first.status, clockAt(first.at), strings.TrimSpace(first.answer))
	}
	time.Sleep(time.Until(last.Add(refusedSettle)))
	p.keepPublishes()
	var again []string
	for _, row := range p.rows {
		seen := p.publishes.matching(row.publishedUnder)
		if len(seen) == 1 {
			continue
		}
		statuses := make([]string, 0, len(seen))
		for _, each := range seen {
			statuses = append(statuses, fmt.Sprintf("%d at %s", each.status, clockAt(each.at)))
		}
		again = append(again, fmt.Sprintf("row %d (%s) %d times (%s)", row.id, row.kind, len(seen), strings.Join(statuses, ", ")))
	}
	if len(again) > 0 {
		p.fails("413-once", "%s after the last first refusal at %s, the listener was sent %s; want each row once", refusedSettle, clockAt(last), strings.Join(again, "; "))
	}
	if marked := p.publishes.selectPublishes(func(publish rigPublish) bool { return publish.probe }); len(marked) != len(p.rows) {
		p.fails("413-once", "the front saw %d marked publishes across all row keys, want only the %d originals", len(marked), len(p.rows))
	}
	p.note("%s after the last first refusal at %s, each of the nine rows had been published once", refusedSettle, clockAt(last))
}

func (p *refusalProof) rowsLeft() {
	var still []string
	for _, row := range p.rows {
		var there bool
		if err := p.st.Pool().QueryRow(context.Background(), "select exists(select 1 from outbox where id = $1)", row.id).Scan(&there); err != nil {
			p.fails("row-left", "read outbox row %d: %v", row.id, err)
		}
		if there {
			still = append(still, p.rowState(row))
		}
	}
	if len(still) > 0 {
		p.fails("row-left", "%d of the nine rows are still on the outbox after the listener refused them: %s", len(still), strings.Join(still, "; "))
	}
	p.note("none of the nine rows is on the outbox")
}

func (p *refusalProof) fallbacks() {
	board := dispatch.New(p.scratch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(p.scratch.token, nil))
	posts, err := board.MessageBodiesSince(p.t.Context(), p.key, p.booted)
	if err != nil {
		p.t.Fatal(err)
	}
	if len(p.rows) != 9 {
		p.fails("fallback-once", "the proof has %d refused rows, want nine", len(p.rows))
	}
	total := 0
	for _, post := range posts {
		if strings.Contains(post, p.marker) {
			total++
		}
	}
	if total != len(p.rows) {
		p.fails("fallback-once", "Dispatch holds %d issue posts with the refusal marker, want %d across all row keys", total, len(p.rows))
	}
	for _, row := range p.rows {
		marker := record.MessageMarker(row.id)
		var matching []string
		for _, post := range posts {
			if strings.Contains(post, marker) {
				matching = append(matching, post)
			}
		}
		carried := false
		if len(matching) == 1 {
			_, words, named := strings.Cut(matching[0], string(row.notice)+": ")
			carried = named && strings.Contains(words, row.carried) && strings.HasSuffix(matching[0], marker)
		}
		if len(matching) != 1 || !carried {
			p.fails("fallback-once", "%s row %d: Dispatch has %d matching posts; want one naming its %s notice, then carrying its padded field's start %q, closed by its marker",
				row.kind, row.id, len(matching), row.notice, row.carried)
		}
		p.note("Dispatch has one issue message for refused %s row %d, carrying its %s notice", row.kind, row.id, row.notice)
	}
}

func (p *refusalProof) noControllerCopies() {
	held := p.registered("controller-holder", p.controller)
	var direct refusedRow
	var wrong []string
	for _, row := range p.rows {
		wantRetained := row.kind == record.OutboxKindControllerNotice
		if wantRetained {
			direct = row
		}
		if kept := controllerRetainedRow(p.rig, row.id); kept != wantRetained {
			wrong = append(wrong, fmt.Sprintf("%s row %d: retained for the controller = %t, want %t", row.kind, row.id, kept, wantRetained))
		}
	}
	if direct.id == 0 || p.marker == "" {
		p.fails("controller-probe", "the explicit controller row or the refusal marker is missing")
	}
	attempts := p.publishes.controllerProbes(p.controller, held, func(key string) bool {
		for _, row := range p.rows {
			if key == row.key || row.publishedUnder(key) {
				return true
			}
		}
		return false
	})
	markedDirect := 0
	for _, attempt := range attempts {
		if attempt.key == direct.key && attempt.topic == direct.topic &&
			attempt.status == http.StatusRequestEntityTooLarge && attempt.probe {
			markedDirect++
		} else {
			wrong = append(wrong, fmt.Sprintf("unexpected publish %s on %s: HTTP %d", attempt.key, attempt.topic, attempt.status))
		}
	}
	if markedDirect != 1 {
		wrong = append(wrong, fmt.Sprintf("%d marked HTTP 413 requests under explicit controller key %s, want one", markedDirect, direct.key))
	}
	for _, copy := range p.storedFor(held) {
		if bytes.Contains(copy.data, []byte(p.marker)) {
			wrong = append(wrong, "a refused notice was stored for controller session "+held)
		}
	}
	if len(wrong) != 0 {
		p.fails("controller-copy", "%s", strings.Join(wrong, "; "))
	}
	p.note("only the explicit request went to the controller; the listener refused it and stored no copy")
}

func requireNoOperatorAlerts(r *rig, sink *pubsubStandin) {
	requests, accepted := sink.state()
	if requests != 0 || len(accepted) != 0 {
		r.fails("operator-alert", "%d operator alert requests (%d accepted); want none", requests, len(accepted))
	}
	r.note("the operator alert endpoint received no requests")
}

func controllerRetainedRow(r *rig, id int64) bool {
	var kept bool
	err := r.st.Pool().QueryRow(r.t.Context(), `select exists(select 1 from published_controller_notices where project = $1 and id = $2)`, r.cfg.Project, id).Scan(&kept)
	if err != nil {
		r.fails("controller-record", "read whether row %d was retained for the controller: %v", id, err)
	}
	return kept
}

func (p *refusalProof) smallDelivered() {
	held := p.claim(p.merger)
	if held.Session == "" {
		p.fails("session", "%s holds no session the message could reach", p.merger)
	}
	marker := "RIG-REFUSAL-" + randomSuffix(p.t)
	row, err := record.NewOutboxRow(p.key, record.RoleMessage{Role: string(p.merger), Body: "the message after the refused ones: " + marker}, time.Now())
	if err != nil {
		p.fails("enqueue", "a role message of %s: %v", p.key, err)
	}
	var id int64
	var createdAt time.Time
	if err := store.Transact(context.Background(), p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if id, err = p.records.EnqueueID(ctx, tx, row); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select created_at from outbox where id = $1`, id).Scan(&createdAt)
	}); err != nil {
		p.fails("enqueue", "put the role message of %s on the outbox: %v", p.key, err)
	}
	p.note("row %d (%s) to %s carries %s", id, row.Kind, p.merger, marker)
	key := record.OutboxPublishKey(id, createdAt)
	var cards []string
	var publishes []rigPublish
	if !testwait.Holds(3*time.Minute, time.Second, func() bool {
		cards = rigCards(p.claim(p.merger).SessionFile, marker)
		publishes = p.publishes.of(key)
		return len(cards) > 0 && len(publishes) > 0
	}) {
		p.fails("delivery", "within 3m, merger %s session %s had %d Envoy cards with %s and row %d had %d publishes under %s; want both; %s",
			p.merger, held.Session, len(cards), marker, id, len(publishes), key, p.rowState(refusedRow{id: id, kind: row.Kind}))
	}
	if len(cards) != 1 {
		p.fails("delivery", "%d Envoy cards of %s's transcript hold %s, want one:\n%s", len(cards), p.merger, marker, strings.Join(cards, "\n---\n"))
	}
	if now := p.claim(p.merger).Session; now != held.Session {
		p.fails("session", "%s names session %s now, not %s, the session whose transcript the step read", p.merger, now, held.Session)
	}
	p.note("the transcript of %s's session %s holds the message once:\n%s", p.merger, held.Session, indentOutput(cards[0]))
	for _, seen := range publishes {
		p.note("its publish to %s was answered %d at %s", seen.topic, seen.status, clockAt(seen.at))
	}
}

func (p *refusalProof) rowState(row refusedRow) string {
	var attempts int
	var next time.Time
	var last string
	err := p.st.Pool().QueryRow(context.Background(), "select attempts, next_at, coalesce(last_error, '') from outbox where id = $1", row.id).Scan(&attempts, &next, &last)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Sprintf("row %d (%s) has left the outbox", row.id, row.kind)
	case err != nil:
		return fmt.Sprintf("row %d (%s) could not be read: %v", row.id, row.kind, err)
	}
	return fmt.Sprintf("row %d (%s) is on the outbox after %d attempts, due at %s, its last error %q", row.id, row.kind, attempts, clockAt(next), last)
}

func (p *refusalProof) keepPublishes() {
	type kept struct {
		Row          int64  `json:"row"`
		Kind         string `json:"kind"`
		Topic        string `json:"topic"`
		At           string `json:"at"`
		RequestBytes int    `json:"request_bytes"`
		Status       int    `json:"status"`
		Answer       string `json:"answer"`
	}
	var all []kept
	for _, row := range p.rows {
		for _, seen := range p.publishes.matching(row.publishedUnder) {
			all = append(all, kept{Row: row.id, Kind: string(row.kind), Topic: seen.topic, At: seen.at.UTC().Format(time.RFC3339Nano),
				RequestBytes: seen.size, Status: seen.status, Answer: seen.answer})
		}
	}
	body, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		p.t.Fatalf("encode the rows' publishes: %v", err)
	}
	writeProofFile(p.t, filepath.Join(p.evidence, "refused-publishes.json"), string(body)+"\n")
}

const rigPublishAnswerBound = 4 << 10

type rigPublishes struct {
	next http.RoundTripper

	mu      sync.Mutex
	seen    []rigPublish
	dropKey string
}

var errRigPublishAnswerLost = errors.New("rig dropped the listener's accepted publish answer")

func (f *rigPublishes) dropNextAccepted(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropKey = key
}

type rigPublish struct {
	at      time.Time
	key     string
	topic   string
	size    int
	status  int
	keepFor string
	answer  string
	dropped bool
	probe   bool
}

func (f *rigPublishes) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost || request.URL.Path != "/v1/messages/publish" || request.Body == nil {
		return f.next.RoundTrip(request)
	}
	body, err := io.ReadAll(request.Body)
	request.Body.Close()
	if err != nil {
		return nil, err
	}
	passed := request.Clone(request.Context())
	passed.Body = io.NopCloser(bytes.NewReader(body))
	passed.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	passed.ContentLength = int64(len(body))
	var named struct {
		Topic     string `json:"topic"`
		DedupeKey string `json:"dedupe_key"`
		KeepFor   string `json:"keep_for"`
	}
	_ = json.Unmarshal(body, &named)
	response, err := f.next.RoundTrip(passed)
	seen := rigPublish{key: named.DedupeKey, topic: named.Topic, size: len(body), keepFor: named.KeepFor}
	seen.probe = bytes.Contains(body, []byte(refusedProbePrefix)) || bytes.Contains(body, []byte(liveNoticeProbePrefix))
	if err == nil {
		var answer []byte
		answer, err = io.ReadAll(response.Body)
		response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(answer))
		seen.status, seen.answer = response.StatusCode, string(answer[:min(len(answer), rigPublishAnswerBound)])
	}
	if err != nil {
		seen.answer = err.Error()
	}
	seen.at = time.Now()
	f.mu.Lock()
	if err == nil && seen.key != "" && seen.key == f.dropKey && seen.status >= 200 && seen.status < 300 {
		seen.dropped = true
		f.dropKey = ""
	}
	f.seen = append(f.seen, seen)
	f.mu.Unlock()
	if seen.dropped {
		_ = response.Body.Close()
		return nil, errRigPublishAnswerLost
	}
	if err != nil {
		return nil, err
	}
	return response, nil
}

func (f *rigPublishes) of(key string) []rigPublish {
	return f.matching(func(seen string) bool { return seen == key })
}

func (f *rigPublishes) controllerProbes(token claim.Token, session string, isProbeKey func(string) bool) []rigPublish {
	roleTopic, sessionTopic := notify.RoleTopicPrefix+string(token), "notifications.agent."+session
	return f.selectPublishes(func(seen rigPublish) bool {
		return (seen.topic == roleTopic || seen.topic == sessionTopic) && (seen.probe || isProbeKey(seen.key))
	})
}

func (f *rigPublishes) matching(under func(key string) bool) []rigPublish {
	return f.selectPublishes(func(seen rigPublish) bool { return under(seen.key) })
}

func (f *rigPublishes) selectPublishes(accept func(rigPublish) bool) []rigPublish {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []rigPublish
	for _, seen := range f.seen {
		if accept(seen) {
			out = append(out, seen)
		}
	}
	return out
}
