package raw

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

const (
	passMovedSlotsMsg = "admission: a pass moved slots"
	gateOpenedMsg     = "workflow: design gate opened"
	gateClosedMsg     = "workflow: design gate closed"
	// operatorRetryReason is the reason the daemon writes when it releases a phase's hold for the
	// operator's retry of that phase's worker (workflow's retryPhase).
	operatorRetryReason = "the operator retried this phase's worker"
	firstBootStage      = "prompts"
	messageCreatedType  = "message.created"
)

var (
	mergerMoveBackRe  = regexp.MustCompile(`(?s)Legion moved this issue from merging back to (\S+) at the merger's request: (.*)`)
	conflictWordRe    = regexp.MustCompile(`(?i)\bconflict`)
	pullRequestLinkRe = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/pull/([0-9]+)/?$`)
)

// ruleSpec holds the slot-keeping properties of a recorded release rule needed during trace
// building (slot inference and worker start determination).
type ruleSpec struct {
	keepsAllPhases        bool
	readsReadyMark        bool
	linkWaitGivesBack     bool
	childrenWaitGivesBack bool
}

// ruleSpecFor is the slot-keeping properties of the release rule name. Each named release is as
// its own tag ran; every other name, `main` among them, is the daemon's own rule, whose phases
// are record.MainRule.KeepsSlotIn: admitted, awaiting_person, the worker phases through
// reviewing, step, and held.
func ruleSpecFor(name string) ruleSpec {
	if name == "legion-v19.57.3" {
		return ruleSpec{
			keepsAllPhases:        true,
			readsReadyMark:        true,
			linkWaitGivesBack:     false,
			childrenWaitGivesBack: false,
		}
	}
	return ruleSpec{
		keepsAllPhases:        false,
		readsReadyMark:        false,
		linkWaitGivesBack:     true,
		childrenWaitGivesBack: true,
	}
}

func (r ruleSpec) phaseKeepsSlot(p Phase) bool {
	if r.keepsAllPhases {
		return p != PhaseDone && p != PhaseAwaitingChildren
	}
	switch p {
	case PhaseAdmitted, PhasePlanning, PhaseImplementing, PhaseTesting, PhaseReviewing, PhaseStep,
		PhaseAwaitingPerson, PhaseHeld:
		return true
	default:
		return false
	}
}

type slotMove struct {
	at     time.Time
	issue  string
	given  bool
	kind   string
	reason string
}

type visit struct {
	phase       Phase
	enter, exit time.Time
	before      bool
	in, out     *move
	left        bool
	workerStart time.Time
	segment     *window.WorkSegment
	workerless  bool
	merge       *move
}

type move struct {
	at                       time.Time
	from, to                 Phase
	recordedFrom, recordedTo Phase
	trigger                  Trigger
	cause                    string
	drop                     string
}

type launch struct {
	at        time.Time
	role      Role
	resumed   bool
	endedHold bool
	turns     int
}

type issueTrace struct {
	key, project       string
	repo               string
	dispatch           []DispatchEvent
	entries            []window.Entry
	visits             []visit
	slots              []window.SlotSpan
	waits              []window.Wait
	turns              []window.Turn
	turnClaims         []ClaimRef
	pods               []window.PodSpan
	gates              []window.GateEvent
	children           []window.ChildFiling
	leaves             []window.Leave
	lingers            []window.Linger
	ready              []time.Time
	queueDrops         []window.QueueDrop
	mergeForwards      []window.MergeForwardRound
	mergeStateReads    []window.MergeStateRead
	freshRetries       []window.FreshRetry
	launches           []launch
	linkedPullRequests map[string]int
	attributions       []DispatchAttribution
	// podUID is the UID of the pod of the last of pods, as a launch in it named it; "" where only
	// a pod's start line named that pod (podStarted).
	podUID string
}

type traceResult struct {
	project   string
	from      time.Time
	start     time.Time
	parts     []window.Part
	gateLines bool
	issues    map[string]*issueTrace
	slots     []slotMove
	caps      []window.CapAt
	boots     []window.Boot
	downSpans []window.Span
	pauses    []window.PauseSpan
	unplaced  []window.UnreadableInput
}

func (t *traceResult) ruleAt(at time.Time) ruleSpec {
	if len(t.parts) == 0 {
		return ruleSpecFor("main")
	}
	held := 0
	for i, part := range t.parts {
		if !part.From.After(at) {
			held = i
		}
	}
	return ruleSpecFor(t.parts[held].Rule)
}

type readEvent struct {
	event DispatchEvent
	// repo is the repository an issue event's payload names and linked the pull request of
	// each repository its external links name (readIssueExtra); conflictPost says the event
	// is the merger's own post of a move a conflict made (mergerConflictPost). Each is read
	// as the line is read, so that no raw line is held until the window is built.
	repo         string
	linked       map[string]int
	conflictPost bool
}

type turnAt struct {
	issue string
	index int
}

type entryRef struct {
	issue string
	index int
}

type awaitedLeave struct {
	todo   DispatchEvent
	status string
}

type reentry struct {
	event DispatchEvent
	after time.Time
}

type shownStates struct {
	at     []time.Time
	states []*DispatchIssueState
}

func shownOf(iss *issueTrace) shownStates {
	var s shownStates
	for _, ev := range iss.dispatch {
		if ev.Issue != nil {
			s.at = append(s.at, ev.At)
			s.states = append(s.states, ev.Issue)
		}
	}
	return s
}

func (s shownStates) stateAt(at time.Time) *DispatchIssueState {
	i := sort.Search(len(s.at), func(i int) bool { return s.at[i].After(at) })
	if i == 0 {
		return nil
	}
	return s.states[i-1]
}

type traceBuilder struct {
	t             *traceResult
	recordLines   bool
	turns         map[string]turnAt
	buffered      []slotMove
	backKind      map[string]string
	starting      bool
	last          time.Time
	children      map[string][]string
	treeEntered   map[string]bool
	named         map[entryRef]bool
	parked        map[string]uint64
	awaitingLeave map[string]awaitedLeave
	reentering    map[string]reentry
	shown         map[string]shownStates
	posts         map[string][]time.Time
}

// buildTrace reads the window's parts, the daemon's lines and each issue's Dispatch events into
// one trace, in the order of time. rawEvents is the trace's to take: the events of each issue
// are merged into one list and the issue's own list is released as it is merged, so that the
// events of a window of any size are held once and not twice.
func buildTrace(manifest RawManifest, parts []window.Part, lines []LogLine, rawEvents map[string][]readEvent) traceResult {
	start := manifest.From.Add(-time.Duration(manifest.Before))

	held := make(map[string]bool)
	if len(manifest.Lines) > 0 {
		for _, msg := range manifest.Lines {
			held[msg] = true
		}
	} else {
		for _, line := range lines {
			held[line.Head().Msg] = true
		}
	}

	var filteredLines []LogLine
	for _, line := range lines {
		if held[line.Head().Msg] {
			filteredLines = append(filteredLines, line)
		}
	}
	slices.SortStableFunc(filteredLines, func(a, b LogLine) int { return a.Head().Time.Compare(b.Head().Time) })

	read := 0
	for _, evs := range rawEvents {
		read += len(evs)
	}
	events := make([]readEvent, 0, read)
	for _, key := range slices.Sorted(maps.Keys(rawEvents)) {
		var last time.Time
		for _, ev := range rawEvents[key] {
			if ev.event.At.Before(last) {
				ev.event.At = last
			}
			last = ev.event.At
			events = append(events, ev)
		}
		delete(rawEvents, key)
	}
	slices.SortStableFunc(events, func(a, b readEvent) int {
		return cmp.Or(a.event.At.Compare(b.event.At), cmp.Compare(a.event.ID, b.event.ID))
	})

	b := traceBuilder{
		t: &traceResult{
			project:   manifest.Project,
			from:      manifest.From.UTC(),
			start:     start.UTC(),
			parts:     parts,
			gateLines: held[gateOpenedMsg] && held[gateClosedMsg],
			issues:    make(map[string]*issueTrace),
		},
		recordLines:   held[passMovedSlotsMsg],
		turns:         make(map[string]turnAt),
		backKind:      make(map[string]string),
		treeEntered:   make(map[string]bool),
		named:         make(map[entryRef]bool),
		parked:        make(map[string]uint64),
		awaitingLeave: make(map[string]awaitedLeave),
		reentering:    make(map[string]reentry),
		posts:         make(map[string][]time.Time),
	}

	for i, j := 0, 0; i < len(events) || j < len(filteredLines); {
		if i < len(events) && (j == len(filteredLines) || !events[i].event.At.After(filteredLines[j].Head().Time)) {
			b.onEvent(events[i])
			i++
			continue
		}
		b.onLine(filteredLines[j])
		j++
	}
	b.finish()
	return *b.t
}

func (b *traceBuilder) issue(key string) *issueTrace {
	iss, ok := b.t.Issues(key)
	if !ok {
		project, _, _ := strings.Cut(key, "-")
		if issueKey.MatchString(key) && b.t.project != "" && strings.EqualFold(project, b.t.project) {
			project = b.t.project
		}
		iss = &issueTrace{key: key, project: project}
		b.t.issues[key] = iss
	}
	return iss
}

func (t *traceResult) Issues(key string) (*issueTrace, bool) {
	iss, ok := t.issues[key]
	return iss, ok
}

// canonicalRepos gives each issue of the trace the canonical name of the repository its events
// name and of the repository each of its reads of a merge state names: a repository GitHub
// renamed is one repository, and every reading of the window names it by the name it has now.
func (t *traceResult) canonicalRepos(renames repoRenames) {
	for _, iss := range t.issues {
		iss.repo = renames.canonical(iss.repo)
		for i := range iss.mergeStateReads {
			iss.mergeStateReads[i].Repo = renames.canonical(iss.mergeStateReads[i].Repo)
		}
	}
}

func (b *traceBuilder) unplaced(kind, issue, format string, args ...any) {
	b.t.unplaced = append(b.t.unplaced, window.UnreadableInput{
		Kind:    "unplaced-" + kind,
		Subject: issue,
		Reason:  fmt.Sprintf(format, args...),
	})
}

func (iss *issueTrace) openVisit() *visit {
	if n := len(iss.visits); n > 0 && iss.visits[n-1].exit.IsZero() {
		return &iss.visits[n-1]
	}
	return nil
}

func (iss *issueTrace) entry() *window.Entry {
	if n := len(iss.entries); n > 0 {
		return &iss.entries[n-1]
	}
	return nil
}

func (iss *issueTrace) generation() uint64 {
	if e := iss.entry(); e != nil {
		return e.Generation
	}
	return 0
}

func (iss *issueTrace) openWait(kind string) *window.Wait {
	for i := len(iss.waits) - 1; i >= 0; i-- {
		if iss.waits[i].Kind == kind && iss.waits[i].End.IsZero() && iss.waits[i].EndedBy == "" {
			return &iss.waits[i]
		}
	}
	return nil
}

func (iss *issueTrace) entryAt(at time.Time) *window.Entry {
	for i := len(iss.entries) - 1; i >= 0; i-- {
		if !iss.entries[i].At.After(at) {
			return &iss.entries[i]
		}
	}
	return nil
}

func (iss *issueTrace) visitAt(at time.Time) *visit {
	for i := range iss.visits {
		v := &iss.visits[i]
		if !v.enter.After(at) && (v.exit.IsZero() || v.exit.After(at)) {
			return v
		}
	}
	return nil
}

func (iss *issueTrace) visitExitAfter(at time.Time) (time.Time, bool) {
	if v := iss.visitAt(at); v != nil {
		return v.exit, v.left
	}
	return time.Time{}, false
}

func (iss *issueTrace) nextWaitStart(w *window.Wait) time.Time {
	for _, other := range iss.waits {
		if other.Kind == w.Kind && other.Start.After(w.Start) {
			return other.Start
		}
	}
	return time.Time{}
}

func (iss *issueTrace) holdsSlotAt(at time.Time) bool {
	return slices.ContainsFunc(iss.slots, func(s window.SlotSpan) bool {
		return !s.Start.After(at) && (s.End.IsZero() || s.End.After(at))
	})
}

// openPod is the lifetime of the issue's pod that stands open, nil where none does. A lifetime
// ends at the teardown of its pod (PodReleased), at the first launch in another pod
// (podLaunched), or at the issue's leave (left), and at nothing else: a suspension of the pod's
// roles, which an idle release makes before its teardown and a release that does not finish
// leaves in the same pod, ends none.
func (iss *issueTrace) openPod() *window.PodSpan {
	if n := len(iss.pods); n > 0 && iss.pods[n-1].End.IsZero() {
		return &iss.pods[n-1]
	}
	return nil
}

// podLaunched reads a role's launch at at in the pod of UID uid: a launch in the pod whose
// lifetime stands open is one more role of that pod, a launch in another pod ends that lifetime,
// the daemon having replaced its pod, and starts the new pod's, and a launch with no lifetime
// open starts one. A lifetime a pod's start line opened, which names the pod by its name alone,
// is the pod of the launch that names its UID.
func (iss *issueTrace) podLaunched(at time.Time, uid string) {
	switch open := iss.openPod(); {
	case open != nil && iss.podUID == uid:
		return
	case open != nil && iss.podUID == "":
		open.Pod, iss.podUID = uid, uid
		return
	case open != nil:
		open.End = at
	}
	iss.pods = append(iss.pods, window.PodSpan{Pod: uid, Start: at})
	iss.podUID = uid
}

// podStarted reads the start line of a role's process at at in the issue's pod, which names the
// pod by its name pod: with a lifetime open it is a start in that pod, and with none it starts a
// lifetime, whose UID the launch of the same process names (podLaunched).
func (iss *issueTrace) podStarted(at time.Time, pod string) {
	if iss.openPod() == nil {
		iss.pods = append(iss.pods, window.PodSpan{Pod: pod, Start: at})
		iss.podUID = ""
	}
}

// inWindow says whether the window holds a fact of iss of its own: a Dispatch event of it, or a
// line of the daemon's about it. An issue it holds nothing of but the filing of a child under it
// is an ancestor above its reach, which the window lists among its missing ancestors alone.
func (iss *issueTrace) inWindow() bool {
	return len(iss.dispatch) > 0 || len(iss.visits) > 0 || len(iss.entries) > 0 || len(iss.slots) > 0 ||
		len(iss.waits) > 0 || len(iss.turns) > 0 || len(iss.pods) > 0 || len(iss.gates) > 0 ||
		len(iss.leaves) > 0 || len(iss.lingers) > 0 || len(iss.ready) > 0 || len(iss.queueDrops) > 0 ||
		len(iss.mergeForwards) > 0 || len(iss.mergeStateReads) > 0 || len(iss.freshRetries) > 0
}

func (iss *issueTrace) inFlight() [][2]time.Time {
	var stretches [][2]time.Time
	for i, e := range iss.entries {
		var next time.Time
		if i+1 < len(iss.entries) {
			next = iss.entries[i+1].At
		}
		within := func(at time.Time) bool { return standsAt(e.At, next, at) }
		var start time.Time
		for _, span := range iss.slots {
			if within(span.Start) || span.Before && i == 0 {
				start = span.Start
				break
			}
		}
		if start.IsZero() {
			continue
		}
		var end time.Time
		for _, v := range iss.visits {
			if within(v.enter) {
				end = v.exit
			}
		}
		stretches = append(stretches, [2]time.Time{start, end})
	}
	return stretches
}

func withinStretches(stretches [][2]time.Time, at time.Time) bool {
	return slices.ContainsFunc(stretches, func(s [2]time.Time) bool { return standsAt(s[0], s[1], at) })
}

func standsAt(start, end, at time.Time) bool {
	return !start.After(at) && (end.IsZero() || end.After(at))
}

// minTime and maxTime are the earlier and the later of two moments.
func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (b *traceBuilder) onEvent(read readEvent) {
	ev := read.event
	iss := b.issue(ev.Key)
	b.reenter(iss)
	iss.project = ev.Project
	iss.dispatch = append(iss.dispatch, ev)
	switch {
	case ev.Issue != nil:
		if iss.repo == "" && read.repo != "" {
			iss.repo = read.repo
		}
		for r, n := range read.linked {
			if iss.linkedPullRequests == nil {
				iss.linkedPullRequests = make(map[string]int)
			}
			iss.linkedPullRequests[r] = n
		}
		b.childFiled(iss, ev)
		b.maybeEnter(iss, ev)
	case ev.Attribution != nil:
		iss.attributions = append(iss.attributions, *ev.Attribution)
	// The post is the merger's own, of a move a conflict made: the line it was read from
	// said so (readEvent).
	case read.conflictPost:
		b.posts[ev.Key] = append(b.posts[ev.Key], ev.At)
	case ev.Verdict != nil:
		kind := "approved"
		if ev.Type == "artifact.changes_requested" {
			kind = "changes_requested"
		}
		iss.gates = append(iss.gates, window.GateEvent{
			At: ev.At, Kind: kind, Artifact: ev.Verdict.Artifact, Version: ev.Verdict.Version, Seq: ev.Seq,
		})
	}
}

func readIssueExtra(raw json.RawMessage) (repo string, linked map[string]int) {
	var p struct {
		Payload struct {
			Repo          *string           `json:"repo"`
			ResolvedRepo  *string           `json:"resolved_repo"`
			ExternalLinks []json.RawMessage `json:"external_links"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return "", nil
	}
	switch {
	case p.Payload.ResolvedRepo != nil && *p.Payload.ResolvedRepo != "":
		repo = *p.Payload.ResolvedRepo
	case p.Payload.Repo != nil:
		repo = *p.Payload.Repo
	}
	for _, link := range p.Payload.ExternalLinks {
		var url string
		if json.Unmarshal(link, &url) != nil {
			var obj struct {
				URL string `json:"url"`
			}
			if json.Unmarshal(link, &obj) != nil {
				continue
			}
			url = obj.URL
		}
		m := pullRequestLinkRe.FindStringSubmatch(url)
		if m == nil {
			continue
		}
		n, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		if linked == nil {
			linked = make(map[string]int)
		}
		linked[strings.ToLower(m[1])] = n
	}
	return repo, linked
}

func mergerConflictPost(raw json.RawMessage) bool {
	var ev struct {
		Payload struct {
			Body string `json:"body"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return false
	}
	m := mergerMoveBackRe.FindStringSubmatch(ev.Payload.Body)
	return m != nil && conflictWordRe.MatchString(m[2])
}

// daemonWrote says whether actor is the project's own daemon session, which writes the posts and
// the status changes the daemon makes of itself (the daemon's dispatch.DaemonSession).
func daemonWrote(actor Actor, key string) bool {
	project, _, _ := strings.Cut(key, "-")
	return actor.Kind == "session" && actor.ID == "legion-daemon:"+project
}

func (b *traceBuilder) childFiled(iss *issueTrace, ev DispatchEvent) {
	parent := ev.Issue.Parent
	if parent == "" {
		return
	}
	moved := ev.Type != "issue.created"
	if moved {
		var prev *DispatchIssueState
		for i := len(iss.dispatch) - 2; i >= 0; i-- {
			if iss.dispatch[i].Issue != nil {
				prev = iss.dispatch[i].Issue
				break
			}
		}
		if prev != nil && prev.Parent == parent {
			return
		}
	}
	under := b.issue(parent)
	under.children = append(under.children, window.ChildFiling{Child: iss.key, At: ev.At, Moved: moved})
}

func (b *traceBuilder) maybeEnter(iss *issueTrace, ev DispatchEvent) {
	if iss.project != b.t.project {
		return
	}
	switch {
	case ev.Issue.Status != "todo":
		delete(b.awaitingLeave, iss.key)
	case iss.openVisit() == nil:
		b.enter(iss, ev, ev.At)
	default:
		if status, out := takenOutBefore(iss); out {
			b.awaitingLeave[iss.key] = awaitedLeave{todo: ev, status: status}
		}
	}
}

func takenOutBefore(iss *issueTrace) (string, bool) {
	seen := false
	for _, ev := range slices.Backward(iss.dispatch) {
		if ev.Issue == nil {
			continue
		}
		if seen {
			return ev.Issue.Status, OutOfWorkflow(ev.Issue.Status)
		}
		seen = true
	}
	return "", false
}

func (b *traceBuilder) enter(iss *issueTrace, ev DispatchEvent, at time.Time) {
	tree := ""
	parent, filed := b.t.issues[ev.Issue.Parent]
	if filed {
		b.reenter(parent)
	}
	if filed && parent.openVisit() != nil && parent.entry() != nil {
		tree = parent.entry().TreeAt(at)
	} else if hasLegionLabel(ev.Issue.Labels) {
		tree = iss.key
	}
	if tree == "" {
		return
	}
	gen := iss.generation() + 1
	if root, ok := b.t.issues[tree]; ok && tree != iss.key && len(iss.entries) == 0 {
		gen = max(root.generation(), 1)
		b.treeEntered[iss.key] = true
	}
	parked, adopted := b.parked[iss.key]
	if adopted {
		gen = parked + 1
		delete(b.parked, iss.key)
	}
	iss.entries = append(iss.entries, window.Entry{At: at, Tree: tree, Generation: gen, Reopen: len(iss.entries) > 0})
	iss.visits = append(iss.visits, visit{phase: PhaseAdmitted, enter: at})
	if adopted {
		b.named[entryRef{issue: iss.key, index: len(iss.entries) - 1}] = true
	}
}

func (b *traceBuilder) leaveGoesOn(key string, at time.Time) {
	if r, due := b.reentering[key]; due {
		r.after = maxTime(r.after, at)
		b.reentering[key] = r
	}
}

func (b *traceBuilder) reenter(iss *issueTrace) {
	r, due := b.reentering[iss.key]
	if !due {
		return
	}
	delete(b.reentering, iss.key)
	if iss.openVisit() == nil {
		b.enter(iss, r.event, r.after)
	}
}

func (b *traceBuilder) noteCap(at time.Time, cap int) {
	if cap <= 0 {
		return
	}
	if len(b.t.caps) == 0 || b.t.caps[len(b.t.caps)-1].Cap != cap {
		b.t.caps = append(b.t.caps, window.CapAt{At: at, Cap: cap})
	}
}

func (b *traceBuilder) boot(at time.Time) {
	if n := len(b.t.boots); n > 0 && !b.last.IsZero() && b.last.Before(at) {
		from := b.last
		if stopped := b.t.boots[n-1].Stopped; !stopped.IsZero() && stopped.Before(from) {
			from = stopped
		}
		b.t.downSpans = append(b.t.downSpans, window.Span{From: from, To: at})
	}
	b.t.boots = append(b.t.boots, window.Boot{At: at})
}

func (b *traceBuilder) onLine(line LogLine) {
	at := line.Head().Time
	if _, ok := line.(StartFailure); ok {
		return
	}
	if _, ok := line.(GuardKill); ok {
		return
	}
	if read, ok := line.(MergeStateRead); ok {
		iss := b.issue(read.Issue)
		iss.mergeStateReads = append(iss.mergeStateReads, window.MergeStateRead{
			At: at, ReadAt: read.ReadAt, Repo: read.Repo, PullRequest: read.PullRequest,
			HeadSHA: read.HeadSHA, RecordedHead: read.RecordedHead, Base: read.Base,
			BaseSHA: read.BaseSHA, Mergeable: read.Mergeable, MergeState: read.MergeState,
		})
		return
	}

	starts := false
	switch l := line.(type) {
	case ProcessStart:
		starts = true
	case BootStage:
		starts = l.Stage == firstBootStage
	}
	switch {
	case starts && (!b.starting || len(b.t.boots) == 0):
		b.boot(at)
	case !starts && len(b.t.boots) == 0:
		b.boot(b.t.start)
	}
	b.starting = starts
	b.last = at

	switch l := line.(type) {
	case DaemonStarted:
		boot := &b.t.boots[len(b.t.boots)-1]
		boot.Started = at
		b.noteCap(at, l.AdmissionCap)
	case ProcessStop:
		if boot := &b.t.boots[len(b.t.boots)-1]; boot.Stopped.IsZero() {
			boot.Stopped = at
		}
	case ReconcileHolding:
		if boot := &b.t.boots[len(b.t.boots)-1]; boot.Holding.IsZero() {
			boot.Holding = at
		}
	case ConsumerCaughtUp:
		if boot := &b.t.boots[len(b.t.boots)-1]; !boot.Holding.IsZero() && boot.CaughtUp.IsZero() {
			boot.CaughtUp = at
		} else {
			b.unplaced("boot", "", "%s at %s releases a hold no boot holds", l.Msg, at.Format(time.RFC3339Nano))
		}
	case PauseBegan:
		b.t.pauses = append(b.t.pauses, window.PauseSpan{Pause: l.Pause, Reason: l.Reason, From: at})
	case PauseEnded:
		if n := len(b.t.pauses); n > 0 && b.t.pauses[n-1].To.IsZero() && b.t.pauses[n-1].Pause == l.Pause {
			b.t.pauses[n-1].To = at
		} else {
			b.unplaced("pause", "", "%s ends pause %d which is not open", l.Msg, l.Pause)
		}
	case PhaseChanged:
		b.moved(l)
	case SlotTaken:
		b.noteCap(at, l.Cap)
		b.reenter(b.issue(l.Issue))
		kind := b.backKind[l.Issue]
		delete(b.backKind, l.Issue)
		b.slotMoved(slotMove{at: at, issue: l.Issue, given: true, kind: kind})
	case SlotReleased:
		b.noteCap(at, l.Cap)
		b.leaveGoesOn(l.Issue, at)
		b.slotMoved(slotMove{at: at, issue: l.Issue})
	case PassMovedSlots:
		b.noteCap(at, l.Cap)
		for _, taken := range l.Taken {
			b.leaveGoesOn(taken.Issue, at)
		}
		for _, given := range l.Given {
			b.reenter(b.issue(given.Issue))
		}
		b.passMoved(l)
	case SlotBackWorkReturned:
		b.backKind[l.Issue] = "returning"
	case SlotBackWaitEnded:
		b.backKind[l.Issue] = "waiting_on_issue"
	case RootJoined:
		iss := b.issue(l.Issue)
		if iss.openVisit() == nil && l.Generation > 0 {
			b.parked[l.Issue] = l.Generation
		} else {
			iss.movedInto(l.Tree, at)
		}
	case WaitsOnIssues:
		b.issue(l.Issue)
	case WaitsForChildren:
		iss := b.issue(l.Issue)
		b.reenter(iss)
		b.generationIs(iss, l.Generation)
		iss.waits = append(iss.waits, window.Wait{Kind: window.WaitChildren, Start: at, Told: true})
	case WaitsOnPerson:
		iss := b.issue(l.Issue)
		wait := window.Wait{Kind: window.WaitPerson, Start: at, SinceSeq: l.SinceSeq, Reason: l.Reason}
		wait.Ask, wait.Version = personWaitSubject(l.Reason)
		if wait.Version > 0 {
			wait.Artifact = latestArtifact(iss, at)
		}
		iss.waits = append(iss.waits, wait)
	case GateRegistered:
		iss := b.issue(l.Issue)
		iss.gates = append(iss.gates, window.GateEvent{
			At: at, Kind: "registered", Artifact: l.Artifact, Step: l.Step, Version: l.Version,
			Open: l.Open, ChangesRequested: l.ChangesRequested,
		})
	case GateOpened:
		iss := b.issue(l.Issue)
		iss.gates = append(iss.gates, window.GateEvent{
			At: at, Kind: "opened", Artifact: l.Artifact, Version: l.Version, Open: true, Event: l.Event,
		})
	case GateClosed:
		iss := b.issue(l.Issue)
		iss.gates = append(iss.gates, window.GateEvent{
			At: at, Kind: "closed", Artifact: l.Artifact, Version: l.Version, Event: l.Event,
		})
	case HoldReleased:
		iss := b.issue(l.Issue)
		switch w := iss.openWait(window.WaitHeld); {
		case w != nil:
			w.End, w.EndedBy = at, "released"
		case l.Reason == operatorRetryReason:
			b.freshRetried(iss, at, l.Phase)
		default:
			b.unplaced("hold", l.Issue, "%s releases a hold that is not standing", l.Msg)
		}
	case ClaimFailed:
		b.turnEnds(l.Claim, at, "claim_failed", false)
		if l.Claim.Issue != "" {
			iss := b.issue(l.Claim.Issue)
			if v := iss.openVisit(); v != nil && l.Claim.Role != "architect" && phaseRole(v.phase) == l.Claim.Role {
				b.holdBegins(iss, at, v.phase, l.Claim.Role, l.Cause)
			}
		}
	case LeftWorkflow:
		b.left(b.issue(l.Issue), at, l.Status)
	case TreeLingers:
		b.leaveGoesOn(l.Tree, at)
		root := b.issue(l.Tree)
		b.generationIs(root, l.Generation)
		root.lingers = append(root.lingers, window.Linger{At: at, Until: l.Until})
	case LingerClosed:
		root := b.issue(l.Tree)
		b.generationIs(root, l.Generation)
		if n := len(root.lingers); n > 0 && root.lingers[n-1].Closed.IsZero() {
			root.lingers[n-1].Closed = at
		} else {
			b.unplaced("linger", l.Tree, "%s closes a linger that is not standing", l.Msg)
		}
	case TurnStarted:
		b.turnStarts(l)
	case TurnEnded:
		if !l.Outcome {
			b.turnEnds(l.Claim, at, "ended", true)
		}
	case Suspended:
		b.turnEnds(l.Claim, at, "suspended", false)
	case ProcessEnded:
		b.turnEnds(l.Claim, at, string(l.By), false)
	case CheckClosed:
		b.checkClosed(b.issue(l.Issue), at)
	case QueueLeftNothingRead:
		iss := b.issue(l.Issue)
		iss.queueDrops = append(iss.queueDrops, window.QueueDrop{At: at, Line: l.Msg, Why: l.Why})
	case QueueLeftReadOnce:
		iss := b.issue(l.Issue)
		iss.queueDrops = append(iss.queueDrops, window.QueueDrop{At: at, Line: l.Msg})
	case MergeForwardAsked:
		iss := b.issue(l.Issue)
		if n := len(iss.mergeForwards); n == 0 || !iss.mergeForwards[n-1].End.IsZero() {
			iss.mergeForwards = append(iss.mergeForwards, window.MergeForwardRound{Start: at, Phase: string(l.Phase)})
		}
	case MergeForwardLanded:
		iss := b.issue(l.Issue)
		if n := len(iss.mergeForwards); n > 0 && iss.mergeForwards[n-1].End.IsZero() {
			iss.mergeForwards[n-1].End = at
		}
	case MergedCloseWaits:
		b.mergeWaits(l)
	case PodStarted:
		if l.Claim.Issue != "" {
			b.issue(l.Claim.Issue).podStarted(at, l.Pod)
		}
	case PodReleased:
		if open := b.issue(l.Issue).openPod(); open != nil {
			open.End, open.Released = at, true
		}
	case Launched:
		if iss, ok := b.t.issues[l.Claim.Issue]; ok && l.Claim.Issue != "" {
			ended := b.holdWentOn(iss, at, l.Claim.Role)
			iss.launches = append(iss.launches, launch{at: at, role: l.Claim.Role, resumed: l.Resumed, endedHold: ended, turns: len(iss.turns)})
		}
		if uid := l.PodUID(); uid != "" && l.Claim.Issue != "" {
			b.issue(l.Claim.Issue).podLaunched(at, uid)
		}
	case ProcessStart, BootStage:
	}
}

func (b *traceBuilder) generationIs(iss *issueTrace, generation uint64) {
	if e := iss.entry(); e != nil && generation > 0 {
		e.Generation = generation
		b.named[entryRef{issue: iss.key, index: len(iss.entries) - 1}] = true
	}
}

func (b *traceBuilder) moved(l PhaseChanged) {
	at := l.Time
	iss := b.issue(l.Issue)
	b.reenter(iss)
	delete(b.awaitingLeave, iss.key)
	b.holdWentOn(iss, at, "")
	from, to := foldPhase(l.From), foldPhase(l.To)
	if !isKnownTrigger(l.Trigger) {
		b.unplaced("move", l.Issue, "unknown trigger %q on move from %s to %s", l.Trigger, l.From, l.To)
	}
	v := iss.openVisit()
	switch {
	case v == nil && len(iss.entries) == 0:
		enter, before := b.t.start, true
		if len(iss.dispatch) > 0 && iss.dispatch[0].At.After(b.t.start) {
			enter, before = iss.dispatch[0].At, false
			b.unplaced("entry", l.Issue, "moved out of %s without an entry event", l.From)
		}
		iss.entries = append(iss.entries, window.Entry{At: enter, Tree: l.Tree, Generation: 1})
		iss.visits = append(iss.visits, visit{phase: from, enter: enter, before: before})
	case v == nil:
		b.unplaced("move", l.Issue, "moved out of %s while standing in no phase", l.From)
		iss.entries = append(iss.entries, window.Entry{At: at, Tree: l.Tree, Generation: iss.generation() + 1, Reopen: true})
		iss.visits = append(iss.visits, visit{phase: from, enter: at})
	case v.phase != from && v.enter.Before(b.t.start):
		v.exit = b.t.start
		iss.visits = append(iss.visits, visit{phase: from, enter: b.t.start, before: true})
	case v.phase != from:
		b.unplaced("move", l.Issue, "moved out of %s while standing in %s", l.From, v.phase)
		v.exit = at
		iss.visits = append(iss.visits, visit{phase: from, enter: at})
	}
	v = iss.openVisit()
	iss.movedInto(l.Tree, at)
	if from == to {
		iss.ready = append(iss.ready, at)
		return
	}
	m := move{at: at, from: from, to: to, recordedFrom: l.From, recordedTo: l.To, trigger: l.Trigger}
	if from == PhaseMerging {
		for _, drop := range slices.Backward(iss.queueDrops) {
			if !drop.At.Before(v.enter) && !drop.At.After(at) {
				m.drop = drop.Line
				break
			}
		}
	}
	if movesBack(from, to) {
		if cause, ok := causeOf(l.Trigger, from, to, m.drop); ok {
			m.cause = cause
		} else {
			b.unplaced("move", l.Issue, "move back from %s to %s by %s has no cause", from, to, l.Trigger)
		}
	}
	out := m
	v.exit, v.out = at, &out
	if to != PhaseDone {
		in := m
		iss.visits = append(iss.visits, visit{phase: to, enter: at, in: &in})
	}
	if l.Trigger == TriggerChildrenOpen {
		iss.waits = append(iss.waits, window.Wait{Kind: window.WaitChildren, Start: at})
	}
}

func (b *traceBuilder) mergeWaits(l MergedCloseWaits) {
	at := l.Time
	iss := b.issue(l.Issue)
	v := iss.openVisit()
	if v == nil || v.phase != PhaseMerging {
		b.unplaced("move", l.Issue, "merged close waits while not in merging")
		return
	}
	if v.merge == nil {
		v.merge = &move{
			at: at, from: PhaseMerging, to: PhaseDone,
			recordedFrom: PhaseMerging, recordedTo: PhaseDone, trigger: TriggerPullRequestMerged,
		}
	}
}

func (b *traceBuilder) slotMoved(m slotMove) {
	if b.recordLines {
		b.buffered = append(b.buffered, m)
		return
	}
	b.t.slots = append(b.t.slots, m)
}

// passMoved takes the slots one pass moved from its record line: each slot it took back, with the
// reason that took it, and each slot it gave out, with the kind of entry its issue stood as, in
// the pass's own order, the releases first. A release is a release whatever took it, the slots of
// a tree whose own root is admitted again (root_readmitted) among them. The candidates the pass
// passed over took no slot and gave none back — one the P0 bound held (p0_bound) waited in the
// line as one the cap or a signal held does — so the line's third list moves nothing here.
func (b *traceBuilder) passMoved(l PassMovedSlots) {
	consume := func(issue string, given bool) {
		if i := slices.IndexFunc(b.buffered, func(m slotMove) bool { return m.issue == issue && m.given == given }); i >= 0 {
			b.buffered = slices.Delete(b.buffered, i, i+1)
		}
	}
	for _, taken := range l.Taken {
		consume(taken.Issue, false)
	}
	for _, given := range l.Given {
		consume(given.Issue, true)
	}
	b.t.slots = append(b.t.slots, b.buffered...)
	b.buffered = b.buffered[:0]
	for _, taken := range l.Taken {
		b.t.slots = append(b.t.slots, slotMove{at: l.Time, issue: taken.Issue, reason: taken.Reason})
	}
	for _, given := range l.Given {
		b.t.slots = append(b.t.slots, slotMove{at: l.Time, issue: given.Issue, given: true, kind: given.Kind})
	}
}

func personWaitSubject(reason string) (ask string, version int) {
	var q string
	if _, err := fmt.Sscanf(reason, "question %s is awaiting an answer", &q); err == nil {
		return q, 0
	}
	if _, err := fmt.Sscanf(reason, "spec version %d is awaiting a person's review", &version); err == nil {
		return "", version
	}
	return "", 0
}

func latestArtifact(iss *issueTrace, at time.Time) string {
	for _, g := range slices.Backward(iss.gates) {
		if g.Kind == "registered" && !g.At.After(at) {
			return g.Artifact
		}
	}
	return ""
}

func (b *traceBuilder) holdBegins(iss *issueTrace, at time.Time, from Phase, role Role, reason string) {
	if w := iss.openWait(window.WaitHeld); w != nil {
		w.Reason = reason
		return
	}
	iss.waits = append(iss.waits, window.Wait{Kind: window.WaitHeld, Start: at, From: string(from), Role: string(role), Reason: reason})
}

func (b *traceBuilder) holdWentOn(iss *issueTrace, at time.Time, role Role) bool {
	w := iss.openWait(window.WaitHeld)
	if w == nil || (role != "" && w.Role != string(role)) {
		return false
	}
	w.End, w.EndedBy = at, "went_on"
	return true
}

func (b *traceBuilder) freshRetried(iss *issueTrace, at time.Time, in Phase) {
	retried := foldPhase(in)
	role := phaseRole(retried)
	v := iss.openVisit()
	if role == "" || v == nil || v.phase != retried {
		return
	}
	for _, l := range slices.Backward(iss.launches) {
		if l.at.Before(v.enter) {
			return
		}
		if l.role != role {
			continue
		}
		if !l.resumed && !l.endedHold && !slices.ContainsFunc(iss.turns[l.turns:], func(t window.Turn) bool {
			return t.Role == string(role)
		}) {
			iss.freshRetries = append(iss.freshRetries, window.FreshRetry{At: at, Phase: string(retried), Role: string(role)})
		}
		return
	}
}

func (b *traceBuilder) left(iss *issueTrace, at time.Time, status string) {
	b.reenter(iss)
	iss.leaves = append(iss.leaves, window.Leave{At: at, Status: status})
	if v := iss.openVisit(); v != nil {
		v.exit, v.left = at, true
	}
	if w := iss.openWait(window.WaitHeld); w != nil {
		w.End, w.EndedBy = at, "left_workflow"
	}
	if n := len(iss.mergeForwards); n > 0 && iss.mergeForwards[n-1].End.IsZero() {
		iss.mergeForwards[n-1].End = at
	}
	if open := iss.openPod(); open != nil {
		open.End = at
	}
	for _, open := range b.turns {
		if open.issue == iss.key {
			b.turnEnds(iss.turnClaims[open.index], at, "left", false)
		}
	}
	if waiting, waits := b.awaitingLeave[iss.key]; waits {
		delete(b.awaitingLeave, iss.key)
		if waiting.status == status {
			b.reentering[iss.key] = reentry{event: waiting.todo, after: at}
		}
	}
}

func (b *traceBuilder) checkClosed(iss *issueTrace, at time.Time) {
	if iss.openVisit() != nil {
		return
	}
	for _, open := range b.turns {
		if open.issue == iss.key && iss.turnClaims[open.index].Role == "tester" {
			b.turnEnds(iss.turnClaims[open.index], at, "retired", false)
		}
	}
}

func (b *traceBuilder) turnStarts(l TurnStarted) {
	if _, open := b.turns[l.Claim.Token]; open {
		b.unplaced("turn", l.Claim.Issue, "%s starts a turn while one is open", l.Claim.Token)
		b.turnEnds(l.Claim, l.Time, "ended", false)
	}
	if l.Claim.Issue == "" {
		b.turns[l.Claim.Token] = turnAt{}
		return
	}
	iss := b.issue(l.Claim.Issue)
	iss.turns = append(iss.turns, window.Turn{Role: string(l.Claim.Role), Generation: l.Generation, Start: l.Time})
	iss.turnClaims = append(iss.turnClaims, l.Claim)
	b.turns[l.Claim.Token] = turnAt{issue: iss.key, index: len(iss.turns) - 1}
}

func (b *traceBuilder) turnEnds(ref ClaimRef, at time.Time, by string, ownLine bool) {
	open, ok := b.turns[ref.Token]
	if !ok {
		if ownLine {
			b.unplaced("turn", ref.Issue, "%s ends a turn with none open", ref.Token)
		}
		return
	}
	delete(b.turns, ref.Token)
	if open.issue == "" {
		return
	}
	turns := b.t.issues[open.issue].turns
	turns[open.index].End, turns[open.index].EndedBy = at, by
}

func (b *traceBuilder) finish() {
	for _, key := range slices.Sorted(maps.Keys(b.reentering)) {
		b.reenter(b.t.issues[key])
	}
	b.childGenerations()
	b.t.slots = append(b.t.slots, b.buffered...)
	b.buffered = nil
	slices.SortStableFunc(b.t.slots, func(x, y slotMove) int { return x.at.Compare(y.at) })
	b.spans()
	b.inferSlots()
	keys := slices.Sorted(maps.Keys(b.t.issues))
	for _, key := range keys {
		iss := b.t.issues[key]
		if len(iss.visits) > 0 && len(iss.dispatch) == 0 {
			b.unplaced("entry", key, "%s runs in the workflow with no Dispatch events", key)
		}
		b.mergerConflicts(iss)
		b.linkWaits(iss)
		b.childrenWaitEnds(iss)
		b.personWaitEnds(iss)
	}
	b.inferStartSlots()
	for _, key := range keys {
		iss := b.t.issues[key]
		slices.SortStableFunc(iss.waits, func(x, y window.Wait) int { return x.Start.Compare(y.Start) })
		for i := range iss.waits {
			if iss.waits[i].EndedBy == "" {
				iss.waits[i].EndedBy = "open"
			}
		}
		for i := range iss.turns {
			if iss.turns[i].EndedBy == "" {
				iss.turns[i].EndedBy = "open"
			}
		}
		b.forWait(iss)
		b.segments(iss)
	}
}

func (b *traceBuilder) childGenerations() {
	for _, key := range slices.Sorted(maps.Keys(b.treeEntered)) {
		iss := b.t.issues[key]
		for i := range iss.entries {
			e := &iss.entries[i]
			switch {
			case b.named[entryRef{issue: key, index: i}]:
			case i > 0:
				e.Generation = iss.entries[i-1].Generation + 1
			default:
				if root, ok := b.t.issues[e.Tree]; ok && e.Tree != key {
					if at := root.entryAt(e.At); at != nil {
						e.Generation = max(at.Generation, 1)
					}
				}
			}
		}
	}
}

func (b *traceBuilder) spans() {
	for _, m := range b.t.slots {
		iss := b.issue(m.issue)
		n := len(iss.slots)
		holding := n > 0 && iss.slots[n-1].End.IsZero()
		switch {
		case m.given && holding:
			b.unplaced("slot", m.issue, "%s takes a slot while holding one", m.issue)
			iss.slots[n-1].End = m.at
			iss.slots = append(iss.slots, window.SlotSpan{Start: m.at, Kind: m.kind})
		case m.given:
			iss.slots = append(iss.slots, window.SlotSpan{Start: m.at, Kind: m.kind})
		case holding:
			iss.slots[n-1].End, iss.slots[n-1].Reason = m.at, m.reason
		default:
			iss.slots = append(iss.slots, window.SlotSpan{Start: b.t.start, End: m.at, Before: true, Reason: m.reason})
		}
	}
}

func (b *traceBuilder) inferSlots() {
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		iss := b.t.issues[key]
		first := slices.IndexFunc(iss.visits, func(v visit) bool {
			return !v.enter.After(b.t.start) && (v.exit.IsZero() || v.exit.After(b.t.start))
		})
		if len(iss.slots) > 0 || first < 0 {
			continue
		}
		standing := iss.visits[first]
		shown := standing.before || standing.out != nil
		if !shown || !b.t.ruleAt(standing.enter).phaseKeepsSlot(standing.phase) {
			continue
		}
		iss.slots = append(iss.slots, window.SlotSpan{
			Start: b.t.start, Before: true, Inferred: true, End: b.slotKeptUntil(iss, first),
		})
	}
}

func (b *traceBuilder) slotKeptUntil(iss *issueTrace, from int) time.Time {
	var end time.Time
	for i := from; i < len(iss.visits); i++ {
		v := iss.visits[i]
		if i > from && v.in == nil {
			break
		}
		if !b.t.ruleAt(v.enter).phaseKeepsSlot(v.phase) {
			return v.enter
		}
		if end = v.exit; end.IsZero() {
			break
		}
	}
	return end
}

// inferStartSlots gives each issue that stands at the window's start in a phase its rule keeps a
// slot in, and that holds none there by the slot lines, the slot it held from its last entry into
// that run of phases: its last slot went back before the start, or no line names one, and it took
// one again by a way the window holds no slot line of. The issue holds no slot span that stands
// at the start; no wait of it stands there that gives the slot back under the rule
// (waitGivesBackAt); its visit to merging, where it stands in one, holds no merger's ready mark
// before the start that the rule gave the slot back at (readyMarkAt), since from that mark on the
// issue keeps no slot in the visit; and a worker of the run started in it after its last slot went
// back and before the start, which is the record's sight of the slot, since the daemon starts the
// worker of a phase that keeps a slot only once its issue holds one. An architect's turn starts on
// no slot, so it gives none. The slot runs from the later of the run's entry and the end of the
// issue's last slot until the rule gives it back (slotKeptUntil, as inferSlots reads it); a slot
// line after the start that gives the issue a slot before then shows it held none, and leaves it
// without. An issue the slot puts in flight at the start has its link waits read again, since they
// are read in flight alone, and one of them that stands at the start, which would have given the
// slot back, takes it away again.
func (b *traceBuilder) inferStartSlots() {
	from := b.t.from
	rule := b.t.ruleAt(from)
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		iss := b.t.issues[key]
		at := slices.IndexFunc(iss.visits, func(v visit) bool { return standsAt(v.enter, v.exit, from) })
		if at < 0 || !b.t.ruleAt(iss.visits[at].enter).phaseKeepsSlot(iss.visits[at].phase) ||
			slotStandsAt(iss, from) || waitGivesBackAt(iss, from, rule) {
			continue
		}
		if mark, ready := readyMarkAt(iss, from); ready && b.t.ruleAt(mark).readsReadyMark {
			continue
		}
		first := at
		for first > 0 {
			v, before := iss.visits[first], iss.visits[first-1]
			if v.in == nil || !before.exit.Equal(v.enter) || before.phase == PhaseAdmitted ||
				!b.t.ruleAt(before.enter).phaseKeepsSlot(before.phase) {
				break
			}
			first--
		}
		start := iss.visits[first].enter
		for _, span := range iss.slots {
			if !span.End.IsZero() && span.End.Before(from) && span.End.After(start) {
				start = span.End
			}
		}
		started := slices.ContainsFunc(iss.turns, func(t window.Turn) bool {
			if t.Start.Before(start) || !t.Start.Before(from) {
				return false
			}
			v := iss.visitAt(t.Start)
			return v != nil && workerPhase(v.phase) && t.Role == string(phaseRole(v.phase))
		})
		if !started {
			continue
		}
		span := window.SlotSpan{Start: start, Inferred: true, End: b.slotKeptUntil(iss, at)}
		if slices.ContainsFunc(iss.slots, func(given window.SlotSpan) bool {
			return given.Start.After(from) && (span.End.IsZero() || given.Start.Before(span.End))
		}) {
			continue
		}
		flying := withinStretches(iss.inFlight(), from)
		place := len(iss.slots)
		for place > 0 && iss.slots[place-1].Start.After(span.Start) {
			place--
		}
		iss.slots = slices.Insert(iss.slots, place, span)
		if flying {
			continue
		}
		b.readLinkWaitsAgain(iss)
		if waitGivesBackAt(iss, from, rule) {
			iss.slots = slices.Delete(iss.slots, place, place+1)
			b.readLinkWaitsAgain(iss)
		}
	}
}

// readyMarkAt is the merger's ready mark (issueTrace.ready) that stands at at in iss's visit to
// merging, and whether there is one. Under a rule that gives the slot back at that mark
// (ruleSpec.readsReadyMark) the issue keeps no slot in the visit from the mark on.
func readyMarkAt(iss *issueTrace, at time.Time) (time.Time, bool) {
	for _, v := range iss.visits {
		if v.phase != PhaseMerging || !standsAt(v.enter, v.exit, at) {
			continue
		}
		for _, mark := range iss.ready {
			if !mark.Before(v.enter) && mark.Before(at) {
				return mark, true
			}
		}
	}
	return time.Time{}, false
}

// slotStandsAt says whether a slot span of iss stands at at: begun at or before it and not ended
// before it.
func slotStandsAt(iss *issueTrace, at time.Time) bool {
	return slices.ContainsFunc(iss.slots, func(s window.SlotSpan) bool {
		return !s.Start.After(at) && (s.End.IsZero() || !s.End.Before(at))
	})
}

// waitGivesBackAt says whether a wait of iss that stands at at gives the issue's slot back under
// rule: a link or children wait where the rule gives the slot back for it, a wait on a person
// where the rule keeps no slot awaiting one, a hold where it keeps none held.
func waitGivesBackAt(iss *issueTrace, at time.Time, rule ruleSpec) bool {
	return slices.ContainsFunc(iss.waits, func(w window.Wait) bool {
		if !standsAt(w.Start, w.End, at) {
			return false
		}
		switch w.Kind {
		case window.WaitLink:
			return rule.linkWaitGivesBack
		case window.WaitChildren:
			return rule.childrenWaitGivesBack
		case window.WaitPerson:
			return !rule.phaseKeepsSlot(PhaseAwaitingPerson)
		case window.WaitHeld:
			return !rule.phaseKeepsSlot(PhaseHeld)
		}
		return false
	})
}

// readLinkWaitsAgain reads iss's link waits again from its slots as they stand (linkWaits), which
// are read in the stretches it is in flight alone.
func (b *traceBuilder) readLinkWaitsAgain(iss *issueTrace) {
	iss.waits = slices.DeleteFunc(iss.waits, func(w window.Wait) bool { return w.Kind == window.WaitLink })
	b.linkWaits(iss)
}

func (b *traceBuilder) mergerConflicts(iss *issueTrace) {
	for _, at := range b.posts[iss.key] {
		last := -1
		for i := range iss.visits {
			if out := iss.visits[i].out; out != nil && !out.at.After(at) && out.from == PhaseMerging && movesBack(out.from, out.to) {
				last = i
			}
		}
		if last < 0 {
			continue
		}
		out := iss.visits[last].out
		if out.trigger != TriggerBackward || out.cause != CauseSendBack {
			continue
		}
		out.cause = CauseConflict
		if next := last + 1; next < len(iss.visits) && iss.visits[next].in != nil && iss.visits[next].in.at.Equal(out.at) {
			iss.visits[next].in.cause = CauseConflict
		}
	}
}

func (b *traceBuilder) dispatchStateAt(iss *issueTrace, at time.Time) *DispatchIssueState {
	if b.shown == nil {
		b.shown = make(map[string]shownStates)
	}
	s, ok := b.shown[iss.key]
	if !ok {
		s = shownOf(iss)
		b.shown[iss.key] = s
	}
	return s.stateAt(at)
}

func (b *traceBuilder) linkWaits(iss *issueTrace) {
	stretches := iss.inFlight()
	if len(stretches) == 0 {
		return
	}
	named := make(map[string]bool)
	var moments []time.Time
	for _, ev := range iss.dispatch {
		if ev.Issue == nil {
			continue
		}
		moments = append(moments, ev.At)
		for _, k := range ev.Issue.BlockedBy {
			named[k] = true
		}
	}
	if len(named) == 0 {
		return
	}
	for k := range named {
		if blocker, ok := b.t.issues[k]; ok {
			for _, ev := range blocker.dispatch {
				moments = append(moments, ev.At)
			}
		}
	}
	for _, s := range stretches {
		moments = append(moments, s[0])
		if !s[1].IsZero() {
			moments = append(moments, s[1])
		}
	}
	for _, v := range iss.visits {
		moments = append(moments, v.enter)
	}
	slices.SortFunc(moments, time.Time.Compare)
	moments = slices.CompactFunc(moments, time.Time.Equal)

	unfinished := func(at time.Time) []string {
		st := b.dispatchStateAt(iss, at)
		if st == nil {
			return nil
		}
		var open []string
		for _, k := range st.BlockedBy {
			blocker, ok := b.t.issues[k]
			if !ok {
				open = append(open, k)
				continue
			}
			if shown := b.dispatchStateAt(blocker, at); shown == nil || shown.Status != "done" {
				open = append(open, k)
			}
		}
		return open
	}

	var waiting *window.Wait
	var before []string
	for _, at := range moments {
		open := unfinished(at)
		flying := withinStretches(stretches, at)
		if waiting != nil {
			switch {
			case !flying:
				waiting.End, waiting.EndedBy = at, "left_workflow"
			case len(open) == 0:
				waiting.End, waiting.EndedBy = at, window.EndedByBlockerDone
				if st := b.dispatchStateAt(iss, at); st != nil {
					for _, k := range before {
						if !slices.Contains(st.BlockedBy, k) {
							waiting.EndedBy = window.EndedByLinkRemoved
						}
					}
				}
			}
			if !waiting.End.IsZero() {
				iss.waits = append(iss.waits, *waiting)
				waiting = nil
			}
		}
		if waiting == nil && flying && len(open) > 0 {
			if v := iss.visitAt(at); v != nil && measuredPhase(v.phase) {
				waiting = &window.Wait{Kind: window.WaitLink, Start: at, On: open}
			}
		}
		before = open
	}
	if waiting != nil {
		iss.waits = append(iss.waits, *waiting)
	}
}

func (b *traceBuilder) childrenOf(parent string) []string {
	if b.children == nil {
		b.children = make(map[string][]string)
		for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
			for _, ev := range b.t.issues[key].dispatch {
				if ev.Issue != nil && ev.Issue.Parent != "" && ev.Issue.Parent != key &&
					!slices.Contains(b.children[ev.Issue.Parent], key) {
					b.children[ev.Issue.Parent] = append(b.children[ev.Issue.Parent], key)
				}
			}
		}
	}
	return b.children[parent]
}

func (b *traceBuilder) childrenAt(parent string, candidates []string, at time.Time) []string {
	var open []string
	for _, key := range candidates {
		child := b.t.issues[key]
		st := b.dispatchStateAt(child, at)
		if st == nil || st.Parent != parent {
			continue
		}
		if st.Status == "done" || st.Status == "icebox" {
			continue
		}
		// A child that a tree ran and left Legion's work (out of workflow) holds nothing.
		if child.entryAt(at) != nil && child.visitAt(at) == nil && OutOfWorkflow(st.Status) {
			continue
		}
		open = append(open, key)
	}
	return open
}

// childrenWaitEnds ends each of iss's children waits, which its line began. A wait whose children
// or whose tree's gate ended it begins again where the record's daemon held the issue for its
// children again with no line of it (childrenWaitAgain), and that wait is ended the same way.
func (b *traceBuilder) childrenWaitEnds(iss *issueTrace) {
	candidates := b.childrenOf(iss.key)
	var again []window.Wait
	for i := range iss.waits {
		if iss.waits[i].Kind != window.WaitChildren || iss.waits[i].EndedBy != "" {
			continue
		}
		since := iss.waits[i].Start
		b.childrenWaitEnd(iss, candidates, &iss.waits[i])
		for ended := iss.waits[i]; ; {
			next, begins := b.childrenWaitAgain(iss, candidates, ended, since)
			if !begins {
				break
			}
			b.childrenWaitEnd(iss, candidates, &next)
			again = append(again, next)
			ended = next
		}
	}
	iss.waits = append(iss.waits, again...)
}

// childrenWaitEnd ends w, a children wait of iss, at the first moment after it began that no open
// child is left (the last child closed, or moved out from under it), that its tree's design gate
// closed, that the issue left the workflow or that its phase moved on, or, failing all of those,
// at the start of the issue's next children wait. candidates is every issue ever shown under iss.
func (b *traceBuilder) childrenWaitEnd(iss *issueTrace, candidates []string, w *window.Wait) {
	w.On = b.childrenAt(iss.key, candidates, w.Start)
	type change struct {
		at  time.Time
		end string
	}
	var changes []change
	for _, key := range candidates {
		for _, ev := range b.t.issues[key].dispatch {
			if ev.Issue != nil && ev.At.After(w.Start) {
				changes = append(changes, change{at: ev.At})
			}
		}
	}
	v := iss.visitAt(w.Start)
	inAwaitChildren := v != nil && v.phase == PhaseAwaitingChildren
	if tree, ok := b.t.issues[treeOf(iss, w.Start)]; ok && !inAwaitChildren {
		for _, g := range tree.gates {
			if g.Kind == "closed" && g.At.After(w.Start) {
				changes = append(changes, change{at: g.At, end: window.EndedByGateClosed})
			}
		}
	}
	if exit, left := iss.visitExitAfter(w.Start); !exit.IsZero() {
		end := "moved_on"
		if left {
			end = "left_workflow"
		}
		changes = append(changes, change{at: exit, end: end})
	}
	if next := iss.nextWaitStart(w); !next.IsZero() {
		changes = append(changes, change{at: next, end: "moved_on"})
	}
	slices.SortStableFunc(changes, func(x, y change) int { return x.at.Compare(y.at) })
	for _, c := range changes {
		if c.end == "" {
			if len(b.childrenAt(iss.key, candidates, c.at)) > 0 {
				continue
			}
			c.end = "child_done"
			for _, k := range w.On {
				if st := b.dispatchStateAt(b.t.issues[k], c.at); st != nil && st.Parent != iss.key {
					c.end = "child_moved_out"
				}
			}
		}
		w.End, w.EndedBy = c.at, c.end
		return
	}
}

// childrenWaitAgain is the children wait of iss that begins after ended, a children wait its
// children or its tree's gate ended, and whether one does: at the first moment after ended's end
// that an open child stands under the issue again with its tree's gate open, while the issue
// stands in the visit it waited in and before its next children wait's line. The daemon judges the
// wait afresh at each pass but writes its line once for a generation of the tree, so a root whose
// last open child closed at a full cap, and that its architect files another child under before
// its own first phase can start, waits for that child again with no line; read from the line
// alone, it would stand waiting for a slot alone. The gate stands open where the line began it
// (since), the daemon judging only an issue of an open gate, and from then as the tree's gate
// facts leave it, read as gateReader reads them.
func (b *traceBuilder) childrenWaitAgain(iss *issueTrace, candidates []string, ended window.Wait, since time.Time) (window.Wait, bool) {
	if ended.EndedBy != "child_done" && ended.EndedBy != "child_moved_out" && ended.EndedBy != window.EndedByGateClosed {
		return window.Wait{}, false
	}
	until, _ := iss.visitExitAfter(ended.Start)
	if next := iss.nextWaitStart(&ended); !next.IsZero() && (until.IsZero() || next.Before(until)) {
		until = next
	}
	before := func(at time.Time) bool { return at.After(ended.End) && (until.IsZero() || at.Before(until)) }
	var gates []window.GateEvent
	if tree, ok := b.t.issues[treeOf(iss, ended.Start)]; ok {
		gates = tree.gates
	}
	var moments []time.Time
	for _, key := range candidates {
		for _, ev := range b.t.issues[key].dispatch {
			if ev.Issue != nil && before(ev.At) {
				moments = append(moments, ev.At)
			}
		}
	}
	for _, g := range gates {
		if before(g.At) {
			moments = append(moments, g.At)
		}
	}
	slices.SortFunc(moments, time.Time.Compare)
	moments = slices.CompactFunc(moments, time.Time.Equal)
	gate, read := gateReader{lines: b.t.gateLines}, 0
	for ; read < len(gates) && !gates[read].At.After(since); read++ {
		gate.apply(gates[read])
	}
	gate.open = true
	for _, at := range moments {
		for ; read < len(gates) && !gates[read].At.After(at); read++ {
			gate.apply(gates[read])
		}
		if gate.open && len(b.childrenAt(iss.key, candidates, at)) > 0 {
			return window.Wait{Kind: window.WaitChildren, Start: at}, true
		}
	}
	return window.Wait{}, false
}

// treeOf is the tree iss stood in at at: the tree its latest entry at or before it stood in then
// (window.Entry.TreeAt), or its own where it had entered none.
func treeOf(iss *issueTrace, at time.Time) string {
	if e := iss.entryAt(at); e != nil {
		return e.TreeAt(at)
	}
	return iss.key
}

// movedInto records that a daemon line names tree as the tree iss stands in at at: where its
// latest entry stood in another then, the entry keeps the tree it named and moves into tree
// from at (window.Entry.Trees), so that no work of the entry before at reads the tree it moved
// into. A line that names no tree, or an issue with no entry yet, records nothing.
func (iss *issueTrace) movedInto(tree string, at time.Time) {
	if e := iss.entry(); e != nil && tree != "" && e.TreeAt(at) != tree {
		e.Trees = append(e.Trees, window.TreeAt{At: at, Tree: tree})
	}
}

// gateReader is a design gate's openness as its facts leave it, read one fact at a time in time
// order. A registration leaves the gate open or closed as it was registered, and an opening or a
// closing line flips it, each naming the document and the version the gate stands at. The daemon
// writes such a line at every artifact event that flips a gate and at no other, so where the
// window holds those lines (traceResult.gateLines) a verdict moves nothing the lines do not.
// Where it holds none, a verdict moves the gate only where it is on the document and at the
// version the gate stands at: a verdict on another document of the issue, or on an older version,
// changes no gate state.
type gateReader struct {
	lines    bool
	open     bool
	artifact string
	version  int
}

// apply reads g into the gate, leaving it open or closed as the fact leaves it.
func (r *gateReader) apply(g window.GateEvent) {
	switch g.Kind {
	case "registered", "opened", "closed":
		r.open, r.artifact, r.version = g.Kind == "opened" || g.Kind == "registered" && g.Open, g.Artifact, g.Version
	case "approved", "changes_requested":
		if !r.lines && g.Artifact == r.artifact && g.Version == r.version {
			r.open = g.Kind == "approved"
		}
	}
}

func (b *traceBuilder) personWaitEnds(iss *issueTrace) {
	for i := range iss.waits {
		w := &iss.waits[i]
		if w.Kind != window.WaitPerson || w.EndedBy != "" {
			continue
		}
		for _, ev := range iss.dispatch {
			if ev.Seq <= w.SinceSeq || ev.At.Before(w.Start) {
				continue
			}
			person := ev.Actor.Kind == "user" && (ev.Ask != nil && ev.Type != "ask.opened" || ev.Verdict != nil)
			if person || (w.Version > 0 && ev.Type == "artifact.version") {
				w.End, w.EndedBy = ev.At, "answered"
				break
			}
		}
		if exit, left := iss.visitExitAfter(w.Start); !exit.IsZero() && (w.End.IsZero() || exit.Before(w.End)) {
			w.End, w.EndedBy = exit, "moved_on"
			if left {
				w.EndedBy = "left_workflow"
			}
		}
		if next := iss.nextWaitStart(w); !next.IsZero() && (w.End.IsZero() || next.Before(w.End)) {
			w.End, w.EndedBy = next, "moved_on"
		}
	}
}

// forWait marks each slot the record took back for a wait of its issue on another issue, which a
// rule gives back only where its waits say so. The pass line's reason says it where the line
// gives one: a link or a children wait, and the idle return of the releases that wrote one. Every
// other reason took the slot for something else and leaves the slot unmarked — a phase that keeps
// none past the review, work out of the workflow, a tree left lingering, or a tree whose own root
// is admitted again and gives back every slot of its generation before (root_readmitted). A slot
// an older line took back with no reason is read from the waits of the issue standing at its end.
func (b *traceBuilder) forWait(iss *issueTrace) {
	for i := range iss.slots {
		s := &iss.slots[i]
		if s.End.IsZero() || s.Inferred {
			continue
		}
		switch s.Reason {
		case "link_wait", "children_wait", "idle_return":
			s.ForWait = true
		case "":
			s.ForWait = slices.ContainsFunc(iss.waits, func(w window.Wait) bool {
				return (w.Kind == window.WaitLink || w.Kind == window.WaitChildren) && !w.Start.After(s.End) &&
					(w.End.IsZero() || w.End.After(s.End))
			})
		}
	}
}

func (b *traceBuilder) segments(iss *issueTrace) {
	for i := range iss.visits {
		v := &iss.visits[i]
		v.workerStart = b.workerStart(iss, v)
		if v.workerStart.IsZero() {
			continue
		}
		role := phaseRole(v.phase)
		v.workerless = workerPhase(v.phase) && v.workerStart.Equal(v.enter) && !iss.workerShownIn(v)
		seg := &window.WorkSegment{
			Phase:      string(v.phase),
			Role:       string(role),
			Start:      v.workerStart,
			EndedBy:    "open",
			Workerless: v.workerless,
		}
		switch {
		case v.merge != nil && !v.merge.at.Before(v.workerStart):
			seg.End, seg.EndedBy, seg.Outcome = v.merge.at, "held_merge", string(v.merge.trigger)
		case v.out != nil && v.out.trigger == TriggerSignOff && b.memberLeftAt(iss, v.out.at):
			seg.End, seg.EndedBy, seg.Outcome = v.out.at, "move", string(v.out.trigger)
			if end := lastTurnEnd(iss, v.workerStart, v.exit); !end.IsZero() && end.Before(v.out.at) {
				seg.End, seg.EndedBy = end, "held_sign_off"
			}
		case v.out != nil && !isPassMove(v.out.trigger):
			seg.End, seg.EndedBy, seg.Outcome = v.out.at, "move", string(v.out.trigger)
		case v.out != nil:
			seg.Outcome = string(v.out.trigger)
			for _, g := range iss.gates {
				if g.Kind == "registered" && !g.At.Before(v.workerStart) && !g.At.After(v.exit) {
					seg.End, seg.EndedBy = g.At, "registration"
				}
			}
			if seg.End.IsZero() {
				if end := lastTurnEnd(iss, v.workerStart, v.exit); !end.IsZero() {
					seg.End, seg.EndedBy = end, "turn"
				}
			}
			// A visit no registration and no turn of its worker ended inside, such as an
			// admitted visit the gate opened, ends at its exit: the record shows the issue
			// leaving the phase there, so the segment is none the window's end cut.
			if seg.End.IsZero() {
				seg.End, seg.EndedBy = v.out.at, "move"
			}
		case v.left:
			seg.End, seg.EndedBy = v.exit, "left"
		}
		v.segment = seg
	}
}

func (iss *issueTrace) workerShownIn(v *visit) bool {
	role := phaseRole(v.phase)
	inside := func(at time.Time) bool {
		return !at.Before(v.enter) && (v.exit.IsZero() || at.Before(v.exit))
	}
	return slices.ContainsFunc(iss.launches, func(l launch) bool { return l.role == role && inside(l.at) }) ||
		slices.ContainsFunc(iss.turns, func(t window.Turn) bool { return t.Role == string(role) && inside(t.Start) }) ||
		slices.ContainsFunc(iss.waits, func(w window.Wait) bool {
			return w.Kind == window.WaitHeld && w.Role == string(role) && inside(w.Start)
		})
}

func lastTurnEnd(iss *issueTrace, from, to time.Time) time.Time {
	var last time.Time
	for _, t := range iss.turns {
		if !t.Start.Before(from) && t.Start.Before(to) && !t.End.IsZero() && !t.End.After(to) && t.End.After(last) {
			last = t.End
		}
	}
	return last
}

func (b *traceBuilder) memberLeftAt(iss *issueTrace, at time.Time) bool {
	e := iss.entryAt(at)
	if e == nil {
		return false
	}
	for k, member := range b.t.issues {
		if k == iss.key || !slices.ContainsFunc(member.leaves, func(l window.Leave) bool { return l.At.Equal(at) }) {
			continue
		}
		if me := member.entryAt(at); me != nil && me.TreeAt(at) == e.TreeAt(at) {
			return true
		}
	}
	return false
}

func (b *traceBuilder) workerStart(iss *issueTrace, v *visit) time.Time {
	if iss.holdsSlotAt(v.enter) {
		return v.enter
	}
	for _, s := range iss.slots {
		if s.Start.After(v.enter) && (v.exit.IsZero() || s.Start.Before(v.exit)) {
			return s.Start
		}
	}
	if !b.t.ruleAt(v.enter).phaseKeepsSlot(v.phase) {
		return v.enter
	}
	role := phaseRole(v.phase)
	for _, t := range iss.turns {
		if t.Role == string(role) && !t.Start.Before(v.enter) && (v.exit.IsZero() || t.Start.Before(v.exit)) {
			return t.Start
		}
	}
	if v.phase == PhaseAccepting {
		return v.enter
	}
	return time.Time{}
}
