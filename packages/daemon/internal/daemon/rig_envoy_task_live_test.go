package daemon

// The live proof of a task whose card no take of the agent's reached the daemon, on a real Envoy
// listener: the task the daemon publishes to the claim's role reaches the session the claim runs
// after its process is relaunched, and the take of it settles the task.
//
// It runs on the idle rig (newIdleWakeRigWith): the whole daemon, a real Envoy listener built from
// this checkout, the Sandbox runtime and a role process per pod (TestIdleRigRoleProcess), which
// registers a session, claims its role, is relayed its session's messages over NATS, and takes a
// task as Oh My Pi takes a card where its plan says so (idleRigPlan.TakeTurn): the card's
// message_end, then a turn with a model's answer in it. It carries no build tag: the package's
// ordinary `go test` runs it on the PostgreSQL and the NATS the package's other tests take. What
// it reads is the real listener's own record — the copies its stream holds on each session's agent
// subject — beside the daemon's log, the store's row of the task, and what each role process was
// relayed.
//
// A relaunch runs one of two sessions (supervise's Machine.start): it resumes the session the claim
// records, which continues the Oh My Pi session and so the session id its Envoy plugin registers
// under, the role's holder before the relaunch; or, where no session store holds that session, it
// spawns a fresh agent (startFresh), whose new session is a new holder. Each issue of the rig is
// one case, and every role process takes nothing until the case lets it:
//
//   - envoyRelaunchUnwritten: a session that never wrote the card of the first publish, whose
//     process answers the relay's frame `received` and never `done` (idleRigPlan.WithholdsDone).
//     The claim is suspended and resumed, and the resumed session is relayed that frame again,
//     under the first publish's event id, as soon as it registers with Envoy, which can be before
//     the claim's ready: its take of that card settles the task, and no other copy of the task is
//     published.
//   - envoyRelaunchWritten: a session that answered the frame `done`, as a session does once it
//     wrote the card, whose take never reached the daemon. The claim is suspended and resumed. The
//     publish to the resumed session is a repeat, which stores nothing new and relays nothing; one
//     bound for the take later it is charged as a missed turn, and the task goes again under a key
//     of its own, `<delivery id>.<the repeat's event id>`, as a new copy whose payload names the
//     same delivery: the resumed session takes it, and that settles the task.
//   - envoyRelaunchSpawned: the session takes nothing, so each bound for the take is charged as a
//     missed turn until the budget retires the process; between, a publish to the same session is
//     a repeat, and the bound after it sends the task under a key of its own. No session store
//     holds the session's file, so the relaunch's resume falls back to a spawn and a new session
//     holds the role. The task tells that session which session it replaced, under the task's
//     existing key. The old holder's copy cannot deduplicate a publish to the new holder.
//
// The first two end their process with the operator's suspension rather than the budget: a bound
// that runs out after a repeat moves the task's key, so their process must end before that, and the
// suspension is the one end the test places exactly. The suspension of a ready claim in no turn,
// with nothing running, ends no work worth telling (supervise's recordEnd), so the task's text
// after the resume is the text its first copy carried, and its publish stays under the same key.
// Every relaunch, a death's included, begins its process through Machine.start, so the session it
// resumes, and the holder the publish meets, are the same.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	legionruntime "github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The rig's issues, one for each case the file header names, by the names the test calls them.
const (
	envoyRelaunchUnwritten = "resumed-card-unwritten"
	envoyRelaunchWritten   = "resumed-card-written"
	envoyRelaunchSpawned   = "spawned-new-session"
)

// envoyRelaunchTakeBound is the rig's worker_rpc_timeout_seconds, the bound for a take
// (supervise's TimerTurn). The suspended cases end their process a few seconds after the first
// publish, once its relay is recorded and its acknowledgement has had a moment to land
// (liveSettle), and that end must come before a bound runs out after a repeat, the second bound at
// the soonest. Fifteen seconds puts the first bound past that end with room for a loaded runner,
// and costs the walk of the spawned case three bounds.
const envoyRelaunchTakeBound = 15 * time.Second

// envoyRelaunchForward is the start of the dedupe key the listener stores a role publish's forward
// to the role's holder under, followed by the publish's own key (packages/envoy's
// contracts.RoleForwardDedupePrefix). It is another module's, so it is written out here, as the
// rig writes out the subjects a session is reached on (idleRigAgentSubjectPrefix).
const envoyRelaunchForward = "envoy.role.forward."

// envoyRelaunchEventID is the shape of an Envoy event id (packages/envoy's id.New: 32 lowercase
// hex digits), which the key of a task sent again after a repeat ends with.
var envoyRelaunchEventID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// The lines of a claim's machine (packages/daemon/internal/supervise) the proof reads: the
// listener's answer to a publish of the task (taskPublished), the take bound running out (noTake),
// a charge under the budget and the retirement that ends it (chargePrompt), a process started
// (launchTries), the agent's take of the task (takeTask), a turn that took the task and left it
// unworked (taskErrored), and a let-go that recorded work it ended (recordEnd), whose sentence the
// task's next text carries.
const (
	envoyRelaunchPublishedLine = "supervise: the task was published to the claim's role"
	envoyRelaunchNoTakeLine    = "supervise: the agent took no card of the published task within the wait; it is charged as a missed turn and published again"
	envoyRelaunchChargedLine   = "supervise: prompt failure"
	envoyRelaunchRetiredLine   = "supervise: retired after prompt failures"
	envoyRelaunchLaunchedLine  = "supervise: launched"
	envoyRelaunchTookLine      = "supervise: the agent took the task from its Envoy card"
	envoyRelaunchKeptLine      = "supervise: the turn that took the task ended in a provider error or with no answer of a model; the task is kept and published again after the ladder's wait"
	envoyRelaunchEndedLine     = "supervise: the relaunch ended work the agent had running"
)

// TestAnUntakenTaskIsChargedAsAMissedTurnAndAfterTheRelaunchItsRepublishReachesTheSession holds,
// for each case the file header names, that the listener stored the first publish of the task for
// the session holding the claim's role, from the role's topic, under the task's delivery id, and
// relayed it to that session's process; and then what the case says of the relaunch, the publishes
// after it, the copies the stream holds and the take that settles the task.
func TestAnUntakenTaskIsChargedAsAMissedTurnAndAfterTheRelaunchItsRepublishReachesTheSession(t *testing.T) {
	t.Parallel()
	names := []string{envoyRelaunchUnwritten, envoyRelaunchWritten, envoyRelaunchSpawned}
	plans := map[string]idleRigPlan{
		envoyRelaunchUnwritten: {TakeTurn: false, WithholdsDone: true},
		envoyRelaunchWritten:   {TakeTurn: false},
		envoyRelaunchSpawned:   {TakeTurn: false, SessionPerSpawn: true},
	}
	// The bound for a take is a timer of the claim's machine (supervise's TimerTurn), which the
	// rig's stillClock never fires.
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.WorkerRPCTimeout = envoyRelaunchTakeBound
		envoyRelaunchStoresNoSession(r, r.issue(envoyRelaunchSpawned))
	}}, plans, names...)
	// Every claim's first bound runs from its first publish, so what must happen inside it happens
	// here, for all three at once, before the cases run one after another: each task is read while
	// the store still holds it, each first publish is checked, and the two suspended cases end
	// their process. Every later read is of what stays: the daemon's log, the listener's stream,
	// the store's row of the task and the rig's records.
	ctx := testwait.Context(t)
	proofs := map[string]*envoyRelaunchProof{}
	firsts := map[string]envoyRelaunchFirst{}
	for _, issue := range rig.issues {
		token := rig.token(issue)
		p := &envoyRelaunchProof{t: t, ctx: ctx, rig: rig, issue: issue, token: token, role: string(issue.role)}
		proofs[issue.name], firsts[issue.name] = p, p.firstPublish(envoyRelaunchTask(t, ctx, rig, token))
	}
	ends := map[string]envoyRelaunchEnd{}
	ends[envoyRelaunchUnwritten] = proofs[envoyRelaunchUnwritten].suspend(firsts[envoyRelaunchUnwritten])
	// The written case's process answered `done` as it recorded the frame; the listener
	// acknowledges the frame on the session's consumer from that answer, and the stop records the
	// consumer's floor, so the stop waits a moment for that acknowledgement to land.
	time.Sleep(liveSettle)
	ends[envoyRelaunchWritten] = proofs[envoyRelaunchWritten].suspend(firsts[envoyRelaunchWritten])
	for _, issue := range rig.issues {
		p, first, end := proofs[issue.name], firsts[issue.name], ends[issue.name]
		t.Run(issue.name, func(t *testing.T) {
			defer func() {
				if t.Failed() {
					t.Log(rig.diagnose())
				}
			}()
			p.t = t
			switch issue.name {
			case envoyRelaunchUnwritten:
				again := p.resumed(first, end, idleRigPlan{TakeTurn: true})
				p.unwrittenCardIsTakenFromTheRelay(first, end, again)
			case envoyRelaunchWritten:
				again := p.resumed(first, end, idleRigPlan{TakeTurn: true})
				p.writtenCardGoesAgainUnderAKeyOfItsOwn(first, end, again)
			case envoyRelaunchSpawned:
				retired, last := p.chargedToTheRetirement(first)
				again := p.relaunched(first, retired, last)
				p.newSessionGetsItsOwnCopy(first, again)
			}
		})
	}
}

// envoyRelaunchStoresNoSession keeps every session file of issue's role out of the rig's session
// table, as a store that lost the session leaves it: the pod's launcher refuses the resume of a
// file the table does not hold as a session gone (internal/launcher's sessionWritten), so each
// relaunch of that role forgets the session and spawns a fresh agent in the same try
// (supervise's startFresh). A trigger drops each such row as it is written, so no relaunch can
// find one, whenever it comes; the database is the rig's own (isolatedOutboxPool), so the
// trigger reaches no other test. The files are named for the issue and the role first
// (idleRigSessionFile), so the prefix matches the file of every process of that role and of no
// other issue's.
func envoyRelaunchStoresNoSession(r *idleWakeRig, issue idleRigIssue) {
	r.t.Helper()
	ctx := context.Background()
	if _, err := r.pool.Exec(ctx, `create table envoy_relaunch_lost_sessions (prefix text primary key)`); err != nil {
		r.t.Fatalf("make the table of session files no store holds: %v", err)
	}
	prefix := strings.TrimSuffix(idleRigSessionFile(issue.key, string(issue.role)), ".jsonl")
	if _, err := r.pool.Exec(ctx, `insert into envoy_relaunch_lost_sessions (prefix) values ($1)`, prefix); err != nil {
		r.t.Fatalf("name the session files of %s's %s as held by no store: %v", issue.key, issue.role, err)
	}
	if _, err := r.pool.Exec(ctx, `
		create function envoy_relaunch_lose_session() returns trigger language plpgsql as $$
		begin
			if exists (select 1 from envoy_relaunch_lost_sessions where left(new.path, length(prefix)) = prefix) then
				return null;
			end if;
			return new;
		end
		$$;
		create trigger envoy_relaunch_lost_session before insert or update on omp_session_files
			for each row execute function envoy_relaunch_lose_session();`); err != nil {
		r.t.Fatalf("keep the session files of %s's %s out of the session table: %v", issue.key, issue.role, err)
	}
}

// envoyRelaunchTask is the delivery id of the task the claim holds, as the store keeps it: the
// boot's start of the issue's phase queues it for the claim it launches.
func envoyRelaunchTask(t *testing.T, ctx context.Context, rig *idleWakeRig, token claim.Token) string {
	t.Helper()
	var id string
	idleRigEventually(t, "the task the claim "+string(token)+" holds", func() bool {
		err := rig.pool.QueryRow(ctx, "select delivery_id from pending_task_deliveries where claim_token = $1", string(token)).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the task the claim %s holds: %v", token, err)
		}
		return id != ""
	})
	return id
}

// envoyRelaunchProof is one case of the proof: the test it runs under, the rig, the issue and its
// claim, and the role the claim runs.
type envoyRelaunchProof struct {
	t     *testing.T
	ctx   context.Context
	rig   *idleWakeRig
	issue idleRigIssue
	token claim.Token
	role  string
}

// envoyRelaunchCopy is one copy of a task the listener's stream holds on a session's agent
// subject: the envelope as stored, and what the proof reads of the payload the daemon published
// beside the task's text (supervise's taskPayload) — the ids it names, never the task's words.
type envoyRelaunchCopy struct {
	envelope listenerwire.Envelope
	payload  struct {
		DeliveryID string `json:"delivery_id"`
		Claim      string `json:"claim"`
		Generation uint64 `json:"generation"`
		Task       string `json:"task"`
	}
}

// envoyRelaunchFirst is the task's first publish: its line's place among the claim's lines, the
// task's delivery id, the session the listener stored it for, the event id of that copy, and the
// generation of the process it went to.
type envoyRelaunchFirst struct {
	line       int
	delivery   string
	session    string
	eventID    string
	generation string
}

// envoyRelaunchEnd is the end of the first process that a case made, by the operator's suspension
// or the budget's retirement: the place among the claim's lines after which every line is later,
// and a moment after which nothing of that process is recorded.
type envoyRelaunchEnd struct {
	line int
	at   time.Time
}

// envoyRelaunchAgain is the relaunch after the end: the place of its launched line and the
// generation it names, and, where the case reads it, the key, the holder and the event id the
// task's first publish after it names.
type envoyRelaunchAgain struct {
	line       int
	generation string
	key        string
	session    string
	eventID    string
}

// firstPublish waits for the task's first publish and holds that the listener stored one copy of
// it for the session holding the claim's role, from the role's topic, under the task's delivery
// id, naming the claim and the generation of the process it went to, and that the session's
// process was relayed that copy. The daemon logs the listener's answer before it arms the bound
// for the take, so once a charge of the claim is logged, a task never logged as published was
// never published; the stream says the same in the listener's own words.
func (p *envoyRelaunchProof) firstPublish(delivery string) envoyRelaunchFirst {
	p.t.Helper()
	key, topic := envoyRelaunchForward+delivery, notify.RoleTopicPrefix+string(p.token)
	var lines []map[string]any
	published := -1
	idleRigEventually(p.t, "the first publish of task "+delivery+" to role topic "+topic+", or a charge of the claim", func() bool {
		lines = p.lines()
		published = envoyRelaunchLineAfter(lines, -1, envoyRelaunchPublishedLine, envoyRelaunchOfTask(delivery))
		return published >= 0 || envoyRelaunchLineAfter(lines, -1, envoyRelaunchChargedLine, nil) >= 0 ||
			envoyRelaunchLineAfter(lines, -1, envoyRelaunchRetiredLine, nil) >= 0
	})
	if published < 0 {
		p.t.Fatalf("the claim %s was charged for the take of task %s, which the daemon never published to role topic %s; the listener's stream holds %s of it on all sessions' agent subjects, want one under key %s",
			p.token, delivery, topic, envoyRelaunchEvents(p.storedOn(idleRigAgentSubjectPrefix+">", delivery)), key)
	}
	line := lines[published]
	session, eventID := envoyRelaunchField(line, "holder"), envoyRelaunchField(line, "eventID")
	if session == "" || eventID == "" || envoyRelaunchField(line, "key") != delivery || envoyRelaunchField(line, "repeat") != "false" {
		p.t.Fatalf("the first publish of task %s = %v; want it under the task's delivery id, answered with the holder and the event id of a copy the listener stored new", delivery, line)
	}
	launched := envoyRelaunchLineBefore(lines, published, envoyRelaunchLaunchedLine)
	if launched < 0 {
		p.t.Fatalf("the claim %s published task %s before any process of it was logged as launched", p.token, delivery)
	}
	first := envoyRelaunchFirst{line: published, delivery: delivery, session: session, eventID: eventID,
		generation: envoyRelaunchField(lines[launched], "generation")}
	p.copyHeld(first, session, delivery, eventID, first.generation)
	idleRigEventually(p.t, "the process of session "+session+" to be relayed copy "+eventID+" of task "+delivery, func() bool {
		return len(p.relayed(eventID, delivery, session)) > 0
	})
	p.t.Logf("task %s was published to %s, stored for session %s as event %s and relayed to its process (generation %s)",
		delivery, topic, session, eventID, first.generation)
	return first
}

// suspend ends the claim's first process with the operator's suspension, which keeps the task
// (supervise's SuspendSource.RetiresPhaseTask) and lets the process go, so the next ready publishes
// the task again (letGo). It holds the two things the suspended cases stand on. First, that the
// suspension recorded no work it ended: the claim is ready, in no turn, with nothing running, so
// recordEnd writes nothing, the task's next text is the text its first copy carried, and its next
// publish goes under the same key rather than under a key of its new text. Second, that no bound
// for the take ran out after a repeat before the suspension landed: that bound would move the
// task's key before the relaunch, which is the case's timing failing, not the daemon.
func (p *envoyRelaunchProof) suspend(first envoyRelaunchFirst) envoyRelaunchEnd {
	p.t.Helper()
	from := len(p.lines()) - 1
	path := "/legion/v1/operator/claims/" + string(p.token) + "/suspend"
	if status, body := p.rig.api.request(http.MethodPost, path, nil, true); status != http.StatusOK && status != http.StatusAccepted {
		p.t.Fatalf("the operator's suspension of %s = %d %s", p.token, status, body)
	}
	idleRigEventually(p.t, "the claim "+string(p.token)+" suspended", func() bool {
		return p.rig.api.claim(p.token).State == string(supervise.StateSuspended)
	})
	at := time.Now()
	lines := p.lines()
	if ended := envoyRelaunchLineAfter(lines, from, envoyRelaunchEndedLine, nil); ended >= 0 {
		p.t.Fatalf("the suspension of %s recorded work it ended (%v): the task's next text would carry its sentence, which this case, a resume with the task's text unchanged, does not set up",
			p.token, lines[ended])
	}
	for i := first.line + 1; i < len(lines); i++ {
		if lines[i]["msg"] == envoyRelaunchPublishedLine && envoyRelaunchField(lines[i], "delivery") == first.delivery &&
			envoyRelaunchField(lines[i], "key") != first.delivery {
			p.t.Fatalf("a bound for the take of task %s ran out after a repeat before the suspension landed (%v): the suspension came too late for this case's timing (envoyRelaunchTakeBound)",
				first.delivery, lines[i])
		}
	}
	return envoyRelaunchEnd{line: from, at: at}
}

// resumed sets the role process's plan for the relaunch — it takes the task now — and resumes the
// claim with the operator's resume, and holds that the relaunch resumed the session's file: the
// same session, and so the same holder of the role.
func (p *envoyRelaunchProof) resumed(first envoyRelaunchFirst, end envoyRelaunchEnd, plan idleRigPlan) envoyRelaunchAgain {
	p.t.Helper()
	p.rig.agents.setPlan(p.issue.key, p.role, plan)
	path := "/legion/v1/operator/claims/" + string(p.token) + "/resume"
	if status, body := p.rig.api.request(http.MethodPost, path, nil, true); status != http.StatusOK && status != http.StatusAccepted {
		p.t.Fatalf("the operator's resume of %s = %d %s", p.token, status, body)
	}
	var lines []map[string]any
	launched := -1
	idleRigEventually(p.t, "the relaunch of "+string(p.token)+" after its suspension", func() bool {
		lines = p.lines()
		launched = envoyRelaunchLineAfter(lines, end.line, envoyRelaunchLaunchedLine, nil)
		return launched >= 0
	})
	if envoyRelaunchField(lines[launched], "resumedBy") != "file" {
		p.t.Fatalf("the relaunch after the suspension = %v; want it to resume the session's file, the session %s", lines[launched], first.session)
	}
	return envoyRelaunchAgain{line: launched, generation: envoyRelaunchField(lines[launched], "generation")}
}

// unwrittenCardIsTakenFromTheRelay holds the resume of a session that never wrote the card: the
// frame it never acknowledged stayed on the session's consumer, so the resumed process is relayed
// the first publish's copy again, under its event id, and its take of that card is the take of
// the task and settles it. The relay comes as the session registers with Envoy, which can be
// before the claim's ready, and the claim keeps a card taken then for its ready. Nothing else of
// the task is stored: no publish went under another key, and the stream holds the first copy alone.
// A record of the copy after the suspension is the resumed process's: the first process recorded
// each stored message once, and the suspension had stopped it.
func (p *envoyRelaunchProof) unwrittenCardIsTakenFromTheRelay(first envoyRelaunchFirst, end envoyRelaunchEnd, again envoyRelaunchAgain) {
	p.t.Helper()
	idleRigEventually(p.t, "the resumed process of session "+first.session+" to be relayed copy "+first.eventID+" of task "+first.delivery+" again", func() bool {
		for _, relayed := range p.relayed(first.eventID, first.delivery, first.session) {
			if relayed.At.After(end.at) {
				return true
			}
		}
		return false
	})
	p.settled(first, again.line, first.eventID)
	lines := p.lines()
	for i := first.line + 1; i < len(lines); i++ {
		if lines[i]["msg"] == envoyRelaunchPublishedLine && envoyRelaunchField(lines[i], "delivery") == first.delivery &&
			envoyRelaunchField(lines[i], "key") != first.delivery {
			p.t.Fatalf("task %s was published under another key, a new card for a session that held the first one unwritten: %v", first.delivery, lines[i])
		}
	}
	if copies := p.storedOn(idleRigAgentSubjectPrefix+">", first.delivery); len(copies) != 1 ||
		copies[0].envelope.EventID != first.eventID || copies[0].envelope.DedupeKey != envoyRelaunchForward+first.delivery {
		p.t.Fatalf("the listener's stream holds %s of task %s on all sessions' agent subjects; want the first copy %s under key %s alone",
			envoyRelaunchEvents(copies), first.delivery, first.eventID, envoyRelaunchForward+first.delivery)
	}
}

// writtenCardGoesAgainUnderAKeyOfItsOwn holds the resume of a session that answered the frame
// `done`, as a session does once it wrote the card, whose take the daemon never read. The publish
// to the resumed session is a repeat: it stores nothing new and is relayed nowhere, and the event
// id the daemon keeps is the first copy's. The bound after it runs out with no take and is charged
// as a missed turn, and the next publish goes under the key `<delivery id>.<the repeat's event
// id>`, an event id no stored message carries: a new copy for the same session, naming the same
// delivery and the relaunch's generation, which the resumed process is relayed and takes, and that
// take settles the task. Nothing else of the task reaches the resumed process.
func (p *envoyRelaunchProof) writtenCardGoesAgainUnderAKeyOfItsOwn(first envoyRelaunchFirst, end envoyRelaunchEnd, again envoyRelaunchAgain) {
	p.t.Helper()
	var lines []map[string]any
	repeat, renewed := -1, -1
	idleRigEventually(p.t, "the publishes of task "+first.delivery+" after the resume: a repeat, and one bound later a copy under a key of its own", func() bool {
		lines = p.lines()
		repeat = envoyRelaunchLineAfter(lines, again.line, envoyRelaunchPublishedLine, envoyRelaunchOfTask(first.delivery))
		if repeat < 0 {
			return false
		}
		renewed = envoyRelaunchLineAfter(lines, repeat, envoyRelaunchPublishedLine, envoyRelaunchOfTask(first.delivery))
		return renewed >= 0
	})
	if line := lines[repeat]; envoyRelaunchField(line, "key") != first.delivery || envoyRelaunchField(line, "holder") != first.session ||
		envoyRelaunchField(line, "repeat") != "true" || envoyRelaunchField(line, "eventID") != first.eventID {
		p.t.Fatalf("the first publish of task %s after the resume = %v; want it to the same session %s under the task's delivery id, answered as a repeat, the daemon keeping event %s",
			first.delivery, line, first.session, first.eventID)
	}
	bound := envoyRelaunchLineAfter(lines, repeat, envoyRelaunchNoTakeLine, envoyRelaunchOfTask(first.delivery))
	charged := envoyRelaunchLineAfter(lines, repeat, envoyRelaunchChargedLine, nil)
	if bound < 0 || bound > renewed || charged < 0 || charged > renewed ||
		envoyRelaunchField(lines[charged], "outcome") != string(legionruntime.OutcomeNoTurnStarted) {
		p.t.Fatalf("between the repeat of task %s and its next publish the claim's lines hold the bound's end at %d and the charge at %d (next publish at %d); want the bound for the take run out and charged as a turn the task never started",
			first.delivery, bound, charged, renewed)
	}
	line := lines[renewed]
	key, eventID := envoyRelaunchField(line, "key"), envoyRelaunchField(line, "eventID")
	suffix, ok := strings.CutPrefix(key, first.delivery+".")
	if !ok || !envoyRelaunchEventID.MatchString(suffix) || suffix == first.eventID || envoyRelaunchField(line, "holder") != first.session ||
		envoyRelaunchField(line, "repeat") != "false" || eventID == "" || eventID == first.eventID {
		p.t.Fatalf("the publish of task %s one bound after the repeat = %v; want it to session %s under %s.<the repeat's event id>, answered with a copy stored new",
			first.delivery, line, first.session, first.delivery)
	}
	p.copyHeld(first, first.session, key, eventID, again.generation)
	p.oneCopy(first)
	idleRigEventually(p.t, "the resumed process of session "+first.session+" to be relayed copy "+eventID+" of task "+first.delivery, func() bool {
		return len(p.relayed(eventID, first.delivery, first.session)) > 0
	})
	p.settled(first, renewed, eventID)
	for _, relayed := range p.rig.agents.prompts(p.issue.key, p.role) {
		if relayed.Delivery == first.delivery && relayed.At.After(end.at) && relayed.ID != eventID {
			p.t.Fatalf("the resumed process of session %s was relayed task %s as event %s; want nothing of it but the new copy %s, its session having acknowledged the first",
				first.session, first.delivery, relayed.ID, eventID)
		}
	}
	p.t.Logf("after the repeat the task went under key %s as event %s, which the resumed session took", key, eventID)
}

// chargedToTheRetirement waits for the retirement that ends the charges for the take of the task,
// which the session never takes, and holds what led to it: each bound that ran out was charged as
// a turn the task never started (OutcomeNoTurnStarted), as many as the budget allows, and each
// publish between went to the same session. A publish under the key the task went under last is a
// repeat, which stores nothing new and leaves the daemon the event id it kept; the bound after a
// repeat sends the task under `<delivery id>.<the repeat's event id>`, a copy stored new for the
// same session, naming the same delivery. It answers the retirement and the key the task went
// under last before it.
func (p *envoyRelaunchProof) chargedToTheRetirement(first envoyRelaunchFirst) (envoyRelaunchEnd, string) {
	p.t.Helper()
	limit := p.rig.cfg.PromptFailureLimit
	var lines []map[string]any
	at := -1
	idleRigEventually(p.t, "the retirement of "+string(p.token)+" after the charges for the take of task "+first.delivery, func() bool {
		lines = p.lines()
		at = envoyRelaunchLineAfter(lines, first.line, envoyRelaunchRetiredLine, nil)
		return at >= 0
	})
	retired := lines[at]
	if envoyRelaunchField(retired, "outcome") != string(legionruntime.OutcomeNoTurnStarted) ||
		envoyRelaunchField(retired, "promptFailures") != strconv.Itoa(limit) {
		p.t.Fatalf("the retirement = %v; want it after %d charges of a turn the task never started (%s)", retired, limit, legionruntime.OutcomeNoTurnStarted)
	}
	key, eventID := first.delivery, first.eventID
	bounds, repeats, renewals, repeated := 0, 0, 0, false
	for i := first.line + 1; i < at; i++ {
		line := lines[i]
		switch line["msg"] {
		case envoyRelaunchChargedLine:
			if envoyRelaunchField(line, "outcome") != string(legionruntime.OutcomeNoTurnStarted) {
				p.t.Fatalf("a charge before the retirement = %v; want each one a turn the task never started", line)
			}
		case envoyRelaunchNoTakeLine:
			if envoyRelaunchField(line, "delivery") == first.delivery {
				bounds++
			}
		case envoyRelaunchPublishedLine:
			if envoyRelaunchField(line, "delivery") != first.delivery {
				continue
			}
			if envoyRelaunchField(line, "holder") != first.session {
				p.t.Fatalf("a publish of task %s before the retirement = %v; want it to the same session %s", first.delivery, line, first.session)
			}
			if envoyRelaunchField(line, "repeat") == "true" {
				repeats, repeated = repeats+1, true
				if envoyRelaunchField(line, "key") != key || envoyRelaunchField(line, "eventID") != eventID {
					p.t.Fatalf("a repeat of task %s before the retirement = %v; want it under the key %s the task went under last, the daemon keeping event %s",
						first.delivery, line, key, eventID)
				}
				continue
			}
			next, stored := envoyRelaunchField(line, "key"), envoyRelaunchField(line, "eventID")
			suffix, ok := strings.CutPrefix(next, first.delivery+".")
			if !repeated || !ok || !envoyRelaunchEventID.MatchString(suffix) || suffix == eventID || stored == "" || stored == eventID {
				p.t.Fatalf("a publish of task %s stored new before the retirement = %v; want one only a bound after a repeat, under %s.<the repeat's event id>, with an event id of its own",
					first.delivery, line, first.delivery)
			}
			p.copyHeld(first, first.session, next, stored, first.generation)
			key, eventID, repeated = next, stored, false
			renewals++
		}
	}
	if bounds < limit || repeats == 0 || renewals == 0 {
		p.t.Fatalf("before the retirement the bound for the take of task %s ran out %d times, and the task was published as a repeat %d times and under a key of its own %d times; want at least %d, one and one",
			first.delivery, bounds, repeats, renewals, limit)
	}
	p.oneCopy(first)
	when, err := time.Parse(time.RFC3339Nano, envoyRelaunchField(retired, "time"))
	if err != nil {
		p.t.Fatalf("read the moment of the retirement %v: %v", retired, err)
	}
	p.t.Logf("the take bound ran out %d times before the retirement at %s; the task went to session %s as a repeat %d times and under a key of its own %d times, last under %s",
		bounds, when.Format(time.RFC3339Nano), first.session, repeats, renewals, key)
	return envoyRelaunchEnd{line: at, at: when}, key
}

// relaunched waits for the relaunch after the retirement and the task's first publish after it,
// and holds that the relaunch spawned a fresh agent, whose session is a new holder of the role, and
// that the publish went to that new session as a copy stored new for it. The publish keeps the
// last key because Envoy deduplicates only within a holder.
func (p *envoyRelaunchProof) relaunched(first envoyRelaunchFirst, retired envoyRelaunchEnd, last string) envoyRelaunchAgain {
	p.t.Helper()
	var lines []map[string]any
	launched, published := -1, -1
	idleRigEventually(p.t, "the relaunch of "+string(p.token)+" and its first publish of task "+first.delivery, func() bool {
		lines = p.lines()
		launched = envoyRelaunchLineAfter(lines, retired.line, envoyRelaunchLaunchedLine, nil)
		if launched < 0 {
			return false
		}
		published = envoyRelaunchLineAfter(lines, launched, envoyRelaunchPublishedLine, envoyRelaunchOfTask(first.delivery))
		return published >= 0
	})
	launch, publish := lines[launched], lines[published]
	if envoyRelaunchField(launch, "resumedBy") != "none" {
		p.t.Fatalf("the relaunch after the retirement = %v; want its process spawned fresh, no store holding the session's file", launch)
	}
	again := envoyRelaunchAgain{line: launched, generation: envoyRelaunchField(launch, "generation"), key: envoyRelaunchField(publish, "key"),
		session: envoyRelaunchField(publish, "holder"), eventID: envoyRelaunchField(publish, "eventID")}
	if again.key != last || again.session == "" || again.session == first.session ||
		envoyRelaunchField(publish, "repeat") != "false" || again.eventID == "" || again.eventID == first.eventID {
		p.t.Fatalf("the publish of task %s after the spawn = %v; want a new copy under the existing key %s for a holder other than %s",
			first.delivery, publish, last, first.session)
	}
	p.t.Logf("the relaunch spawned generation %s and published task %s under key %s to session %s (event %s)",
		again.generation, first.delivery, again.key, again.session, again.eventID)
	return again
}

// newSessionGetsItsOwnCopy checks that the listener stored the task for the new session under its
// existing key, with the same delivery and claim and the new launch's generation. The message
// tells the new session which session it replaced, and the old session keeps its original copy.
func (p *envoyRelaunchProof) newSessionGetsItsOwnCopy(first envoyRelaunchFirst, again envoyRelaunchAgain) {
	p.t.Helper()
	stored := p.copyHeld(first, again.session, again.key, again.eventID, again.generation)
	if !strings.Contains(stored.payload.Task, "The session this claim ran before this one, "+strconv.Quote(first.session)) ||
		strings.Contains(stored.payload.Task, "This message replaces the earlier copy of task "+first.delivery) {
		p.t.Fatalf("the task for fresh session %s = %q, want it to name the abandoned session %s without claiming to replace a card shown to the fresh session",
			again.session, stored.payload.Task, first.session)
	}
	p.oneCopy(first)
	idleRigEventually(p.t, "the process of the new session "+again.session+" to be relayed copy "+again.eventID+" of task "+first.delivery, func() bool {
		return len(p.relayed(again.eventID, first.delivery, again.session)) > 0
	})
}

// settled waits for the agent's take of the task after the line at from, and holds that the take
// was of the card eventID and that the turn that took it settled the task: the store marks the
// task's turn ran (carried_ran) or has retired its row. A turn the machine reads as leaving the
// task unworked keeps it instead (taskErrored), which fails here by its line.
func (p *envoyRelaunchProof) settled(first envoyRelaunchFirst, from int, eventID string) {
	p.t.Helper()
	var lines []map[string]any
	took := -1
	idleRigEventually(p.t, "the take of task "+first.delivery+" from card "+eventID, func() bool {
		lines = p.lines()
		took = envoyRelaunchLineAfter(lines, from, envoyRelaunchTookLine, envoyRelaunchOfTask(first.delivery))
		return took >= 0
	})
	if envoyRelaunchField(lines[took], "eventID") != eventID {
		p.t.Fatalf("the take of task %s = %v; want it from the card of event %s", first.delivery, lines[took], eventID)
	}
	kept := -1
	idleRigEventually(p.t, "the turn that took task "+first.delivery+" to settle it", func() bool {
		kept = envoyRelaunchLineAfter(p.lines(), took, envoyRelaunchKeptLine, envoyRelaunchOfTask(first.delivery))
		return kept >= 0 || p.ran(first.delivery)
	})
	if kept >= 0 {
		p.t.Fatalf("the turn that took task %s from card %s left it unworked, and the daemon kept it: %v", first.delivery, eventID, p.lines()[kept])
	}
}

// ran is whether the store marks the turn of the task delivery ran, or holds the task no more for
// the claim, its row retired.
func (p *envoyRelaunchProof) ran(delivery string) bool {
	p.t.Helper()
	var ran bool
	err := p.rig.pool.QueryRow(p.ctx, "select carried_ran from pending_task_deliveries where claim_token = $1 and delivery_id = $2",
		string(p.token), delivery).Scan(&ran)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return true
	case err != nil:
		p.t.Fatalf("read the task %s the claim %s holds: %v", delivery, p.token, err)
	}
	return ran
}

// copyHeld holds that the listener's stream holds one copy of the task for session under the
// forward of key, and that it is the copy eventID the daemon was answered with, stored from the
// claim's role topic, its payload naming the task's delivery, the claim and generation.
func (p *envoyRelaunchProof) copyHeld(first envoyRelaunchFirst, session, key, eventID, generation string) envoyRelaunchCopy {
	p.t.Helper()
	topic := notify.RoleTopicPrefix + string(p.token)
	copies := envoyRelaunchUnder(p.storedOn(idleRigAgentSubjectPrefix+session, first.delivery), key)
	if len(copies) != 1 || copies[0].envelope.EventID != eventID {
		p.t.Fatalf("the listener's stream holds %s for session %s under key %s; want the one copy %s the daemon was answered with",
			envoyRelaunchEvents(copies), session, envoyRelaunchForward+key, eventID)
	}
	stored := copies[0]
	if stored.envelope.Topic != topic || stored.payload.DeliveryID != first.delivery || stored.payload.Claim != string(p.token) ||
		strconv.FormatUint(stored.payload.Generation, 10) != generation {
		p.t.Fatalf("the copy %s stored for session %s came from topic %q naming %+v; want it from %s naming task %s, claim %s and generation %s",
			eventID, session, stored.envelope.Topic, stored.payload, topic, first.delivery, p.token, generation)
	}
	return stored
}

// oneCopy holds that the listener's stream holds the first publish's copy alone for the first
// session under the task's delivery id: no publish since stored anything new under that key.
func (p *envoyRelaunchProof) oneCopy(first envoyRelaunchFirst) {
	p.t.Helper()
	copies := envoyRelaunchUnder(p.storedOn(idleRigAgentSubjectPrefix+first.session, first.delivery), first.delivery)
	if len(copies) != 1 || copies[0].envelope.EventID != first.eventID {
		p.t.Fatalf("the listener's stream holds %s for session %s under key %s; want the first copy %s alone",
			envoyRelaunchEvents(copies), first.session, envoyRelaunchForward+first.delivery, first.eventID)
	}
}

// storedOn is every copy of the task delivery that the listener's stream (ENVOY_NOTIFICATIONS)
// holds on subject, a session's agent subject or a wildcard over them, under the dedupe key of a
// role publish's forward of any key of the task — its delivery id, or a key a later publish of it
// went under (`<delivery id>.<event id>`) — oldest first. It reads with an ordered consumer of its
// own, which leaves nothing behind, and with a waiting pull under the test's deadline, since the
// stream's count of what it holds is read first and every message counted is stored.
func (p *envoyRelaunchProof) storedOn(subject, delivery string) []envoyRelaunchCopy {
	p.t.Helper()
	stream, err := p.rig.js.Stream(p.ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatalf("open the listener's stream: %v", err)
	}
	info, err := stream.Info(p.ctx, jetstream.WithSubjectFilter(subject))
	if err != nil {
		p.t.Fatalf("read the listener's stream on %s: %v", subject, err)
	}
	// A wildcard filter answers each subject it matched, so the count held is their sum.
	var held uint64
	for _, count := range info.State.Subjects {
		held += count
	}
	if held == 0 {
		return nil
	}
	consumer, err := stream.OrderedConsumer(p.ctx, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverAllPolicy, InactiveThreshold: 30 * time.Second,
	})
	if err != nil {
		p.t.Fatalf("read %s: %v", subject, err)
	}
	forward := envoyRelaunchForward + delivery
	var copies []envoyRelaunchCopy
	for read := uint64(0); read < held; {
		batch, err := consumer.Fetch(int(held-read), jetstream.FetchContext(p.ctx))
		if err != nil {
			p.t.Fatalf("fetch %s: %v", subject, err)
		}
		got := 0
		for msg := range batch.Messages() {
			got++
			var stored envoyRelaunchCopy
			if err := json.Unmarshal(msg.Data(), &stored.envelope); err != nil {
				p.t.Fatalf("decode a message the stream holds on %s: %v", msg.Subject(), err)
			}
			if stored.envelope.DedupeKey != forward && !strings.HasPrefix(stored.envelope.DedupeKey, forward+".") {
				continue
			}
			if err := json.Unmarshal([]byte(stored.envelope.Payload), &stored.payload); err != nil {
				p.t.Fatalf("decode the payload of copy %s on %s: %v", stored.envelope.EventID, msg.Subject(), err)
			}
			copies = append(copies, stored)
		}
		if err := batch.Error(); err != nil && got == 0 {
			p.t.Fatalf("fetch %s: %v", subject, err)
		}
		read += uint64(got)
	}
	return copies
}

// envoyRelaunchUnder is the copies stored under the forward of key.
func envoyRelaunchUnder(copies []envoyRelaunchCopy, key string) []envoyRelaunchCopy {
	var under []envoyRelaunchCopy
	for _, stored := range copies {
		if stored.envelope.DedupeKey == envoyRelaunchForward+key {
			under = append(under, stored)
		}
	}
	return under
}

// relayed is every copy of the task delivery under eventID that a process of the role was relayed
// while it was session, in the order the rig recorded them: the role process files a relayed task
// under the delivery its payload names (idleRigAgents.prompts), each process once per stored
// message.
func (p *envoyRelaunchProof) relayed(eventID, delivery, session string) []idleRigMessage {
	var relayed []idleRigMessage
	for _, message := range p.rig.agents.prompts(p.issue.key, p.role) {
		if message.ID == eventID && message.Delivery == delivery && message.Session == session {
			relayed = append(relayed, message)
		}
	}
	return relayed
}

// lines is every line of the daemon's log the claim's machine wrote, in the order it wrote them:
// the machine names its claim on each (supervise's Machine log).
func (p *envoyRelaunchProof) lines() []map[string]any {
	var lines []map[string]any
	for line := range strings.SplitSeq(p.rig.logs.String(), "\n") {
		var entry map[string]any
		if line == "" || json.Unmarshal([]byte(line), &entry) != nil || entry["claim"] != string(p.token) {
			continue
		}
		lines = append(lines, entry)
	}
	return lines
}

// envoyRelaunchLineAfter is the place of the first of lines after from that says msg and that
// match, where one is given, holds for; -1 where none does.
func envoyRelaunchLineAfter(lines []map[string]any, from int, msg string, match func(map[string]any) bool) int {
	for i := from + 1; i < len(lines); i++ {
		if lines[i]["msg"] == msg && (match == nil || match(lines[i])) {
			return i
		}
	}
	return -1
}

// envoyRelaunchLineBefore is the place of the last of lines before until that says msg; -1 where
// none does.
func envoyRelaunchLineBefore(lines []map[string]any, until int, msg string) int {
	for i := until - 1; i >= 0; i-- {
		if lines[i]["msg"] == msg {
			return i
		}
	}
	return -1
}

// envoyRelaunchOfTask matches a line that names the task delivery.
func envoyRelaunchOfTask(delivery string) func(map[string]any) bool {
	return func(line map[string]any) bool { return envoyRelaunchField(line, "delivery") == delivery }
}

// envoyRelaunchField is a line's attribute as the line wrote it, "" for one it does not carry.
func envoyRelaunchField(line map[string]any, name string) string {
	value, ok := line[name]
	if !ok {
		return ""
	}
	return fmt.Sprint(value)
}

// envoyRelaunchEvents names the copies by their dedupe keys and event ids, for a failure that
// reads them.
func envoyRelaunchEvents(copies []envoyRelaunchCopy) string {
	events := make([]string, 0, len(copies))
	for _, stored := range copies {
		events = append(events, stored.envelope.DedupeKey+"="+stored.envelope.EventID)
	}
	return fmt.Sprintf("%d copies %v", len(copies), events)
}
