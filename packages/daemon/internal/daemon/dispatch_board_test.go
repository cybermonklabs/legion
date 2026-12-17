package daemon

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// liveRepo is the repository every issue a live proof and the idle rig seed is on.
const liveRepo = "acme/widgets"

// liveDispatch is workflowConfig's Dispatch stand-in — the calls every boot makes and an empty
// issue list — grown into the board the daemon reads and writes: it holds each issue's status, parent and
// labels, and the priorities of an issue a test gives them (prioritize), as Dispatch's own board does,
// answers the read of one issue's row the daemon makes (dispatch.Client.IssueRow: the outbox's
// before a status write, a release's walk up an issue's parent chain, an event's walk up its
// Dispatch chain to the top) and the read of its children for a close (dispatch.Client's
// IssueChildren) with no child, and Dispatch's /api/v1 detail of an issue, and 404s an issue it
// does not hold, records every status and message the daemon posted, so a step can read back what
// the daemon told Dispatch and tell a write that never came from one it cannot see, and moves the
// issue past each of them, as Dispatch appends an event for each (lastSeq), serves the handoff
// records a step seeds (handoff), which a
// phase completion names and the daemon reads back, serves the event log a test seeds of an issue
// (logEvents) to the daemon's read of it after a cursor, recording each such read (issueLogReads),
// and takes the record of each step the daemon
// writes (putStep), the rating a retro gave the plan (putRating), the experiment and the variant of
// the record's issue (putExperiment) and the plan of each run (putPlan) from the daemon's own
// session alone, as Dispatch's routes take them, and refuses a write whose id names another issue's
// record or plan 409 STEP_OTHER_ISSUE or PLAN_OTHER_ISSUE, as Dispatch's store
// does, keeping nothing of it. It keeps the content of each close-wait.md the daemon uploads,
// by issue, for a test to read back (takeCloseWait, closeWaitsOf); its token read answers a missing
// document's 404. The results read, with or without ?at=, answers the checks a test gives an issue
// (verify, showResults), or no Verification document and no check when none are given
// (serveResults). A Verification document given by verify has those checks as its version's
// blocks and no review; one given by showResults has an approved version 1 with no check block
// (serveVerification). It serves an issue's retained event log, the events a test retained
// (retainStatusChange, retainIssueUpdate, retainCue) and the status writes it retained
// (takeStatusWrite), as Dispatch pages it, and the empty log of every other issue (serveEvents).
// It also stores the Dispatch events a test gives it, by issue and id, and answers the daemon's
// read-back of one (GET /api/v1/issues/{key}/events?ids=<id>, readEvent) as Dispatch's feed does.
// Its global log (readLog) includes project events and ends at the test's safe horizon. It serves
// the event log of an issue a test feeds (logAfter), answers its parked listing (parkedListing)
// and the forward-merge read of a pair a test shows in a repository (answerForwardMerge,
// answerForwardMergeOn), can hold document reads, status writes, delivery-rank reads and
// forward-merge reads (holdDocument, holdWrites, holdRankReads, holdForwardMerges), and can refuse
// an issue's next unmarked status write once 409 ISSUE_CHANGED, moving and recording nothing of it
// (refuseNextStatusWrite, statusWriteRefused).
// Anything else is a call a live proof does not expect, and fails the test as workflowConfig's
// stand-in does.
type liveDispatch struct {
	t       *testing.T
	project string
	// url is the board's own server, which a caller's DispatchURL names.
	url string
	// lists is whether GET /api/v1/issues answers the issues the board holds or an empty list.
	// The idle rig sets it, because its daemon's boot lingers closed every recorded issue the
	// listing does not hold; a live proof leaves it false, seeding its own admission instead, so
	// the boot's reconcile admits nothing of its own behind the driver's back, until a restart
	// proof turns it on (listing) while no daemon runs, for the next boot's listing to read, or a
	// mirror-only todo proof turns it on while the daemon runs, after its real close, for the
	// next controller turn's listing to read.
	lists bool
	mu    sync.Mutex
	// issues is each issue as this board holds it, the daemon's writes applied.
	issues map[string]liveDispatchIssue
	posted []liveDispatchWrite
	// handoffs is each seeded handoff record by its id, as GET /api/v1/handoffs/{id} answers it.
	handoffs map[string]map[string]any
	// steps is each step record the daemon wrote, by its id, its fields as the writes left them;
	// stepOrder is the ids in the order of their first write.
	steps     map[string]map[string]any
	stepOrder []string
	// plans is each plan the daemon wrote, by its id, its fields as the first write set them.
	plans map[string]map[string]any
	// logs is the event log a test seeded of each issue (logEvents), oldest first, and reads is
	// every read the daemon made of an issue's log after a cursor, as key>after, in order.
	logs  map[string][]json.RawMessage
	reads []string
	// approvals is the approval of each document a test showed (shownApprovals.approve).
	approvals shownApprovals
	// unreadChecks models an unavailable Verification read for a named issue. A recorded
	// production failure remains a reason, but cannot start the next change before that read.
	unreadChecks map[string]bool
	// events is each event the board stores, by its issue and then its id, as Dispatch's event
	// feed answers GET /api/v1/issues/{key}/events?ids=<id> (storeEvent, storeNext, readEvent),
	// and idReads is each such read the daemon made, oldest first. numbered is the id storeNext
	// gave the last event it numbered, 0 for none.
	events   map[string]map[int64]json.RawMessage
	idReads  []liveDispatchIDRead
	numbered int64
	// logHorizon caps the global log at a proven id. Nil uses the newest stored id.
	logHorizon *int64
	logReads   []liveDispatchLogRead
	// rankInputs adds the visible inputs of a rank decision to fixtureRank's own read set.
	rankInputs dispatch.RankReadSet
	// rankRequests counts the delivery-rank requests the board has answered (rankReadCount).
	rankRequests int
	heldRank     chan struct{}
	// held is each document whose reads (GET /api/v1/artifacts/{id}) wait until the test releases
	// them (holdDocument), and heldWrites, while it is set, holds every status write the same way
	// (holdWrites), so a row the outbox queued stays in the outbox until the test lets it go.
	held       map[string]chan struct{}
	heldWrites chan struct{}
	// heldArrivals signals the first request that reaches each document's hold. readPaths, when
	// set, counts GET requests as they arrive, including callers that give up while held.
	heldArrivals map[string]chan struct{}
	readPaths    map[string]int
	// parkedListing has a project listing filtered by status, the read of
	// dispatch.Client.ParkedLabelled, answer every root the board holds handed to Legion at one of
	// those statuses, whether or not the board lists (lists).
	parkedListing bool
	// fed is each issue whose stored event log the board serves (feed), with the last_seq its
	// reads answer where the issue's own sequence (sequence) is no newer. GET
	// /api/v1/issues/{key}/events?after=<seq> answers the events it stores of the issue. Every other
	// issue's log is its retained log (serveEvents), empty where none was retained.
	fed map[string]int64
	// reviewLists is the review list of each document a test shows one of (showReviews), as GET
	// /api/v1/artifacts/{id}/reviews answers it; every other document's list is Dispatch's 404.
	reviewLists map[string]string
	// markdown, where a test sets it, is every document version's text (GET
	// /api/v1/artifacts/{id}/versions/{n}) but those texts names and a Verification document's
	// (verify), as the read of a basis's requirement blocks and of a root's own checks takes it; ""
	// leaves that route unmodelled.
	// documents, where a test sets it, is the document listing every issue answers (GET
	// /api/v1/issues/{key}/artifacts).
	markdown  string
	texts     map[string]string
	documents string
	// verifications is the Verification document of each issue a test gives checks (verify), by
	// the issue's key, and closeWaits the content of each close-wait.md the daemon uploaded, by
	// its issue, oldest first (takeCloseWait, closeWaitsOf).
	verifications map[string]liveVerification
	closeWaits    map[string][]string
	// refusing is each issue whose next unmarked status write the board refuses once,
	// 409 ISSUE_CHANGED (refuseNextStatusWrite), and refused each issue whose armed refusal the
	// board made (statusWriteRefused).
	refusing, refused map[string]bool
	// retained is the event log a test retained of an issue (retainIssueUpdate), by its key,
	// oldest first, which serveEvents pages for an issue the board does not feed.
	retained map[string][]liveDispatchEvent
	// retainedWrites opts an issue into retaining the actual status requests as issue events.
	// Every other issue's unmarked status write retains no event and is answered {}; a marked
	// write is retained for every issue (takeStatusWrite).
	retainedWrites map[string]bool
	// results is the answer a test shows for an issue's checks; absent means no Verification.
	// verify supplies checks and their unapproved document separately in verifications.
	results map[string]dispatch.IssueResults
	// replyHolds pauses one actual status response after the board has retained its write.
	replyHolds map[string]*liveStatusReplyHold
	// pullRequests is the pull requests Dispatch attributes to an issue (attributePullRequest), by
	// its key, in the order a test attributed them: every row read of the issue carries them, and
	// [] for an issue a test attributed none to, as Dispatch answers for an issue with none.
	pullRequests map[string][]map[string]any
	// forwardMerges is the answer of each forward-merge read a test shows (answerForwardMerge,
	// answerForwardMergeOn), by its repository, base, from and to (forwardMergeOf);
	// forwardMergeReads is each such read the board answered, oldest first, as forwardMergeKey
	// names it; and heldForwardMerges, while it is set, holds every such read (holdForwardMerges).
	// A read of a pair no test showed in its repository is a call a proof does not expect.
	forwardMerges     map[string]dispatch.ForwardMergeAnswer
	forwardMergeReads []string
	heldForwardMerges chan struct{}
}

// refuseNextStatusWrite arms the board to refuse the next status write of key (PATCH
// /api/v1/issues/{key}) once, 409 with Dispatch's body of ISSUE_CHANGED, as Dispatch refuses a
// write fenced on a sequence that an event changing no status has moved past since the writer's
// read: the board neither moves key nor records the write. Every later write is taken as before.
func (b *liveDispatch) refuseNextStatusWrite(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refusing == nil {
		b.refusing, b.refused = map[string]bool{}, map[string]bool{}
	}
	b.refusing[key] = true
}

// statusWriteRefused says whether the board made the refusal armed for key (refuseNextStatusWrite).
func (b *liveDispatch) statusWriteRefused(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refused[key]
}

// liveVerification is the Verification document of an issue a test gives checks (verify): the
// document's id and its checks as Dispatch's results read answers them.
type liveVerification struct {
	document string
	checks   []dispatch.CheckBlock
}

// liveDispatchEvent is one event of an issue's retained event log: its sequence, and the event as
// GET /api/v1/issues/{key}/events serves it.
type liveDispatchEvent struct {
	seq int64
	raw json.RawMessage
}

// approve shows a person's approval of version approved of artifact at its latest version latest.
func (b *liveDispatch) approve(artifact string, approved, latest int) {
	b.approvals.approve(artifact, approved, latest)
}

// shownApprovals is the approval a test shows Dispatch holding of each document, as Dispatch
// answers GET /api/v1/artifacts/{id} with no hash-gate field: the answer the read before each
// start the design gate holds (the outbox's designGateStandsInDispatch), and the gate seed, read.
// A test that opens or closes a gate by writing its row shows the same approval here, as Dispatch
// would hold it, so the read finds what the record says and a seed changes nothing.
type shownApprovals struct {
	mu     sync.Mutex
	bodies map[string]string
}

// approve shows a person's approval of version approved of artifact at its latest version latest
// (liveApprover): it stands only where approved is latest (dispatch.Approval.Stands), and it opens
// a gate, since an approval that names nobody, or no person, opens nothing.
func (s *shownApprovals) approve(artifact string, approved, latest int) {
	s.showBody(artifact, fmt.Sprintf(`{"approval":{"state":"approved","version":%d,"latest_version":%d,"by":{"kind":"user","id":%q}}}`,
		approved, latest, liveApprover))
}

// liveApprover is the person whose approval shownApprovals.approve shows.
const liveApprover = "a-person"

// body is the GET body of artifact the test showed, "" for none.
func (s *shownApprovals) body(artifact string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[artifact]
}

// showBody shows body as the GET body of artifact, Dispatch's whole answer of the document: an
// approval by a named reviewer, of a kind, a carry, or none at all.
func (s *shownApprovals) showBody(artifact, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bodies == nil {
		s.bodies = map[string]string{}
	}
	s.bodies[artifact] = body
}

// serve answers req with the body of the document it reads where it is a GET of a document the
// test showed (approve), as Dispatch answers GET /api/v1/artifacts/{id}, and says whether it did;
// every other request is the caller's. A board serves it ahead of servedBootCall, whose answer for
// a document is one nobody has asked to approve.
func (s *shownApprovals) serve(w http.ResponseWriter, req *http.Request) bool {
	shown := s.body(strings.TrimPrefix(req.URL.Path, "/api/v1/artifacts/"))
	if req.Method != http.MethodGet || !strings.HasPrefix(req.URL.Path, "/api/v1/artifacts/") || shown == "" {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, shown)
	return true
}

// liveDispatchIssue is one issue as the board holds it: its status, its parent ("" for none),
// whether it is handed to Legion, which its labels say, its priorities, nil for an issue the
// test gave none, the sequence of the newest event a test retained or the board appended, 0 for
// none, which every reader takes into the issue's one sequence (lastSeq): retainIssueUpdate sets
// it to the event it retains, trackStatusWrites sets it, retainCue advances it, and every status
// write the board takes (takeStatusWrite) and every message posted on the issue (record) move it
// past the issue's newest event (appendEvent), as Dispatch appends an event for each, while place leaves it;
// its board rank and event sequence, "" and 0 for an issue the test gave none (sequence), which
// the board answers as rank U at sequence 1; and the keys its blocked_by links name, nil for an
// issue the test linked to none (block), whose answer then carries no such key.
type liveDispatchIssue struct {
	status, parent string
	handed         bool
	priority       *liveDispatchPriority
	listedSeq      int64
	rank           string
	seq            int64
	blockedBy      []string
	// primary is the issue's primary document, "" for none (placeParked).
	primary string
}

// liveDispatchPriority is an issue's priorities as a Dispatch that resolves them serves them (J1 of
// dispatch://INFRA-5793): own is the issue's own priority and resolved the one Dispatch resolves it
// to, each a level from 0 for P0 to 3 for P3 or nil for null, and from the key of the issue the
// resolved one comes from, "" for null, where it is the issue's own or none.
type liveDispatchPriority struct {
	own, resolved *int
	from          string
}

// fields is the three keys a Dispatch that resolves priorities writes beside each other on an
// issue it serves, the body of a read and the issue of an event alike: `priority`,
// `resolved_priority` and `priority_from`, each null where it names none.
func (p liveDispatchPriority) fields() map[string]any {
	var from any
	if p.from != "" {
		from = p.from
	}
	return map[string]any{"priority": p.own, "resolved_priority": p.resolved, "priority_from": from}
}

// liveDispatchWrite is one write the daemon made to Dispatch: a status it set on an issue, or a
// message it posted on one.
type liveDispatchWrite struct {
	Issue  string
	Status string
	Body   string
}

// newLiveDispatch is the board on a server of its own, closed with the test: a caller points its
// configuration at url.
func newLiveDispatch(t *testing.T, project string) *liveDispatch {
	t.Helper()
	b := &liveDispatch{t: t, project: project, issues: map[string]liveDispatchIssue{}, handoffs: map[string]map[string]any{},
		steps: map[string]map[string]any{}, plans: map[string]map[string]any{}, logs: map[string][]json.RawMessage{},
		retained: map[string][]liveDispatchEvent{}, retainedWrites: map[string]bool{},
		results: map[string]dispatch.IssueResults{}, replyHolds: map[string]*liveStatusReplyHold{}}
	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	b.url = server.URL
	return b
}

// show puts key on the board at status, a root handed to Legion, as the seeded fixture stands on
// Dispatch before the daemon writes anything.
func (b *liveDispatch) show(key, status string) {
	b.place(key, status, "", true)
}

// place puts key on the board at status under parent ("" for none), labelled for Legion when
// handed. Everything else given to key before (a priority, a rank and a sequence, its links, its
// primary document) stays with it; the caller moves the sequence with the event that moves the
// issue (sequence).
func (b *liveDispatch) place(key, status, parent string, handed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[key]
	held.status, held.parent, held.handed = status, parent, handed
	b.issues[key] = held
}

// sequence gives key, which the board holds, the board rank and a board sequence, which its reads
// take into the issue's one sequence (lastSeq) from then on: the newest of it and every other.
func (b *liveDispatch) sequence(key, rank string, seq int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("sequence %s, an issue the Dispatch stand-in does not hold", key)
	}
	issue.rank, issue.seq = rank, seq
	b.issues[key] = issue
}

// block gives key, which the board holds, the blocked_by links its reads answer from then on.
func (b *liveDispatch) block(key string, blockedBy []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("block %s, an issue the Dispatch stand-in does not hold", key)
	}
	issue.blockedBy = slices.Clone(blockedBy)
	b.issues[key] = issue
}

// prioritize gives key, which the board holds, the priorities its reads answer from then on. An
// issue no test prioritizes is answered with none of the three keys, as a Dispatch before
// INFRA-5793 answers it, so every proof that gives none reads each of them as missing, never as a
// known none.
func (b *liveDispatch) prioritize(key string, priority liveDispatchPriority) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("prioritize %s, an issue the Dispatch stand-in does not hold", key)
	}
	issue.priority = &priority
	b.issues[key] = issue
}

// listing makes GET /api/v1/issues answer every issue the board holds from now on (lists).
func (b *liveDispatch) listing() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lists = true
}

// retainStatusChange keeps in key's event log on the board Dispatch's issue.updated event at seq of
// a move of key to status under parent, and moves the board's key with it as place does: written by
// the daemon's own session where daemon is set and by a person otherwise, its payload naming status
// as the field the move changed. Dispatch keeps every event of an issue in that log whether or not
// its stream still carries the event, so a test that publishes no envelope of a move shows the
// daemon that move in the log alone (serveEvents). Each event of key's log comes after the one
// before it. Every read then reports key's log run to seq, as Dispatch reports an issue at its
// newest event, whether or not the stream still carries that event.
func (b *liveDispatch) retainStatusChange(key string, seq int64, status, parent string, daemon bool) liveDispatchEvent {
	return b.retainIssueUpdate(key, seq, status, parent, daemon, "status")
}

// retainIssueUpdate retains an issue.updated as retainStatusChange does, with the fields changed
// by the update in its payload. No fields means a same-status write; "title" is an ordinary edit.
// Neither grants the status-change authority a real move's "status" proves.
func (b *liveDispatch) retainIssueUpdate(key string, seq int64, status, parent string, daemon bool, changed ...string) liveDispatchEvent {
	return b.retainIssueEvent(key, "issue.updated", seq, status, parent, daemon, changed...)
}

// retainIssueCreated retains key's issue.created, sequence 1 of its log, at status, as a person makes it.
func (b *liveDispatch) retainIssueCreated(key, status string) liveDispatchEvent {
	return b.retainIssueEvent(key, "issue.created", 1, status, "", false)
}

func (b *liveDispatch) retainIssueEvent(key, kind string, seq int64, status, parent string, daemon bool, changed ...string) liveDispatchEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("retain an event of %s, an issue the Dispatch stand-in does not hold", key)
	}
	issue.status, issue.parent, issue.listedSeq = status, parent, seq
	b.issues[key] = issue
	actor := map[string]string{"kind": "user", "id": "operator"}
	if daemon {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)}
	}
	payload := b.issueFields(key)
	payload["last_seq"], payload["external_links"] = seq, []any{}
	if len(changed) > 0 {
		payload["changed"] = changed
	}
	return b.keepEvent(key, seq, kind, actor, payload)
}

// handoff seeds version 1 of key's handoff record of phase word, written by session, as a worker's
// `dispatch handoff-write` leaves it, and answers its id for the completion to name.
func (b *liveDispatch) handoff(key, word, session string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(b.handoffs)+1)
	b.handoffs[id] = map[string]any{
		"id": id, "issue_key": key, "phase": word, "version": 1, "created_at": "2026-10-27T00:00:00Z",
		"author": map[string]any{"kind": "session", "id": session}, "body": "{}",
	}
	return id
}

// logEvents appends events to key's event log, each in the shape Dispatch's events route serves
// it, its seq above the seq of the event before it.
func (b *liveDispatch) logEvents(key string, events ...json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs[key] = append(b.logs[key], events...)
}

// serveLog answers GET /api/v1/issues/{key}/events?after=…&limit=…, the read of key's event log
// after a cursor, as Dispatch's events route does: the events of the log the test seeded whose seq
// is above after, oldest first, at most limit of them, and an empty page for an issue it seeded no
// log of. It records the read as key>after.
func (b *liveDispatch) serveLog(key string, req *http.Request, w http.ResponseWriter) {
	query := req.URL.Query()
	after, err := strconv.ParseInt(query.Get("after"), 10, 64)
	if err != nil {
		b.t.Errorf("Dispatch request = %s %s with after %q, not a sequence", req.Method, req.URL, query.Get("after"))
		http.Error(w, "after is no sequence", http.StatusBadRequest)
		return
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit <= 0 {
		limit = math.MaxInt
	}
	b.mu.Lock()
	b.reads = append(b.reads, fmt.Sprintf("%s>%d", key, after))
	page := []json.RawMessage{}
	for _, raw := range b.logs[key] {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			b.mu.Unlock()
			b.t.Errorf("the event log of %s holds an event that names no seq: %v", key, err)
			http.Error(w, "unreadable event", http.StatusInternalServerError)
			return
		}
		if event.Seq > after && len(page) < limit {
			page = append(page, raw)
		}
	}
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(page); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch event log of %s: %v", key, err)
	}
}

// issueLogReads is every read the daemon made of key's event log after a cursor, as key>after, in
// order.
func (b *liveDispatch) issueLogReads(key string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var reads []string
	for _, read := range b.reads {
		if strings.HasPrefix(read, key+">") {
			reads = append(reads, read)
		}
	}
	return reads
}

// allLogReads is every read the daemon made of any issue's event log after a cursor, in order.
func (b *liveDispatch) allLogReads() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.reads...)
}

func (b *liveDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	// A document read or a status write the test holds (holdDocument, holdWrites) waits here
	// until the test releases it, and then is answered as any other.
	if !b.waitHeld(w, req) {
		return
	}
	// The read of an issue's event log after a cursor, which every boot makes (servedBootCall), is
	// answered from the log the test fed (feed, logAfter), retained (retainIssueUpdate,
	// serveEvents) or seeded (logEvents, serveLog), before servedBootCall answers it as an empty log.
	if key := issueOfDispatchPath(req.URL.Path); req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v1/issues/"+key+"/events" &&
		req.URL.Query().Has("after") {
		if b.feeds(key) {
			w.Header().Set("Content-Type", "application/json")
			b.logAfter(key, req, w)
			return
		}
		b.mu.Lock()
		retained := len(b.retained[key]) > 0
		b.mu.Unlock()
		if retained {
			w.Header().Set("Content-Type", "application/json")
			b.serveEvents(key, req, w)
			return
		}
		b.serveLog(key, req, w)
		return
	}
	// A document's approval the test showed (approve), as Dispatch answers it with no hash-gate
	// field: the read before each start the design gate holds (the outbox's
	// designGateStandsInDispatch), the boot's gate seed and the catch-up read it.
	if b.approvals.serve(w, req) {
		return
	}
	if b.serveVerification(w, req) {
		return
	}
	if b.serveRank(w, req) {
		return
	}
	if servedBootCall(b.t, w, req, b.project) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	path := req.URL.Path
	key := issueOfDispatchPath(path)
	switch {
	case req.Method == http.MethodGet && path == "/api/v1/issues":
		b.listIssues(req, w)
	case req.Method == http.MethodGet && path == "/healthz":
		_, _ = io.WriteString(w, `{"status":"ok","commit":null}`)
	case req.Method == http.MethodGet && path == "/api/v1/events/log":
		b.readLog(req, w)
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/events") && req.URL.Query().Has("ids"):
		b.readEvent(key, req, w)
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/events") && b.feeds(key):
		b.logAfter(key, req, w)
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/events"):
		b.serveEvents(key, req, w)
	// The issue's own path, exactly: a path under an issue that this board does not model — a
	// message read, say — falls through to the default arm and is reported, rather than being
	// answered with an issue body the caller would read as an empty field and carry on with. A
	// broad arm answering a narrow route is worse than no arm at all, which at least fails here.
	case req.Method == http.MethodGet && key != "" && path == "/api/v1/issues/"+key:
		b.showIssue(key, "NOT_FOUND", req, w)
	// The read of the issue's row alone, its path and its query exactly, for the reason above: any
	// other read of /api/v2/issues/{key}, the issue's detail among them, is reported.
	case req.Method == http.MethodGet && key != "" && path == "/api/v2/issues/"+key && req.URL.RawQuery == "exclude=artifacts":
		b.showIssue(key, dispatch.IssueNotFound, req, w)
	// The read of the issue's row with its children (dispatch.Client's IssueChildren), its path and
	// its query exactly, for the same reason.
	case req.Method == http.MethodGet && key != "" && path == "/api/v2/issues/"+key && req.URL.RawQuery == "exclude=artifacts&include=children":
		b.showIssue(key, dispatch.IssueNotFound, req, w)
	// The read of the token of an issue's close-wait.md before the close_wait_publish row writes it
	// (dispatch.Client's ArtifactToken). This board keeps the content of each upload and no token of
	// it, so it answers as Dispatch answers for a document never written, and each write of the row
	// names no token.
	case req.Method == http.MethodGet && key != "" && path == "/api/v1/issues/"+key+"/artifacts/"+record.CloseWaitDocumentSlug+"/text":
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"`+dispatch.ArtifactNotFound+`","error":"document \"`+record.CloseWaitDocumentSlug+`\" not found by slug"}`)
	// The read of an issue's checks for its close (dispatch.Client's IssueResults and
	// IssueResultsAt), with or without ?at=; an issue with none shown has no Verification document.
	case req.Method == http.MethodGet && key != "" && path == "/api/v1/issues/"+key+"/results":
		b.serveResults(key, req, w)
	case req.Method == http.MethodPost && key != "" && path == "/api/v1/issues/"+key+"/artifacts":
		b.takeCloseWait(key, req, w)
	case req.Method == http.MethodPost && strings.HasSuffix(path, "/messages"):
		if idempotencyKey := req.Header.Get(dispatch.IdempotencyKeyHeader); idempotencyKey != "" {
			w.Header().Set(dispatch.IdempotencyKeyHeader, idempotencyKey)
		}
		b.record(liveDispatchWrite{Issue: key, Body: b.decode(req, w)}, w)
	case req.Method == http.MethodPost && key != "" && path == "/api/v2/issues/"+key+"/status-writes":
		b.takeStatusWrite(key, true, req, w)
	case req.Method == http.MethodPatch && key != "" && path == "/api/v1/issues/"+key:
		b.mu.Lock()
		// Make an armed refusal before takeStatusWrite moves the board or retains an event.
		refusing := b.refusing[key]
		if refusing {
			delete(b.refusing, key)
			b.refused[key] = true
		}
		b.mu.Unlock()
		if refusing {
			answerRefusal(w, http.StatusConflict, "ISSUE_CHANGED", "issue "+key+" changed since the sequence the write names")
			return
		}
		b.takeStatusWrite(key, false, req, w)
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/handoffs/"):
		b.showHandoff(strings.TrimPrefix(path, "/api/v1/handoffs/"), req, w)
	// The read of a version of the Verification document a test gave an issue, with its blocks
	// (verify, showVerificationVersion), which the close's read of that document's approval makes
	// (dispatch.Client's PlanDocument). It stands before the arm of a test's markdown, which
	// answers no blocks.
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/artifacts/") && strings.Contains(path, "/versions/") &&
		b.verifies(documentOfArtifactPath(path)):
		number, _ := strconv.Atoi(path[strings.LastIndex(path, "/")+1:])
		b.showVerificationVersion(documentOfArtifactPath(path), number, req, w)
	// The reconcile of a tree's news of its approved design reads what changed between two
	// approved versions of a gated document (dispatch.Client's ArtifactChanges). This board keeps
	// no gated document, so it answers as Dispatch answers for a document it does not hold, which the
	// reconcile records unreadable at once (dispatch.ErrDocumentNotFound): the news then names the
	// two versions and says why it lists no change. The same reconcile reads a document's reviews
	// to find the version a holder worked from (dispatch.Client's ApprovedVersionBefore), which a
	// whole-daemon proof reaches once its design_changes rows run, and is answered the same way.
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/artifacts/") && strings.Contains(path, "/versions/") && b.markdown != "":
		number, _ := strconv.Atoi(path[strings.LastIndex(path, "/")+1:])
		document, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/v1/artifacts/"), "/")
		text := cmp.Or(b.texts[document], b.markdown)
		if err := json.NewEncoder(w).Encode(map[string]any{"markdown": text, "number": number}); err != nil && !clientGone(req, err) {
			b.t.Errorf("write the version %s: %v", path, err)
		}
	case req.Method == http.MethodGet && key != "" && path == "/api/v1/issues/"+key+"/artifacts" && b.documents != "":
		_, _ = io.WriteString(w, b.documents)
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/artifacts/") && strings.HasSuffix(path, "/reviews") &&
		b.reviewsOf(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/artifacts/"), "/reviews")) != "":
		// A review list a test shows (showReviews).
		_, _ = io.WriteString(w, b.reviewsOf(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/artifacts/"), "/reviews")))
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/artifacts/") &&
		(strings.HasSuffix(path, "/changes") || strings.HasSuffix(path, "/reviews")):
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"`+dispatch.ArtifactNotFound+`","error":"artifact not found"}`)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/steps/") && strings.HasSuffix(path, "/rating"):
		b.putRating(key, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/issues/"+key+"/steps/"), "/rating"), req, w)
	// Before the step route's arm, which takes every other PUT under /steps/ and would make a
	// record whose id is <id>/experiment.
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/steps/") && strings.HasSuffix(path, "/experiment"):
		b.putExperiment(key, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/issues/"+key+"/steps/"), "/experiment"), req, w)
	// Before the step route's arm too: that arm would make a record whose id is <id>/commit-set,
	// which counts as one more run of its step, so every later attempt of that step would read one
	// too high.
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/steps/") && strings.HasSuffix(path, "/commit-set"):
		b.putCommits(key, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/issues/"+key+"/steps/"), "/commit-set"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/steps/"):
		b.putStep(key, strings.TrimPrefix(path, "/api/v1/issues/"+key+"/steps/"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/plans/"):
		b.putPlan(key, strings.TrimPrefix(path, "/api/v1/issues/"+key+"/plans/"), req, w)
	// Dispatch's read of whether every commit a head adds over the approved one merges the base
	// forward (dispatch.Client's ForwardMerges), for a pair a test shows in the repository read
	// (answerForwardMerge, answerForwardMergeOn).
	case req.Method == http.MethodGet && b.showsForwardMerge(req):
		b.serveForwardMerge(req, w)
	default:
		b.t.Errorf("Dispatch request = %s %s", req.Method, path)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}
}

// listIssues answers Dispatch's project listing: every issue the board holds when it lists, each
// as its reads answer it (issueBody), at the sequence of its newest event (lastSeq), and an empty
// list otherwise; and, where the board serves its parked listing (parkedListing), a listing filtered by
// status answers every root handed to Legion at one of those statuses, as Dispatch's filter by
// project, label and status does.
func (b *liveDispatch) listIssues(req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	listed := make([]map[string]any, 0, len(b.issues))
	statuses := req.URL.Query()["status"]
	for key, issue := range b.issues {
		switch {
		case b.parkedListing && len(statuses) > 0:
			if issue.handed && issue.parent == "" && slices.Contains(statuses, issue.status) {
				listed = append(listed, b.issueBody(key))
			}
		case b.lists:
			listed = append(listed, b.issueBody(key))
		}
	}
	if err := json.NewEncoder(w).Encode(listed); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch issue list: %v", err)
	}
}

// liveEventPage is the most events one page of an issue's event log holds, and the page's size
// when the read names none, as Dispatch pages it (maxEventPage in
// packages/envoy/internal/dispatch/api/events.go).
const liveEventPage = 200

// serveEvents answers GET /api/v1/issues/{key}/events. An issue whose event log a test retained
// (retainIssueUpdate) is served that log as Dispatch's route pages it (parseEventListOptions and
// readEvents in packages/envoy/internal/dispatch/api/events.go): with after, the events above that
// sequence, oldest first; with order=desc or before, the events below before, or all of them where
// before is not given, newest first; at most limit of them, liveEventPage where limit is not given.
// A sequence or a limit it cannot read, and after with before or order=desc, are refused 400
// INVALID_QUERY. A read with types left out is a call this fixture does not model.
// ServeHTTP sends event-id lookups to readEvent before selecting this retained-log handler.
// Every other issue, and every key a path names no issue by, is served the empty log whatever the
// query: the outbox's read of whether its message is already posted finds none, so every message
// the daemon decides to post is posted.
func (b *liveDispatch) serveEvents(key string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	log := slices.Clone(b.retained[key])
	b.mu.Unlock()
	page := []json.RawMessage{}
	if len(log) > 0 {
		query := req.URL.Query()
		if query.Has("ids") || query.Has("exclude_types") {
			b.t.Errorf("Dispatch request = %s %s, a read of a retained event log this board does not model", req.Method, req.URL)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		// position reads after or before as Dispatch does: absent or blank is 0, but a before
		// given blank, and anything but a whole number from 0 up, is no position.
		position := func(field string) (int64, bool) {
			raw := query.Get(field)
			if strings.TrimSpace(raw) == "" {
				return 0, field != "before" || !query.Has(field)
			}
			value, err := strconv.ParseInt(raw, 10, 64)
			return value, err == nil && value >= 0
		}
		after, afterRead := position("after")
		before, beforeRead := position("before")
		limit, limitRead := liveEventPage, true
		if raw := query.Get("limit"); strings.TrimSpace(raw) != "" {
			parsed, err := strconv.Atoi(raw)
			limit, limitRead = parsed, err == nil && parsed >= 1 && parsed <= liveEventPage
		}
		order := strings.TrimSpace(query.Get("order"))
		descending := order == "desc" || query.Has("before")
		switch {
		case !afterRead || !beforeRead || !limitRead || order != "" && order != "asc" && order != "desc":
			answerRefusal(w, http.StatusBadRequest, "INVALID_QUERY", "after and before must be integers from 0, limit from 1 to 200, and order asc or desc")
			return
		case query.Has("after") && descending:
			answerRefusal(w, http.StatusBadRequest, "INVALID_QUERY", "after cannot be combined with before or order=desc")
			return
		}
		if descending {
			slices.Reverse(log)
		}
		for _, event := range log {
			if len(page) == limit {
				break
			}
			if descending && query.Has("before") && event.seq >= before || !descending && event.seq <= after {
				continue
			}
			page = append(page, event.raw)
		}
	}
	if err := json.NewEncoder(w).Encode(page); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch event log of %s: %v", key, err)
	}
}

// showIssue answers Dispatch's issue read of key from the board, and 404 with the code notFound,
// the code the read's route answers with, for an issue it does not hold. The read carries the pull
// requests Dispatch attributes to the issue (attributePullRequest), [] for an issue a test
// attributed none to, as Dispatch's row read carries them and a listing does not.
func (b *liveDispatch) showIssue(key, notFound string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.issues[key]; !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"`+notFound+`","error":"no such issue"}`)
		return
	}
	body := b.issueBody(key)
	body["pull_requests"] = append([]map[string]any{}, b.pullRequests[key]...)
	// The issue's detail lists the issue's direct children, as its read of the children does
	// (include=children), which a listing does not carry. This board places no child under an
	// issue for the close's read.
	body["children"] = []any{}
	if err := json.NewEncoder(w).Encode(body); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch issue %s: %v", key, err)
	}
}

// attributePullRequest has the board name repo's pull request number, in state, among the pull
// requests Dispatch attributes to key, after those attributed before it, which its row reads then
// carry (dispatch.Issue.PullRequests). It is what the turn's read of a blocker's track takes the
// pull requests Dispatch attributes to the issue from (readTrack).
func (b *liveDispatch) attributePullRequest(key, repo string, number int, state string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pullRequests == nil {
		b.pullRequests = map[string][]map[string]any{}
	}
	b.pullRequests[key] = append(b.pullRequests[key], map[string]any{"repo": repo, "number": number, "state": state,
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)})
}

// takeCloseWait answers the upload of key's close-wait.md (dispatch.Client's
// UploadArtifactOver) as Dispatch answers a document upload: 201 with the artifact, its slug and
// the version the upload made. The board keeps the content of each upload, by key, oldest first
// (closeWaitsOf), and an upload of any other document fails the test, as a call a live proof does
// not expect.
func (b *liveDispatch) takeCloseWait(key string, req *http.Request, w http.ResponseWriter) {
	var upload struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(req.Body).Decode(&upload); err != nil || upload.Name != record.CloseWaitDocumentName {
		b.t.Errorf("Dispatch upload of %s = %q (%v), want %s", key, upload.Name, err, record.CloseWaitDocumentName)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	b.mu.Lock()
	if b.closeWaits == nil {
		b.closeWaits = map[string][]string{}
	}
	b.closeWaits[key] = append(b.closeWaits[key], upload.Content)
	version := len(b.closeWaits[key])
	b.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"artifact": map[string]any{"slug": record.CloseWaitDocumentSlug, "name": record.CloseWaitDocumentName, "kind": "doc", "issue_key": key},
		"version":  map[string]any{"number": version},
	}); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch upload of %s: %v", key, err)
	}
}

// closeWaitsOf is the content of each close-wait.md the daemon uploaded on key, oldest first.
func (b *liveDispatch) closeWaitsOf(key string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.closeWaits[key])
}

// verify gives key the Verification document document, at version 1, holding checks. The results
// read of key answers checks under document (serveResults), the read of a version of document
// answers each check as a block of its text (showVerificationVersion), and its review list answers
// none (showReviews), so the close's read of the document's approval (the outbox's
// readCheckApproval) finds no version a person approved. The read of the document itself is
// servedBootCall's, a document nobody has asked to approve, at version 1.
func (b *liveDispatch) verify(key, document string, checks ...dispatch.CheckBlock) {
	b.showReviews(document, "[]")
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.verifications == nil {
		b.verifications = map[string]liveVerification{}
	}
	b.verifications[key] = liveVerification{document: document, checks: append([]dispatch.CheckBlock{}, checks...)}
}

// serveResults answers the read of key's checks for its close (dispatch.Client's IssueResults and
// IssueResultsAt), with or without ?at=: the checks and Verification document a test gave key
// (verify or showResults), and for every other issue no check, as Dispatch answers for an issue
// with no Verification document. An issue a test marks unread (unreadChecks) answers 503, as a
// Verification read that is unavailable.
func (b *liveDispatch) serveResults(key string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	unread := b.unreadChecks[key]
	answer, shown := b.results[key]
	if verification, verified := b.verifications[key]; verified {
		answer = dispatch.IssueResults{Issue: key, VerificationArtifactID: verification.document, Checks: verification.checks}
	} else if !shown {
		answer = dispatch.IssueResults{Issue: key, Checks: []dispatch.CheckBlock{}}
	}
	b.mu.Unlock()
	if unread {
		http.Error(w, "the Verification read is unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch results of %s: %v", key, err)
	}
}

// verifies says whether document is the Verification document a test gave an issue (verify).
func (b *liveDispatch) verifies(document string) bool {
	_, verified := b.checksOf(document)
	return verified
}

// checksOf is the checks of document and true where document is the Verification document a test
// gave an issue (verify), and false for any other document.
func (b *liveDispatch) checksOf(document string) ([]dispatch.CheckBlock, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, verification := range b.verifications {
		if verification.document == document {
			return verification.checks, true
		}
	}
	return nil, false
}

// documentOfArtifactPath is the document id in /api/v1/artifacts/<id>[/...].
func documentOfArtifactPath(path string) string {
	document, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/v1/artifacts/"), "/")
	return document
}

// showVerificationVersion answers the read of version number of document, the Verification document
// a test gave an issue (verify), with its blocks, as Dispatch answers GET
// /api/v1/artifacts/{id}/versions/{n}?blocks=true (dispatch.Client's PlanDocument): its text is
// one fenced check block of each check, in the order the results read answers them, each block
// spanning its fence lines, its id the check's and its `when` the check's.
func (b *liveDispatch) showVerificationVersion(document string, number int, req *http.Request, w http.ResponseWriter) {
	var markdown strings.Builder
	blocks := []map[string]any{}
	checks, _ := b.checksOf(document)
	for _, check := range checks {
		from := markdown.Len()
		fmt.Fprintf(&markdown, "```check id=%s when=%s\n%s holds.\n```", check.BlockID, check.When, check.BlockID)
		blocks = append(blocks, map[string]any{"id": check.BlockID, "type": "check", "from": from, "to": markdown.Len(),
			"attributes": []map[string]string{{"name": "when", "value": check.When}}})
		markdown.WriteString("\n\n")
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"markdown": markdown.String(), "number": number, "blocks": blocks}); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the version %d of %s: %v", number, document, err)
	}
}

// issueBody is one issue as Dispatch answers it, the listing's row, the row read and the detail
// read alike, with its three priority keys only where the test gave it priorities (prioritize),
// and its primary document where it has one. Its last_seq is its newest event's (lastSeq), as
// Dispatch answers an issue at its newest event.
// Only an issue whose status writes the board retains carries empty external_links.
// The caller holds the lock.
func (b *liveDispatch) issueBody(key string) map[string]any {
	issue := b.issues[key]
	body := b.issueFields(key)
	body["last_seq"] = b.lastSeq(key)
	if b.retainedWrites[key] {
		body["external_links"] = []any{}
	}
	if issue.priority != nil {
		maps.Copy(body, issue.priority.fields())
	}
	if issue.blockedBy != nil {
		body["blocked_by"] = slices.Clone(issue.blockedBy)
	}
	if issue.primary != "" {
		body["primary_artifact_id"] = issue.primary
	}
	return body
}

// lastSeq is the sequence of key's newest event, the one fact of it every reader of the board
// answers: an issue's reads (issueBody), the listing (listIssues) and the delivery rank's read set
// (rankIssue). It is the newest of its board sequence, its listed sequence and its fed sequence.
// The caller holds the lock.
func (b *liveDispatch) lastSeq(key string) int64 {
	issue := b.issues[key]
	_, seq := issue.boardRank()
	seq = max(seq, issue.listedSeq)
	if fed, ok := b.fed[key]; ok {
		seq = max(seq, fed)
	}
	return seq
}

// appendEvent is Dispatch's append of one event of kind by actor to key, which the board holds: a
// status write it takes or a message posted on it. The issue moves to the sequence after its newest
// (lastSeq), which every reader answers from then on, and each event log the board serves of key
// keeps the event there, its payload built after the move: the retained log (serveEvents), where
// the board retains key's history or its status writes, and the fed log (logAfter), where it feeds
// key's. A log reader, such as the settling of the daemon's own writes (intake.SettleOwnWrites),
// then finds the event at the sequence the issue's read answers. An issue whose log the board
// serves neither way keeps no event of it: a log a test seeded (logEvents, serveLog) stays as
// seeded, and every other answers the empty log, so its row may run past its log. It answers the
// event the retained log kept, the zero event where it keeps none. The caller holds the lock.
func (b *liveDispatch) appendEvent(key, kind string, actor any, payload func() map[string]any) liveDispatchEvent {
	issue := b.issues[key]
	issue.listedSeq = b.lastSeq(key) + 1
	b.issues[key] = issue
	retained := len(b.retained[key]) > 0 || b.retainedWrites[key]
	_, fed := b.fed[key]
	if !retained && !fed {
		return liveDispatchEvent{}
	}
	body := payload()
	var kept liveDispatchEvent
	if retained {
		kept = b.keepEvent(key, issue.listedSeq, kind, actor, body)
	}
	if fed {
		id := b.nextEventIDLocked()
		raw, err := json.Marshal(map[string]any{
			"id": id, "issue_key": key, "project": b.project, "seq": issue.listedSeq, "type": kind,
			"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": body,
		})
		if err != nil {
			b.t.Fatalf("encode the Dispatch event of %s at %d: %v", key, issue.listedSeq, err)
		}
		b.putEvent(key, id, raw)
	}
	return kept
}

// storeAtNext stores an event a test makes of key, which the board feeds (feed), at the issue's next
// sequence, as Dispatch numbers each event of an issue after the one before it, whoever wrote it:
// build makes the event at seq and answers its id and its body, and the issue's fed log runs to
// seq from then on. A test's event numbered by hand could take the sequence a daemon write already
// appended (appendEvent), and the log would then hold two events at one sequence. It answers seq.
func (b *liveDispatch) storeAtNext(key string, build func(seq int64) (int64, json.RawMessage)) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, fed := b.fed[key]; !fed {
		b.t.Fatalf("store the next event of %s, whose log the board does not feed", key)
	}
	seq := b.lastSeq(key) + 1
	id, raw := build(seq)
	b.putEvent(key, id, raw)
	b.fed[key] = seq
	return seq
}

// issueFields is what a read of key and an event of it both carry of the issue; the caller holds the lock.
func (b *liveDispatch) issueFields(key string) map[string]any {
	issue := b.issues[key]
	var parent any
	if issue.parent != "" {
		parent = issue.parent
	}
	rank, _ := issue.boardRank()
	return map[string]any{
		"key": key, "project": b.project, "title": key, "status": issue.status, "parent": parent, "rank": rank,
		"labels": liveDispatchLabels(issue.handed), "resolved_repo": liveRepo,
	}
}

// boardRank is the issue's board rank and sequence as the board answers them: U at sequence 1
// for an issue no test sequenced.
func (i liveDispatchIssue) boardRank() (string, int64) {
	if i.seq == 0 {
		return "U", 1
	}
	return i.rank, i.seq
}

// showHandoff answers the handoff record read a completion makes: the seeded record, or Dispatch's
// 404 HANDOFF_NOT_FOUND.
func (b *liveDispatch) showHandoff(id string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	handoff, ok := b.handoffs[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"HANDOFF_NOT_FOUND","error":"handoff `+id+` not found"}`)
		return
	}
	if err := json.NewEncoder(w).Encode(handoff); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch handoff %s: %v", id, err)
	}
}

// putStep takes one write of the step record id of key, as Dispatch's PUT
// /api/v1/issues/{key}/steps/{id} does for a credential that proves no session: only the session
// legion-daemon:<project> writes one (403 STEP_WRITER for any other writer), each field is written
// once and kept, a field a write leaves out keeps what an earlier write gave it, and the answer is
// 200 with the record as it stands after the write and its attempt: the place of the record among
// the issue's records of the same task, kind and step, in the order of their first write. An id
// whose record is another issue's is refused 409 STEP_OTHER_ISSUE (writeStep). The daemon sends a
// rating to the rating route alone and a variant to the experiment route alone
// (dispatch.HTTPClient.PutStepRating and PutStepExperiment), so no write here carries either.
func (b *liveDispatch) putStep(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a step record", req, w)
	if !ok {
		return
	}
	b.writeStep(key, id, write, false, req, w)
}

// putRating takes the rating a retro gave the plan onto the step record id of key, as Dispatch's
// PUT /api/v1/issues/{key}/steps/{id}/rating does: the step write's body and writer, which makes
// the record where the retro's start and end have not landed, on a record of key's (409
// STEP_OTHER_ISSUE otherwise) of kind retro alone (400 STEP_INPUT for any other kind), each field
// written once. It does not refuse a rating or its reason for their values, as Dispatch does (a
// whole number from 1 to 5, with a reason neither blank after trimming nor longer than 2,000 code
// points): the daemon refuses such a rating at the completion that ends the retro
// (PLAN_RATING_INPUT, api's planRatingOf), and a rating without its reason where its row is
// queued (record's NewOutboxRow), before anything reaches Dispatch, so no write of the daemon's
// carries one, and a second copy of Dispatch's rule here would hold nothing the daemon can send.
func (b *liveDispatch) putRating(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a step record", req, w)
	if !ok {
		return
	}
	b.writeStep(key, id, write, true, req, w)
}

// putExperiment takes the experiment and the variant of key's issue onto the step record id of
// key, as Dispatch's PUT /api/v1/issues/{key}/steps/{id}/experiment does: the step write's body and
// writer, which makes the record where the run's start and end have not landed, on a record of
// key's (409 STEP_OTHER_ISSUE otherwise), each field written once. It does not refuse a pair for
// its values, as Dispatch does (both required, each a name of the experiment's rule): the daemon
// refuses one without the other where its row is queued (record's NewOutboxRow), and its settings
// refuse a name off the rule at load, so no write of the daemon's carries one.
func (b *liveDispatch) putExperiment(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a step record", req, w)
	if !ok {
		return
	}
	b.writeStep(key, id, write, false, req, w)
}

// putCommits takes the commits of a run onto the step record id of key, as Dispatch's PUT
// /api/v1/issues/{key}/steps/{id}/commit-set does: the step write's body and writer, which makes
// the record where the run's start and end have not landed, on a record of key's (409
// STEP_OTHER_ISSUE otherwise), each field written once. It does not refuse a commit for its form,
// as Dispatch does (40 lowercase hexadecimal digits): the daemon names only the heads it records.
func (b *liveDispatch) putCommits(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a step record", req, w)
	if !ok {
		return
	}
	b.writeStep(key, id, write, false, req, w)
}

// daemonWrite decodes a write to a record of key and answers its fields without the actor. It
// takes the write only from the session legion-daemon:<project>, as Dispatch does for a credential
// that proves no session, and refuses any other writer 403 STEP_WRITER, naming what.
func (b *liveDispatch) daemonWrite(key, what string, req *http.Request, w http.ResponseWriter) (map[string]any, bool) {
	var write map[string]any
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		b.t.Errorf("decode the write to %s: %v", req.URL.Path, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return nil, false
	}
	project, _, _ := strings.Cut(key, "-")
	actor, _ := write["actor"].(map[string]any)
	if actor["kind"] != "session" || actor["id"] != dispatch.DaemonSession(key) {
		answerRefusal(w, http.StatusForbidden, steprecord.CodeWriter, fmt.Sprintf("only the session legion-daemon:%s writes %s of %s", project, what, key))
		return nil, false
	}
	delete(write, "actor")
	return write, true
}

// answerRefusal answers status with the body of Dispatch's refusals, its code and its message, as
// Dispatch's routes answer one.
func answerRefusal(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
}

// clientGone says whether err, the failed write of the board's answer to req, failed because the
// daemon hung up: req's context is done, or the connection broke (EPIPE) or was reset
// (ECONNRESET) under the write. The daemon cancels the reads it has in flight when it stops — a
// controller tick's listing of the project's issues, say, which a board that lists answers with
// every issue it holds — so a client gone that way is no defect of the daemon's or the board's,
// and the failed write is no test error. Any other failure to write an answer still is.
func clientGone(req *http.Request, err error) bool {
	return req.Context().Err() != nil || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

// writeStep writes the fields of write onto the step record id of key, each field once, and
// answers the record with its attempt (putStep). rates is the rating route (putRating), which
// takes a record of kind retro alone, judged by the kind the record holds where it holds one. An
// id whose record is another issue's is refused 409 STEP_OTHER_ISSUE before that kind is read, as
// Dispatch's store refuses it (workflowstore's putNode), and nothing of the write is kept.
func (b *liveDispatch) writeStep(key, id string, write map[string]any, rates bool, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	stored, refused := nodeOf(b.steps, "step", steprecord.CodeOtherIssue, key, id, w)
	if refused {
		return
	}
	if rates {
		kind := write["kind"]
		if stored["kind"] != nil {
			kind = stored["kind"]
		}
		if kind != "retro" {
			answerRefusal(w, http.StatusBadRequest, steprecord.CodeInput, fmt.Sprintf("a rating belongs to a retro's record; this record is of kind %v", kind))
			return
		}
	}
	if stored == nil {
		b.stepOrder = append(b.stepOrder, id)
	}
	stored = setOnce(b.steps, key, id, write)
	answer := map[string]any{}
	for field, value := range stored {
		answer[field] = value
	}
	attempt := 0
	for _, other := range b.stepOrder {
		record := b.steps[other]
		if record["task"] == stored["task"] && record["kind"] == stored["kind"] && record["step"] == stored["step"] {
			attempt++
		}
		if other == id {
			break
		}
	}
	answer["attempt"] = attempt
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the step record %s: %v", id, err)
	}
}

// nodeOf is the node id of nodes as Dispatch's store finds it before a write under key
// (workflowstore's putNode): nil where none is made yet, and refused where the id is a node of
// another issue, which is answered 409 under code, the refusal of the kind of node what names
// (steprecord.CodeOtherIssue for a step, steprecord.CodePlanOtherIssue for a plan), and keeps
// nothing of the write. The caller holds b.mu.
func nodeOf(nodes map[string]map[string]any, what, code, key, id string, w http.ResponseWriter) (stored map[string]any, refused bool) {
	stored = nodes[id]
	if stored != nil && stored["issue"] != key {
		answerRefusal(w, http.StatusConflict, code, fmt.Sprintf("%s %s is part of %v, and this write names %s", what, id, stored["issue"], key))
		return nil, true
	}
	return stored, false
}

// setOnce writes write onto the node id of key in nodes as Dispatch's store does: it makes the node
// where nodes holds none, and sets each field the node does not hold yet, leaving every field it
// holds. It answers the node. The caller holds b.mu.
func setOnce(nodes map[string]map[string]any, key, id string, write map[string]any) map[string]any {
	stored := nodes[id]
	if stored == nil {
		stored = map[string]any{"id": id, "issue": key}
		nodes[id] = stored
	}
	for field, value := range write {
		if _, written := stored[field]; !written {
			stored[field] = value
		}
	}
	return stored
}

// putPlan takes the plan id of key, as Dispatch's PUT /api/v1/issues/{key}/plans/{id} does for a
// credential that proves no session: only the session legion-daemon:<project> writes one (403
// STEP_WRITER for any other writer), a plan names at least one task, each with at least one step
// (400 PLAN_INPUT otherwise, before the node of its id is found, as the store checks a write's
// fields first), an id whose plan is another issue's is refused 409 PLAN_OTHER_ISSUE and nothing
// of the write is kept, and the answer is 200 with the plan as it stands after the write. It keeps
// the first value written to each field (setOnce), where Dispatch replaces the plan on a write
// whose version is above the one it holds (dispatch.HTTPClient.PutPlan). It does not refuse a plan
// for its generation, its source or its document, as Dispatch does: dispatch.PlanWrite names the
// generation and the source on every write, the default plan names no document (workflow's
// defaultPlan), and no test sends the board a plan Dispatch refuses for those values, so a second
// copy of Dispatch's rules here would refuse nothing that reaches it.
func (b *liveDispatch) putPlan(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a plan", req, w)
	if !ok {
		return
	}
	tasks, _ := write["tasks"].([]any)
	if len(tasks) == 0 {
		answerRefusal(w, http.StatusBadRequest, steprecord.CodePlanInput, "a plan has at least one task")
		return
	}
	for _, task := range tasks {
		named, _ := task.(map[string]any)
		if steps, _ := named["steps"].([]any); len(steps) == 0 {
			answerRefusal(w, http.StatusBadRequest, steprecord.CodePlanInput, "a task has at least one step")
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, refused := nodeOf(b.plans, "plan", steprecord.CodePlanOtherIssue, key, id, w); refused {
		return
	}
	stored := setOnce(b.plans, key, id, write)
	if err := json.NewEncoder(w).Encode(stored); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the plan %s: %v", id, err)
	}
}

// decode is the body of the message the daemon posted.
func (b *liveDispatch) decode(req *http.Request, w http.ResponseWriter) string {
	var write struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		b.t.Errorf("decode the Dispatch write to %s: %v", req.URL.Path, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return ""
	}
	return write.Body
}

// record takes a message the daemon posted on write.Issue: the board keeps it among the daemon's
// writes (writes) and, where it holds the issue, moves the issue past the message's event, as
// Dispatch appends a message.created at the issue's next sequence (appendEvent). The fence the
// daemon posts on a status write that has not settled (intake.FenceOwnWrite) clears that write's
// reading only so.
func (b *liveDispatch) record(write liveDispatchWrite, w http.ResponseWriter) {
	b.mu.Lock()
	b.posted = append(b.posted, write)
	if _, held := b.issues[write.Issue]; held {
		id := fmt.Sprintf("message-%s-%d", write.Issue, len(b.posted))
		b.appendEvent(write.Issue, "message.created", map[string]string{"kind": "session", "id": dispatch.DaemonSession(write.Issue)},
			func() map[string]any { return map[string]any{"id": id, "body": write.Body} })
	}
	b.mu.Unlock()
	_, _ = io.WriteString(w, `{}`)
}

// writes is every status the daemon has set and every message it has posted, oldest first.
func (b *liveDispatch) writes() []liveDispatchWrite {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]liveDispatchWrite(nil), b.posted...)
}

// wrote says whether the daemon set issue to status.
func (b *liveDispatch) wrote(issue, status string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, write := range b.posted {
		if write.Issue == issue && write.Status == status {
			return true
		}
	}
	return false
}

// statusWritesOf is each status the daemon set on key that the board took, oldest first: a write
// the board refused (refuseNextStatusWrite) is none of them.
func (b *liveDispatch) statusWritesOf(key string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var written []string
	for _, write := range b.posted {
		if write.Issue == key && write.Status != "" {
			written = append(written, write.Status)
		}
	}
	return written
}

// statusOf is key's status as the board holds it, with the daemon's writes and a test's moves
// (place) applied, and "" for an issue the board does not hold.
func (b *liveDispatch) statusOf(key string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.issues[key].status
}

// issueOfDispatchPath is the issue key in /api/v1/issues/<key>[/...] or /api/v2/issues/<key>[/...].
func issueOfDispatchPath(path string) string {
	rest, ok := strings.CutPrefix(path, "/api/v1/issues/")
	if !ok {
		rest = strings.TrimPrefix(path, "/api/v2/issues/")
	}
	key, _, _ := strings.Cut(rest, "/")
	return key
}

// placeParked puts key on the board as a parked root handed to Legion, at status, whose primary
// document is primary: a root the daemon need not record, which a person's approval of primary
// hands over. The board answers it in its parked listing (parkedListing). Everything else given to
// key before (a priority, a rank and a sequence, its links) stays with it, as place keeps it.
func (b *liveDispatch) placeParked(key, status, primary string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[key]
	held.status, held.parent, held.handed, held.primary = status, "", true, primary
	b.issues[key] = held
}

// liveDispatchIDRead is one read of the event feed by an event's id: the issue the read was under
// and the id it asked for.
type liveDispatchIDRead struct {
	Issue string
	ID    int64
}

// storeEvent stores event, Dispatch's record of event id of issue key, as Dispatch's feed answers
// it: GET /api/v1/issues/<key>/events?ids=<id> answers it from then on (readEvent).
func (b *liveDispatch) storeEvent(key string, id int64, event json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.putEvent(key, id, event)
}

// putEvent is storeEvent, with b.mu held. On an issue whose log the board feeds (feed), it refuses
// an event at a sequence another stored event of the issue already holds, as Dispatch numbers each
// event of an issue once: a test that numbers its own event by hand where the daemon's write took
// that sequence (appendEvent) fails here, not in a catch-up that refuses the page later.
func (b *liveDispatch) putEvent(key string, id int64, event json.RawMessage) {
	if b.events == nil {
		b.events = map[string]map[int64]json.RawMessage{}
	}
	if b.events[key] == nil {
		b.events[key] = map[int64]json.RawMessage{}
	}
	if _, fed := b.fed[key]; fed {
		seq := liveEventSeq(b.t, key, event)
		for held, stored := range b.events[key] {
			if held != id && liveEventSeq(b.t, key, stored) == seq {
				b.t.Errorf("the fed log of %s would hold events %d and %d at sequence %d: Dispatch numbers each event of an issue once", key, held, id, seq)
			}
		}
	}
	b.events[key][id] = event
}

// liveEventSeq is the sequence a stored event of key carries.
func liveEventSeq(t testing.TB, key string, event json.RawMessage) int64 {
	var header struct {
		Seq int64 `json:"seq"`
	}
	if err := json.Unmarshal(event, &header); err != nil {
		t.Errorf("decode a stored event of %s: %v", key, err)
	}
	return header.Seq
}

// liveEventIDs is the first id storeNext gives an event: above every sequence an issue of a test
// reaches, so no event the board numbers has its issue's sequence for its id.
const liveEventIDs = 1_000_001

// storeNext stores an issue or project event under the next global id, as Dispatch does before
// publishing it. A project event names no issue. It returns the stored event and its envelope id.
func (b *liveDispatch) storeNext(event map[string]any) (stored json.RawMessage, eventID string) {
	b.t.Helper()
	key, _ := event["issue_key"].(string)
	if project, _ := event["project"].(string); key == "" && project == "" {
		b.t.Fatalf("store a Dispatch event that names neither an issue nor a project: %v", event)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	id := b.nextEventIDLocked()
	numbered := maps.Clone(event)
	numbered["id"] = id
	stored, err := json.Marshal(numbered)
	if err != nil {
		b.t.Fatalf("encode the Dispatch event of %s: %v", key, err)
	}
	b.putEvent(key, id, stored)
	return stored, fmt.Sprintf("dispatch-%d", id)
}

// skipEventID leaves the next global id unused, as a rolled-back event insert does.
func (b *liveDispatch) skipEventID() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.nextEventIDLocked()
}

// nextEventIDLocked numbers the next global id, the first from liveEventIDs up past the last
// numbered that no stored event holds, and returns it. The caller holds b.mu.
func (b *liveDispatch) nextEventIDLocked() int64 {
	b.numbered = max(b.numbered+1, liveEventIDs)
	for b.holdsEventID(b.numbered) {
		b.numbered++
	}
	return b.numbered
}

// liveDispatchLogRead records a global-log page, including its horizon and returned ids.
type liveDispatchLogRead struct {
	After, Through int64
	Limit          int
	IDs            []int64
}

// setLogHorizon sets the global log's safe horizon, independently of stored higher ids.
func (b *liveDispatch) setLogHorizon(id int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logHorizon = &id
}

// readLog pages every stored event, whatever owns it, in id order up to the safe horizon
// (packages/envoy/internal/dispatch/api/events.go, listEventLog).
func (b *liveDispatch) readLog(req *http.Request, w http.ResponseWriter) {
	after, err := strconv.ParseInt(cmp.Or(req.URL.Query().Get("after"), "0"), 10, 64)
	limit, limitErr := strconv.Atoi(cmp.Or(req.URL.Query().Get("limit"), "1000"))
	if err != nil || after < 0 || limitErr != nil || limit < 1 || limit > 1000 {
		http.Error(w, "invalid event-log page", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	through := int64(0)
	all := map[int64]json.RawMessage{}
	for _, events := range b.events {
		for id, event := range events {
			through = max(through, id)
			all[id] = event
		}
	}
	if b.logHorizon != nil {
		through = *b.logHorizon
	}
	ids := slices.Sorted(maps.Keys(all))
	page := make([]json.RawMessage, 0)
	read := liveDispatchLogRead{After: after, Through: through, Limit: limit}
	for _, id := range ids {
		if id > after && id <= through {
			page = append(page, all[id])
			read.IDs = append(read.IDs, id)
			if len(page) == limit {
				break
			}
		}
	}
	b.logReads = append(b.logReads, read)
	b.mu.Unlock()
	if err := json.NewEncoder(w).Encode(page); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the global event log: %v", err)
	}
}

// logReadsAfter returns each completed page lookup at after, oldest first.
func (b *liveDispatch) logReadsAfter(after int64) []liveDispatchLogRead {
	b.mu.Lock()
	defer b.mu.Unlock()
	var reads []liveDispatchLogRead
	for _, read := range b.logReads {
		if read.After == after {
			reads = append(reads, read)
		}
	}
	return reads
}

// serveRank answers the real rank reader's request with fixtureRank, plus the test's read set.
func (b *liveDispatch) serveRank(w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodPost || req.URL.Path != b.deliveryRankPath() {
		return false
	}
	var ask struct{ Returned, Starting, Holding, Waiting []string }
	if err := json.NewDecoder(req.Body).Decode(&ask); err != nil {
		b.t.Errorf("read the rank request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	decision := fixtureRank(b.project, ask.Returned, ask.Starting, ask.Holding, ask.Waiting, b.rankIssue)
	b.mu.Lock()
	for key, seq := range b.rankInputs.Issues {
		decision.ReadSet.Issues[key] = seq
	}
	for project, seq := range b.rankInputs.Projects {
		decision.ReadSet.Projects[project] = seq
	}
	b.rankRequests++
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(decision); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the rank decision: %v", err)
	}
	return true
}

// rankReadCount returns how many delivery-rank requests the board has answered.
func (b *liveDispatch) rankReadCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rankRequests
}

// deliveryRankPath is the route of the board's project's delivery-rank decision.
func (b *liveDispatch) deliveryRankPath() string {
	return "/api/v1/projects/" + b.project + "/delivery-rank"
}

// holdsEventID says whether the board stores an event of id, of any issue, with b.mu held.
func (b *liveDispatch) holdsEventID(id int64) bool {
	for _, events := range b.events {
		if _, held := events[id]; held {
			return true
		}
	}
	return false
}

// readEvent answers GET /api/v1/issues/<key>/events?ids=<id> as Dispatch's feed does, which
// filters by the issue and the id together: the one event of that id the board stores for key, and
// [] where it stores none, also where the id is an event of another issue
// (packages/envoy/internal/dispatch/api/events.go, listIssueEvents). It records each read.
func (b *liveDispatch) readEvent(key string, req *http.Request, w http.ResponseWriter) {
	id, err := strconv.ParseInt(req.URL.Query().Get("ids"), 10, 64)
	if err != nil || len(req.URL.Query()["ids"]) != 1 {
		b.t.Errorf("Dispatch request = %s %s: the daemon reads one event by its id", req.Method, req.URL.String())
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	b.idReads = append(b.idReads, liveDispatchIDRead{Issue: key, ID: id})
	stored, ok := b.events[key][id]
	b.mu.Unlock()
	if !ok {
		_, _ = io.WriteString(w, `[]`)
		return
	}
	_, _ = io.WriteString(w, "["+string(stored)+"]")
}

// idReadsOf is every read of the event feed by id the daemon made for id, under any issue,
// oldest first.
func (b *liveDispatch) idReadsOf(id int64) []liveDispatchIDRead {
	b.mu.Lock()
	defer b.mu.Unlock()
	var reads []liveDispatchIDRead
	for _, read := range b.idReads {
		if read.ID == id {
			reads = append(reads, read)
		}
	}
	return reads
}

// feed has the board serve key's event log from the events it stores (logAfter), and answer its
// issue reads at lastSeq, or at the issue's own sequence where that is newer (issueBody): the log
// the boot's catch-up reads.
func (b *liveDispatch) feed(key string, lastSeq int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fed == nil {
		b.fed = map[string]int64{}
	}
	b.fed[key] = lastSeq
}

// showReviews has the board answer body, a JSON list of reviews newest first, to the review list
// read of artifact (GET /api/v1/artifacts/<artifact>/reviews).
func (b *liveDispatch) showReviews(artifact, body string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reviewLists == nil {
		b.reviewLists = map[string]string{}
	}
	b.reviewLists[artifact] = body
}

// reviewsOf is the review list the board shows of artifact, "" for none.
func (b *liveDispatch) reviewsOf(artifact string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reviewLists[artifact]
}

// feeds says whether the board serves key's event log.
func (b *liveDispatch) feeds(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, fed := b.fed[key]
	return fed
}

// logAfter answers GET /api/v1/issues/<key>/events?after=<seq> as Dispatch's feed does: every
// event the board stores of key whose sequence is above seq, in the order of their sequences.
func (b *liveDispatch) logAfter(key string, req *http.Request, w http.ResponseWriter) {
	after, err := strconv.ParseInt(cmp.Or(req.URL.Query().Get("after"), "0"), 10, 64)
	if err != nil {
		b.t.Errorf("Dispatch request = %s %s: an after that is no sequence", req.Method, req.URL.String())
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	type sequenced struct {
		seq   int64
		event json.RawMessage
	}
	var log []sequenced
	for _, event := range b.events[key] {
		if seq := liveEventSeq(b.t, key, event); seq > after {
			log = append(log, sequenced{seq, event})
		}
	}
	b.mu.Unlock()
	slices.SortFunc(log, func(a, b sequenced) int { return cmp.Compare(a.seq, b.seq) })
	events := make([]json.RawMessage, len(log))
	for i, entry := range log {
		events[i] = entry.event
	}
	if err := json.NewEncoder(w).Encode(events); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the event log of %s: %v", key, err)
	}
}

// holdDocument holds every read of artifact (GET /api/v1/artifacts/<artifact>) from now until the
// returned release runs, which the test's end runs too.
func (b *liveDispatch) holdDocument(artifact string) (release func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.held == nil {
		b.held = map[string]chan struct{}{}
		b.heldArrivals = map[string]chan struct{}{}
	}
	hold := make(chan struct{})
	b.held[artifact] = hold
	b.heldArrivals[artifact] = make(chan struct{})
	var once sync.Once
	release = func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.held, artifact)
			b.mu.Unlock()
			close(hold)
		})
	}
	b.t.Cleanup(release)
	return release
}

// documentHeld is closed when a request reaches artifact's current hold.
func (b *liveDispatch) documentHeld(artifact string) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heldArrivals[artifact]
}

// pathReads counts GET requests of path, including a held request the client later cancels.
func (b *liveDispatch) pathReads(path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readPaths[path]
}

// startCountingReads records subsequent GET requests until stopCountingReads.
func (b *liveDispatch) startCountingReads() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.readPaths = map[string]int{}
}

// stopCountingReads ends counting and returns the recorded counts without later updates.
func (b *liveDispatch) stopCountingReads() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	reads := b.readPaths
	b.readPaths = nil
	return reads
}

// holdWrites holds every status write (PATCH /api/v1/issues/<key>) from now until the returned
// release runs, which the test's end runs too: a held write is recorded (writes) only once it is
// released.
func (b *liveDispatch) holdWrites() (release func()) {
	return b.holdSlot(&b.heldWrites)
}

// holdRankReads holds subsequent delivery-rank requests until release, so a test can observe
// the persisted invalidation before the reader replaces the decision.
func (b *liveDispatch) holdRankReads() (release func()) {
	return b.holdSlot(&b.heldRank)
}

// holdForwardMerges holds every forward-merge read from now until the returned release runs, so a
// test can read what the daemon does while the read is on its way.
func (b *liveDispatch) holdForwardMerges() (release func()) {
	return b.holdSlot(&b.heldForwardMerges)
}

// answerForwardMerge makes the board answer Dispatch's forward-merge read of base, from and to in
// liveRepo with answer from then on.
func (b *liveDispatch) answerForwardMerge(base, from, to string, answer dispatch.ForwardMergeAnswer) {
	b.answerForwardMergeOn(liveRepo, base, from, to, answer)
}

// answerForwardMergeOn makes the board answer Dispatch's forward-merge read of base, from and to in
// repo with answer from then on.
func (b *liveDispatch) answerForwardMergeOn(repo, base, from, to string, answer dispatch.ForwardMergeAnswer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.forwardMerges == nil {
		b.forwardMerges = map[string]dispatch.ForwardMergeAnswer{}
	}
	b.forwardMerges[forwardMergeOf(repo, base, from, to)] = answer
}

// forwardMergeKey is a forward-merge read as the board keeps each read it answered.
func forwardMergeKey(base, from, to string) string {
	return base + " " + from + ".." + to
}

// forwardMergeOf is a forward-merge read of repo as the board keys the answer a test showed.
func forwardMergeOf(repo, base, from, to string) string {
	return repo + " " + forwardMergeKey(base, from, to)
}

// forwardMergeRepo is the repository req reads a forward merge in (GET
// /api/v2/repositories/{owner}/{name}/forward-merge), and false where req is no such read.
func forwardMergeRepo(req *http.Request) (string, bool) {
	repo, ok := strings.CutPrefix(req.URL.Path, "/api/v2/repositories/")
	if !ok {
		return "", false
	}
	repo, ok = strings.CutSuffix(repo, "/forward-merge")
	return repo, ok && strings.Count(repo, "/") == 1
}

// showsForwardMerge says whether req reads a pair a test showed an answer of in the repository it
// names (answerForwardMergeOn).
func (b *liveDispatch) showsForwardMerge(req *http.Request) bool {
	repo, ok := forwardMergeRepo(req)
	if !ok {
		return false
	}
	query := req.URL.Query()
	b.mu.Lock()
	defer b.mu.Unlock()
	_, shown := b.forwardMerges[forwardMergeOf(repo, query.Get("base"), query.Get("from"), query.Get("to"))]
	return shown
}

// serveForwardMerge answers req with the answer a test showed for its pair, and keeps the read.
func (b *liveDispatch) serveForwardMerge(req *http.Request, w http.ResponseWriter) {
	repo, _ := forwardMergeRepo(req)
	query := req.URL.Query()
	key := forwardMergeKey(query.Get("base"), query.Get("from"), query.Get("to"))
	b.mu.Lock()
	answer := b.forwardMerges[forwardMergeOf(repo, query.Get("base"), query.Get("from"), query.Get("to"))]
	b.forwardMergeReads = append(b.forwardMergeReads, key)
	b.mu.Unlock()
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the forward-merge answer of %s in %s: %v", key, repo, err)
	}
}

// forwardMergesRead is every forward-merge read the board answered, oldest first, each as
// forwardMergeKey names it.
func (b *liveDispatch) forwardMergesRead() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.forwardMergeReads)
}

// holdSlot sets *slot to a new hold that waitHeld waits on, until the returned release runs, which
// the test's end runs too.
func (b *liveDispatch) holdSlot(slot *chan struct{}) (release func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	hold := make(chan struct{})
	*slot = hold
	var once sync.Once
	release = func() {
		once.Do(func() {
			b.mu.Lock()
			*slot = nil
			b.mu.Unlock()
			close(hold)
		})
	}
	b.t.Cleanup(release)
	return release
}

// waitHeld counts GETs while counting is on and waits for held document reads, status writes,
// delivery-rank reads and forward-merge reads. It returns false if the daemon hangs up first,
// answering that request 503.
func (b *liveDispatch) waitHeld(w http.ResponseWriter, req *http.Request) bool {
	var hold chan struct{}
	b.mu.Lock()
	if req.Method == http.MethodGet && b.readPaths != nil {
		b.readPaths[req.URL.Path]++
	}
	if document, ok := strings.CutPrefix(req.URL.Path, "/api/v1/artifacts/"); ok && req.Method == http.MethodGet && !strings.Contains(document, "/") {
		hold = b.held[document]
		if arrived := b.heldArrivals[document]; hold != nil && arrived != nil {
			select {
			case <-arrived:
			default:
				close(arrived)
			}
		}
	}
	if issue, ok := strings.CutPrefix(req.URL.Path, "/api/v1/issues/"); ok && req.Method == http.MethodPatch && !strings.Contains(issue, "/") {
		hold = b.heldWrites
	}
	if req.Method == http.MethodPost && req.URL.Path == b.deliveryRankPath() {
		hold = b.heldRank
	}
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/forward-merge") {
		hold = b.heldForwardMerges
	}
	b.mu.Unlock()
	if hold == nil {
		return true
	}
	select {
	case <-hold:
		return true
	case <-req.Context().Done():
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return false
	}
}

// The board refuses a write whose id names a record or a plan of another issue, as Dispatch does:
// 409 STEP_OTHER_ISSUE from the three step routes and 409 PLAN_OTHER_ISSUE from the plan route,
// keeping nothing of the write, so the record and the plan stay their first issue's as they were.
// Each refused write but the rating of the step record is one Dispatch takes under its own issue,
// so the 409 is the other-issue rule's. That rating is refused under its own issue too, for the
// record's kind (400 STEP_INPUT), which is the control, and under another issue for its issue, not
// its kind, since Dispatch's store judges the issue before the kind the record holds
// (workflowstore's putNode). A plan Dispatch refuses for what it states is refused 400 PLAN_INPUT
// under any issue's key, since the store checks a plan write's fields before it finds the node of
// its id (workflowstore's PutPlan): a plan with no task, and a task with no step, under the other
// issue's key.
func TestTheBoardRefusesAnIDOfAnotherIssue(t *testing.T) {
	t.Parallel()
	b := newLiveDispatch(t, "SR1")
	first, other := "SR1-1", "SR1-2"
	put := func(key, path string, write map[string]any) (int, string) {
		t.Helper()
		write["actor"] = map[string]any{"kind": "session", "id": dispatch.DaemonSession(key)}
		body, err := json.Marshal(write)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPut, b.url+"/api/v1/issues/"+key+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT %s of %s: %v", path, key, err)
		}
		defer resp.Body.Close()
		answer, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read the answer to PUT %s of %s: %v", path, key, err)
		}
		return resp.StatusCode, string(answer)
	}
	const step, retro, plan = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"
	for path, write := range map[string]map[string]any{
		"/steps/" + step:  {"task": "default", "kind": "step", "step": 1, "role": "planner", "generation": 1},
		"/steps/" + retro: {"task": "default", "kind": "retro", "step": 0, "role": "implementer", "generation": 1},
		"/plans/" + plan:  {"generation": 1, "source": "default", "tasks": []any{map[string]any{"id": "default", "steps": []any{"planner"}}}},
	} {
		if status, answer := put(first, path, write); status != http.StatusOK {
			t.Fatalf("PUT %s of %s = %d %s, want 200", path, first, status, answer)
		}
	}
	held := func() string {
		b.mu.Lock()
		defer b.mu.Unlock()
		text, err := json.Marshal(map[string]any{"steps": b.steps, "plans": b.plans})
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	before := held()
	// rating is the one rating write the control and the two refused ratings send: a fresh map each
	// time, since put names the writer in the map it is given.
	rating := func() map[string]any { return map[string]any{"rating": 4, "rating_reason": "The plan fit the work."} }
	if status, answer := put(first, "/steps/"+step+"/rating", rating()); status != http.StatusBadRequest || !strings.Contains(answer, `"code":"`+steprecord.CodeInput+`"`) {
		t.Errorf("control: a rating of %s's step record under %s = %d %s, want 400 %s, the rating refused for the record's kind", first, first, status, strings.TrimSpace(answer), steprecord.CodeInput)
	}
	for _, refused := range []struct {
		what, path string
		write      map[string]any
		code       string
	}{
		{"a write of " + first + "'s step record", "/steps/" + step, map[string]any{"model": "claude-opus"}, steprecord.CodeOtherIssue},
		{"a rating of " + first + "'s retro record", "/steps/" + retro + "/rating", rating(), steprecord.CodeOtherIssue},
		{"a rating of " + first + "'s step record", "/steps/" + step + "/rating", rating(), steprecord.CodeOtherIssue},
		{"a variant of " + first + "'s step record", "/steps/" + step + "/experiment", map[string]any{"experiment": "planning", "variant": "b"}, steprecord.CodeOtherIssue},
		{"a write of " + first + "'s plan", "/plans/" + plan, map[string]any{"generation": 2, "source": "default", "tasks": []any{map[string]any{"id": "default", "steps": []any{"tester"}}}}, steprecord.CodePlanOtherIssue},
	} {
		if status, answer := put(other, refused.path, refused.write); status != http.StatusConflict || !strings.Contains(answer, `"code":"`+refused.code+`"`) {
			t.Errorf("%s under %s = %d %s, want 409 %s", refused.what, other, status, strings.TrimSpace(answer), refused.code)
		}
	}
	for what, tasks := range map[string][]any{
		"a plan with no task": {},
		"a task with no step": {map[string]any{"id": "default", "steps": []any{}}},
	} {
		write := map[string]any{"generation": 2, "source": "default", "tasks": tasks}
		if status, answer := put(other, "/plans/"+plan, write); status != http.StatusBadRequest || !strings.Contains(answer, `"code":"`+steprecord.CodePlanInput+`"`) {
			t.Errorf("%s under %s's id = %d %s, want 400 %s, the input refused before the node of the id is found", what, first, status, strings.TrimSpace(answer), steprecord.CodePlanInput)
		}
	}
	if after := held(); after != before {
		t.Errorf("the refused writes changed what the board holds from\n%s\nto\n%s", before, after)
	}
}

// Each issue event the board retains decodes as Dispatch's own, a root's and a child's alike.
func TestEachIssueEventTheBoardRetainsDecodesAsDispatchsOwn(t *testing.T) {
	t.Parallel()
	b := newLiveDispatch(t, "SR1")
	root, child := "SR1-1", "SR1-2"
	b.place(root, "todo", "", true)
	b.place(child, "todo", root, false)
	for _, tc := range []struct {
		key, parent string
		event       liveDispatchEvent
	}{
		{root, "", b.retainIssueCreated(root, "todo")},
		{root, "", b.retainStatusChange(root, 2, "in_progress", "", false)},
		{child, root, b.retainIssueUpdate(child, 1, "testing", root, true, "title")},
	} {
		fact, _, err := intake.DecodeDispatchEvent("SR1", tc.key, tc.event.raw)
		if issue, ok := fact.(intake.DispatchIssue); err != nil || !ok || issue.Parent != tc.parent {
			t.Errorf("the retained event %d of %s decodes to %#v (%v), want an issue under parent %q", tc.event.seq, tc.key, fact, err, tc.parent)
		}
	}
}
