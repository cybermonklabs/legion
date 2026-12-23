package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type replacementRecord struct {
	Round   string      `json:"round,omitempty"`
	Reasons string      `json:"reasons,omitempty"`
	By      string      `json:"by,omitempty"`
	Claim   claim.Token `json:"claim,omitempty"`
	Why     string      `json:"why,omitempty"`
	Role    claim.Role  `json:"role,omitempty"`
	At      time.Time   `json:"at"`
	heldRead
}

type heldRead struct {
	Repository string            `json:"repository,omitempty"`
	Head       string            `json:"head,omitempty"`
	Changed    bool              `json:"changed,omitempty"`
	Commits    []string          `json:"commits,omitempty"`
	Count      int               `json:"count,omitempty"`
	Failed     string            `json:"failed,omitempty"`
	AllHeads   bool              `json:"allHeads,omitempty"`
	Confirmed  *heldConfirmation `json:"confirmed,omitempty"`
}

type heldConfirmation struct {
	ID          int64     `json:"id"`
	ConfirmedBy string    `json:"confirmedBy"`
	Source      string    `json:"source,omitempty"`
	ConfirmedAt time.Time `json:"confirmedAt"`
}

func heldConfirmationOf(confirmed store.PodReleaseConfirmation) heldConfirmation {
	return heldConfirmation{ID: confirmed.ID, ConfirmedBy: confirmed.ConfirmedBy, Source: confirmed.Source, ConfirmedAt: confirmed.ConfirmedAt}
}

func heldReadOf(work runtime.WorkspaceWork, err error, repo string, allHeads bool) heldRead {
	return heldRead{Head: work.Head, Changed: work.Changed, Commits: work.Commits, Count: work.Count, Failed: failedText(err), Repository: repo,
		AllHeads: allHeads}
}

func failedText(err error) string {
	if err == nil {
		return ""
	}
	return storetext.FarSideErrorEnds(err.Error())
}

func roundRecordOf(issue, pod string, read workspaceRead, reasons string) (store.PodReplacement, error) {
	held := heldReadOf(read.work, read.err, read.origin.StringOrEmpty(), read.allHeads)
	held.Confirmed = read.confirmed
	encoded, err := json.Marshal(replacementRecord{Round: read.round, Reasons: reasons, By: read.by.String(),
		Role: read.role, At: read.at.UTC(), heldRead: held})
	if err != nil {
		return store.PodReplacement{}, err
	}
	return store.PodReplacement{Operation: uuid.NewString(), Issue: issue, PodUID: pod, Act: runtime.PodAct(pod), Record: encoded}, nil
}

func launchRecordOf(taken runtime.TakenPod) (store.PodReplacement, error) {
	encoded, err := json.Marshal(replacementRecord{Claim: taken.Claim, Why: taken.Why, heldRead: heldReadOf(taken.Work, taken.Err, taken.Repository, false)})
	if err != nil {
		return store.PodReplacement{}, err
	}
	return store.PodReplacement{Operation: taken.Operation, Issue: taken.Issue, PodUID: taken.PodUID, Act: taken.Act, WithPod: taken.WithPod,
		Record: encoded}, nil
}

func (r heldRead) work(pod string) (runtime.WorkspaceWork, error) {
	work := runtime.WorkspaceWork{Head: r.Head, Changed: r.Changed, Commits: r.Commits, Count: r.Count, PodUID: pod}
	if r.Failed != "" {
		return work, errors.New(r.Failed)
	}
	return work, nil
}

func (r replacementRecord) read(pod string) workspaceRead {
	by := viaProcess
	switch r.By {
	case viaIssue.String():
		by = viaIssue
	case viaLaunch.String():
		by = viaLaunch
	}
	read := workspaceRead{round: r.Round, by: by, role: r.Role, pod: pod, at: r.At, allHeads: r.AllHeads, confirmed: r.Confirmed}
	if r.Repository != "" {
		read.origin, _ = ghrepo.Parse("the repository the record's round's pod was built from", r.Repository)
	}
	read.work, read.err = r.work(pod)
	return read
}

func (r replacementRecord) taken(recorded store.PodReplacement) runtime.TakenPod {
	taken := runtime.TakenPod{Operation: recorded.Operation, Claim: r.Claim, Issue: recorded.Issue, PodUID: recorded.PodUID, Why: r.Why,
		Act: recorded.Act, WithPod: recorded.WithPod}
	taken.Work, taken.Err = r.work(recorded.PodUID)
	return taken
}

type recordedRead struct {
	work       runtime.WorkspaceWork
	err        error
	repository string
	confirmed  *heldConfirmation
}

func (r recordedRead) weight() int {
	switch {
	case r.err != nil:
		return 1
	case r.work.HoldsWork():
		return 2
	}
	return 0
}

func tellingRecord(records []store.PodReplacement) (at int, read recordedRead) {
	at = -1
	for i, r := range records {
		var rec replacementRecord
		if json.Unmarshal(r.Record, &rec) != nil {
			continue
		}
		var decoded recordedRead
		decoded.work, decoded.err = rec.work(r.PodUID)
		decoded.repository, decoded.confirmed = rec.Repository, rec.Confirmed
		if decoded.weight() > 0 && decoded.weight() >= read.weight() {
			at, read = i, decoded
		}
	}
	return at, read
}

func movedRead(onto store.PodReplacement, both []store.PodReplacement) ([]byte, error) {
	at, _ := tellingRecord(both)
	if at < 0 || both[at].Operation == onto.Operation {
		return nil, nil
	}
	var to, from replacementRecord
	if json.Unmarshal(onto.Record, &to) != nil || json.Unmarshal(both[at].Record, &from) != nil {
		return nil, nil
	}
	to.heldRead = from.heldRead
	return json.Marshal(to)
}

func launchMessage(taken runtime.TakenPod) func(recordedRead) string {
	return func(read recordedRead) string {
		taken.Work, taken.Err, taken.Repository = read.work, read.err, read.repository
		return launchTakenMessage(taken)
	}
}

func (s *supervision) recordRoundReplacement(ctx context.Context, issue, round, pod, reasons string, read workspaceRead) (store.PodReplacement, error) {
	recorded, err := roundRecordOf(issue, pod, read, reasons)
	if err == nil {
		err = s.supervisor.store.RecordPodReplacement(ctx, s.plan.project, recorded, allHeadsClean(read))
	}
	switch {
	case err == nil:
		return recorded, nil
	case errors.Is(err, runtime.ErrPauseStopCovers):
		s.log.Info(replacementFencedLine, append([]any{"issue", issue, "round", round, "pod", pod, "replacer", read.by.String()}, read.attrs()...)...)
	case ctx.Err() == nil:
		s.log.Error("supervise: write the record of this update round's replacement; nothing is replaced, and the round stays open",
			"issue", issue, "round", round, "pod", pod, "replacer", read.by.String(), "error", err)
	}
	return store.PodReplacement{}, err
}

const replacementFencedLine = "supervise: a project's pause stopped a role in the pod of this update round after the round's last reading of the stops, and the record of the replacement read the stop; the replacement was decided over no clean read of every head of the pod's disk, so nothing is replaced and the round stays open"

const launchRecordFencedReason = "the record of the replacement read a stop of a project's pause that covers the pod, committed after the launch's last reading of the stops, over no clean read of every head of the pod's disk"

func allHeadsClean(read workspaceRead) bool {
	return read.allHeads && read.clean()
}

func (s *supervision) recordedDue(recorded store.PodReplacement, asked *bool, due func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		*asked = true
		err := due(ctx)
		if err != nil {
			s.forgetReplacement(ctx, recorded)
		}
		return err
	}
}

func (s *supervision) forgetReplacement(ctx context.Context, recorded store.PodReplacement) {
	if err := s.supervisor.store.ForgetPodReplacement(ctx, s.plan.project, recorded.Issue, recorded.Operation); err != nil && ctx.Err() == nil {
		s.log.Error("supervise: forget the record of a replacement that took nothing; it stands, and a later sweep reads whether its act was made",
			"issue", recorded.Issue, "pod", recorded.PodUID, "operation", recorded.Operation, "error", err)
	}
}

func (s *supervision) finishReplacement(ctx context.Context, operation, issue, pod string, yield bool, message func(recordedRead) string,
	attrs ...any) (store.PodReplacementFinish, error) {
	attrs = append([]any{"issue", issue, "pod", pod, "operation", operation}, attrs...)
	noticed := false
	notice := func(took []store.PodReplacement) (*store.IdleReleaseRow, error) {
		at, read := tellingRecord(took)
		if at < 0 {
			return nil, nil
		}
		row, err := record.NewOutboxRow(issue, record.Notice{Kind: record.WorkspaceTakenNotice, Role: claim.RoleArchitect, Reason: message(read)}, s.plan.clock.Now())
		if err != nil {
			return nil, fmt.Errorf("encode the issue's architect's notice of what the replacement took: %w", err)
		}
		noticed = true
		return &store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload}, nil
	}
	var yielded func(onto store.PodReplacement, both []store.PodReplacement) ([]byte, error)
	if yield {
		yielded = movedRead
	}
	finish, err := s.supervisor.store.FinishPodReplacement(ctx, s.plan.project, issue, operation, yielded, notice, workflow.ReleasedWakeTask)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			s.log.Error("supervise: finish the record of a replacement of the issue's pod, and tell its architect what the replacement took; the record stands, and a later sweep finishes it",
				append(attrs, "error", err)...)
		}
		return finish, err
	case !finish.Found:
		s.log.Info("supervise: the record of this replacement of the issue's pod is finished already, with the record of another act it took or by another finish of it; nothing is queued for it",
			attrs...)
	case finish.Yielded:
		s.log.Info("supervise: the record of this replacement of the issue's pod yields to the record of a launch's act that took the pod with its Sandbox's volume; nothing is queued for it, its read moves onto that record where it is the read that tells of the two, and it goes, so the launch's finish tells the architect from the read that tells most of the records it takes",
			attrs...)
	case !noticed:
	case !finish.Told:
		s.log.Info("supervise: the issue's architect is not told what a replacement of its pod took: its issue is another project's, whose rows this daemon writes none of",
			attrs...)
	default:
		s.log.Info("supervise: the issue's architect is told what a replacement of its pod took", attrs...)
	}
	return finish, nil
}

func (s *supervision) recordLaunchTakes(ctx context.Context, taken runtime.TakenPod) error {
	if !taken.Tells() {
		return nil
	}
	recorded, err := launchRecordOf(taken)
	if err != nil {
		return fmt.Errorf("encode the record of the replacement of %s's pod %s: %w", taken.Issue, taken.PodUID, err)
	}
	return s.supervisor.store.RecordPodReplacement(ctx, s.plan.project, recorded, false)
}

func (s *supervision) tellLaunchTook(ctx context.Context, taken runtime.TakenPod) {
	attrs := []any{"claim", taken.Claim, "why", taken.Why}
	if !taken.Tells() {
		s.log.Info("supervise: a launch replaced its issue's pod, and the read of the workspace before it found nothing that no branch or tag on origin holds",
			append([]any{"issue", taken.Issue, "pod", taken.PodUID}, attrs...)...)
		return
	}
	finish, err := s.finishReplacement(ctx, taken.Operation, taken.Issue, taken.PodUID, false, launchMessage(taken), attrs...)
	if err != nil {
		return
	}
	s.endTakenRounds(ctx, taken.Issue, finish.Took)
}

func (s *supervision) endTakenRounds(ctx context.Context, issue string, took []store.PodReplacement) {
	var group []supervise.Claim
	read := false
	for _, r := range took {
		var rec replacementRecord
		if json.Unmarshal(r.Record, &rec) != nil || rec.Round == "" {
			continue
		}
		if !read {
			group, read = s.machinesGroup(issue), true
		}
		s.endTakenRound(ctx, group, r, rec)
	}
}

func (s *supervision) endRecordedRound(ctx context.Context, group []supervise.Claim, r store.PodReplacement, rec replacementRecord) (store.PodReplacementFinish, error) {
	earlierWork := s.roundPodHoldsEarlierWork(ctx, r.Issue, rec.Round)
	lost := lostClaims(group, rec.Round, earlierWork)
	return s.roundReplaced(ctx, r.Issue, rec.Round, r.PodUID, rec.Reasons, roundEnd{}, lost, lost, rec.read(r.PodUID), group, earlierWork, r, false)
}

func (s *supervision) endTakenRound(ctx context.Context, group []supervise.Claim, r store.PodReplacement, rec replacementRecord) {
	attrs := []any{"issue", r.Issue, "pod", r.PodUID, "operation", r.Operation, "round", rec.Round}
	if s.roundOver(r.Issue, group, rec.Round) {
		s.log.Info("supervise: the finish of a launch's act took this record of a replacement of the issue's pod, whose update round is over already", attrs...)
		return
	}
	earlierWork := s.roundPodHoldsEarlierWork(ctx, r.Issue, rec.Round)
	s.log.Info("supervise: the finish of a launch's act took this record of the update round's replacement of the issue's pod with it; the round ends as that act, with no notice of its own",
		append(attrs, "unansweredMembers", namesOf(lostClaims(group, rec.Round, earlierWork)))...)
	s.endPodUpdates(r.Issue, group, rec.Round)
}

type standingRecord struct {
	store.PodReplacement
	rec replacementRecord
}

func (r standingRecord) takes(pod string) bool {
	return slices.Contains(r.Targets(), runtime.PodAct(pod))
}

type standingRecords struct {
	issue    string
	records  []standingRecord
	claims   []supervise.Claim
	roundPod string
	decided  map[actKey]targetDecided
}

type actReading int

const (
	unread actReading = iota
	readActs
)

type handOn struct {
	records  []standingRecord
	decided  map[actKey]targetDecided
	roundPod bool
}

type standingWalk struct {
	held      map[string]bool
	finishing map[string]standingRecords
	marked    map[string]bool
}

func (s *supervision) standingReplacements(ctx context.Context, claims []supervise.Claim) (standingWalk, error) {
	// Take this snapshot before reading records. An operation can finish and post its end beside
	// this pass; an issue active at this read stays excluded for the whole pass, even if its
	// goroutine has returned by the time the pass reaches its record.
	active, marked := s.podOperationMarks()
	standing, err := s.supervisor.store.PodReplacements(ctx, s.plan.project)
	if err != nil {
		return standingWalk{}, err
	}
	walk := standingWalk{held: maps.Clone(active), finishing: map[string]standingRecords{}, marked: marked}
	for _, f := range s.issueStanding(standing, claims) {
		if active[f.issue] {
			continue
		}
		h, holds := s.decideStanding(ctx, f, unread)
		if marked[f.issue] || len(h.records) == 0 {
			if holds {
				walk.held[f.issue] = true
			}
			continue
		}
		f.records, f.decided = h.records, h.decided
		walk.finishing[f.issue] = f
		if holds || h.roundPod || f.roundPod == "" {
			walk.held[f.issue] = true
		}
	}
	return walk, nil
}

func (s *supervision) issueStanding(standing []store.PodReplacement, claims []supervise.Claim) []standingRecords {
	var issues []standingRecords
	at := map[string]int{}
	for _, r := range sweepOrder(standing) {
		var rec replacementRecord
		if err := json.Unmarshal(r.Record, &rec); err != nil {
			s.log.Error("supervise: the record of a replacement of an issue's pod is one this daemon cannot read; it stands",
				"issue", r.Issue, "pod", r.PodUID, "operation", r.Operation, "error", err)
			continue
		}
		i, ok := at[r.Issue]
		if !ok {
			i, at[r.Issue] = len(issues), len(issues)
			group := claimsOf(claims, r.Issue)
			issues = append(issues, standingRecords{issue: r.Issue, claims: group, roundPod: s.openRoundPod(r.Issue, group), decided: map[actKey]targetDecided{}})
		}
		issues[i].records = append(issues[i].records, standingRecord{PodReplacement: r, rec: rec})
	}
	for _, f := range issues {
		if f.roundPod != "" {
			slices.SortStableFunc(f.records, func(a, b standingRecord) int {
				switch {
				case a.takes(f.roundPod) == b.takes(f.roundPod):
					return 0
				case a.takes(f.roundPod):
					return -1
				}
				return 1
			})
		}
	}
	return issues
}

func (s *supervision) openRoundPod(issue string, group []supervise.Claim) string {
	round := openPodRound(group)
	if round == "" || s.roundOver(issue, group, round) {
		return ""
	}
	return strings.TrimPrefix(round, supervise.PodRoundPrefix)
}

func (s *supervision) decideStanding(ctx context.Context, f standingRecords, reading actReading) (handOn, bool) {
	holds := false
	var h handOn
	went := map[string]bool{}
	// read is each act this finish has read.
	read := map[runtime.RecordedAct]bool{}
	for i, r := range f.records {
		if ctx.Err() != nil {
			return handOn{}, true
		}
		attrs := []any{"issue", r.Issue, "pod", r.PodUID, "operation", r.Operation, "round", r.rec.Round}
		if went[r.Operation] {
			s.log.Info("supervise: the finish of a record decided at this sweep took this record of a replacement of the issue's pod with it", attrs...)
			continue
		}
		keys := targetKeys(r.PodReplacement)
		if was, ok := decidedOf(f.decided, keys); ok {
			switch {
			case was.walk:
				s.log.Info("supervise: the walk ends the round of a record of the same target decided at this sweep as a launch's replacement; this record of a replacement of the issue's pod is the walk's too", attrs...)
				continue
			case !was.finished:
				s.log.Info("supervise: a record of the same target decided at this sweep stands; this record of a replacement of the issue's pod stands with it", attrs...)
				holds = holds || s.holdsRound(f, r)
				continue
			}
		}
		if r.rec.Round != "" && r.rec.By == viaLaunch.String() {
			if _, replaced := s.launchReplaced(r.Issue, r.rec.Round); replaced {
				decide(f.decided, keys, targetDecided{walk: true})
				continue
			}
		}
		roundPod := f.roundPod != "" && r.takes(f.roundPod)
		spent := f.roundPod != "" && (read[r.Act] || !roundPod && len(read) > 0)
		if reading == unread || spent {
			if reading == unread {
				if h.records == nil {
					h.records, h.decided = f.records[i:], maps.Clone(f.decided)
				}
				h.roundPod = h.roundPod || roundPod
			} else {
				s.log.Info("supervise: this finish has read the acts it may read before the issue's update round is decided; this record of a replacement of the issue's pod stands for a later walk", attrs...)
			}
			decide(f.decided, keys, targetDecided{})
			holds = holds || s.holdsRound(f, r)
			continue
		}
		read[r.Act] = true
		ofRound := s.holdsRound(f, r)
		if s.finishRecord(ctx, f, r, keys, went, attrs) {
			holds = holds || ofRound
		}
	}
	return h, holds
}

// finishRecord is decideStanding's read of r's act, and what that read decides of r and of each
// record its finish takes: it answers whether r stands after it.
func (s *supervision) finishRecord(ctx context.Context, f standingRecords, r standingRecord, keys []actKey, went map[string]bool, attrs []any) bool {
	state, err := s.readAct(ctx, r.PodReplacement)
	switch {
	case errors.Is(err, runtime.ErrTurnBusy):
		s.log.Info("supervise: an act on the issue's pod holds its launch turn; the record of a replacement of the pod stands for a later sweep", attrs...)
	case err != nil:
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether a recorded replacement took the issue's pod, or forget the record of one that took nothing; its record stands",
				append(attrs, "error", err)...)
		}
	case state == runtime.ActUncertain:
		s.log.Info("supervise: the runtime cannot say whether a recorded replacement took the issue's pod; its record stands", attrs...)
	case state == runtime.ActNotMade:
		s.log.Info("supervise: a recorded replacement of the issue's pod took nothing: its target is still in use, the pod running as the issue's own or the Sandbox of the volume running a pod on it; its record is forgotten", attrs...)
		return false
	case r.rec.Round == "":
		taken := r.rec.taken(r.PodReplacement)
		finish, err := s.finishReplacement(ctx, r.Operation, r.Issue, r.PodUID, false, launchMessage(taken), "claim", taken.Claim, "why", taken.Why)
		finished := err == nil && finish.Found
		decideFinish(f.decided, went, keys, targetDecided{finished: finished}, finish)
		s.endTakenRounds(ctx, r.Issue, finish.Took)
		return !finished
	default:
		s.log.Info("supervise: a recorded replacement of the issue's pod took it: its call did not answer so, its daemon stopped, or the store refused the architect's workspace-taken notice; its round, where it is not over, ends as that replacement, from the read made before it",
			attrs...)
		finish, err := s.endRecordedRound(ctx, s.noticeGroup(f.claims), r.PodReplacement, r.rec)
		finished := err == nil && finish.Found
		decideFinish(f.decided, went, keys, targetDecided{finished: finished}, finish)
		return !finished
	}
	decide(f.decided, keys, targetDecided{})
	return true
}

// holdsRound is decideStanding's rule for r, a record that stands or stands unread and is not the
// walk's: whether it records a round of its issue that is not over over the walk's claims.
func (s *supervision) holdsRound(f standingRecords, r standingRecord) bool {
	return r.rec.Round != "" && !s.roundOver(f.issue, f.claims, r.rec.Round)
}

// finishStanding finishes one issue's standing records, reading each act (decideStanding), on a
// goroutine of its own that the walk registered active, so no walk decides the issue and the
// controller's request opens no round over its pod until it returns: a round there must neither
// read a pod its replacement took again, nor keep it, nor end as a pod that went without its
// round (GPT-6.1 Sol's point 1 at 0259f8af). Each finish logs how long it took, which is how long
// the issue stayed out of the walk's decisions and the controller's requests.
//
// It answers whether a record it leaves standing holds the issue's round (decideStanding's rule),
// from what it did to each record and with no new read of the store. Where none holds, the walk
// decides the issue at once (endPodOperation), as it did when it finished the records itself
// before deciding its issues, so a round whose failed call took nothing is tried again, and told
// to the controller past its bound, at the walk after the finish and not a sweep later, and a
// record of no round that the runtime cannot read keeps no round of the issue from opening or
// being decided.
func (s *supervision) finishStanding(ctx context.Context, f standingRecords) bool {
	started := time.Now().UTC()
	defer func() {
		completed := time.Now().UTC()
		s.log.Info("supervise: pod update standing records finish completed", "issue", f.issue, "records", len(f.records),
			"startedAt", started, "completedAt", completed, "seconds", completed.Sub(started).Seconds())
	}()
	_, holds := s.decideStanding(ctx, f, readActs)
	return holds
}

func sweepOrder(standing []store.PodReplacement) []store.PodReplacement {
	order := slices.Clone(standing)
	slices.Reverse(order)
	slices.SortStableFunc(order, func(a, b store.PodReplacement) int {
		switch {
		case a.WithPod == b.WithPod:
			return 0
		case a.WithPod:
			return -1
		}
		return 1
	})
	return order
}

type actKey struct {
	issue string
	act   runtime.RecordedAct
}

type targetDecided struct {
	finished bool
	walk     bool
}

func targetKeys(r store.PodReplacement) []actKey {
	targets := r.Targets()
	keys := make([]actKey, len(targets))
	for i, act := range targets {
		keys[i] = actKey{issue: r.Issue, act: act}
	}
	return keys
}

func decidedOf(decided map[actKey]targetDecided, keys []actKey) (targetDecided, bool) {
	for _, key := range keys {
		if was, ok := decided[key]; ok {
			return was, true
		}
	}
	return targetDecided{}, false
}

func decide(decided map[actKey]targetDecided, keys []actKey, was targetDecided) {
	for _, key := range keys {
		if _, ok := decided[key]; !ok {
			decided[key] = was
		}
	}
}

func decideFinish(decided map[actKey]targetDecided, went map[string]bool, keys []actKey, was targetDecided, finish store.PodReplacementFinish) {
	decide(decided, keys, was)
	for _, r := range finish.Took {
		went[r.Operation] = true
	}
}

func (s *supervision) readAct(ctx context.Context, r store.PodReplacement) (runtime.ActState, error) {
	reader, ok := s.runtime.(runtime.ActReader)
	if !ok {
		return runtime.ActUncertain, nil
	}
	state := runtime.ActUncertain
	err := reader.ReadAct(ctx, r.Issue, r.Act, func(ctx context.Context, read runtime.ActState) error {
		state = read
		if read != runtime.ActNotMade {
			return nil
		}
		if err := s.releaseRoundMembers(ctx, r.Issue, r.Operation); err != nil {
			return err
		}
		return s.supervisor.store.ForgetPodReplacement(ctx, s.plan.project, r.Issue, r.Operation)
	})
	return state, err
}
