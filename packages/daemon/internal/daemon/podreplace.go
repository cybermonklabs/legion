package daemon

// podreplace.go is the record of each replacement of an issue pod that may take a disk (R7 of
// #5285; GPT-6.1 Sol's points 1 and 2 on #5285 at 0259f8af, which the spec's
// architect ruled fixes inside R7). The daemon writes the record before the runtime acts, under an
// identity of the act's own and never the pod's, with what the act takes and its target (store's
// pod_replacements; Sol's points 3 and 4 at fa9deb04): an update round's replacement before the
// call whose last word the runtime asks under the pod's launch turn (recordRoundReplacement,
// recordedDue), one a launch makes as the round's own as the launch's reading of the round answers
// it (roundPodEndsAtLaunch), and a launch's own replacement before its suspension
// (recordLaunchTakes, runtime.LaunchTakes). The record holds the read of the
// workspace made before the act. The record's write reads the stops of the project's
// pauses in its own transaction (store.PauseStopFence): a stop that
// covers the act's pod and committed after the daemon's last reading of the stops refuses the
// record over any read but the clean read of every head of the pod's disk, and the act is not
// made (recordRoundReplacement, recordLaunchTakes). Once the act is made the record goes, in the
// transaction that queues the issue's architect's workspace-taken notice where the read found
// work or failed (finishReplacement), so the notice is queued exactly once whatever fails or
// stops between, and the finish takes every record of a target the act took with it
// (store.PodReplacement.Targets), so one act is told once. A record still standing at a sweep is
// one whose call failed, whose daemon stopped, or whose notice the store refused: the sweep has
// the runtime read whether the act was made, under the pod's launch turn and from the cluster's API
// (runtime.ActReader), and finishes a replacement whose suspension landed from the read made
// before it, never from a new read, and never as a keep, or forgets one whose target is still in
// use: a pod that still runs as the issue's own, or a Sandbox of the volume that runs a live pod on
// it (finishStanding).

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

// replacementRecord is the daemon's encoding of a replacement's record (store.PodReplacement's
// Record): a round's (Round set: its recorded reasons, who made the replacement, the repository the
// round's pod was built from, and the read before it) or a launch's own (Claim set: the launching
// claim and why it replaced the pod, and the read through the pod's launcher). The read is
// heldRead's, whose fields the encoding carries beside the record's own. Its repository follows
// the selected read through a yield or a restart, not the act that ends up telling it.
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

// heldRead is the stored form of the read of the issue's workspace a record holds: the fields its
// JSON carries, what the read found, or Failed, the error it failed with as the store keeps a far
// side's error (storetext.FarSideErrorEnds), and AllHeads, whether the read was the launcher's read
// of every head of the disk, so a finish after a daemon restart names the read's scope.
// A record written before the daemon kept the scope carries none and reads as the ordinary read.
// work decodes it, for a pod, into the work and the error it holds. Confirmed is the person's
// confirmation a round's replacement went on by where the read found no path of the pod that can
// read the workspace (workspaceRead.confirmed), nil for every other read. An older release decodes
// the record leniently (json.Unmarshal), so it reads such a record as the failed read it holds.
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

// heldConfirmation is a person's confirmation that the workspace of a pod no path can read may go
// (store.PodReleaseConfirmation), as a round's replacement that went on by it keeps it: its record
// on the store (ID), the person (ConfirmedBy), the reference to that person's word (Source) and
// when the daemon took it (ConfirmedAt), which the architect's workspace-taken notice names
// (workspaceTakenMessage).
type heldConfirmation struct {
	ID          int64     `json:"id"`
	ConfirmedBy string    `json:"confirmedBy"`
	Source      string    `json:"source,omitempty"`
	ConfirmedAt time.Time `json:"confirmedAt"`
}

// heldConfirmationOf is confirmed as a round's replacement keeps it, and as the line of an act it
// authorized names it (confirmationAttrs).
func heldConfirmationOf(confirmed store.PodReleaseConfirmation) heldConfirmation {
	return heldConfirmation{ID: confirmed.ID, ConfirmedBy: confirmed.ConfirmedBy, Source: confirmed.Source, ConfirmedAt: confirmed.ConfirmedAt}
}

// heldReadOf keeps the work, the error, the repository the read concerns and its scope together.
func heldReadOf(work runtime.WorkspaceWork, err error, repo string, allHeads bool) heldRead {
	return heldRead{Head: work.Head, Changed: work.Changed, Commits: work.Commits, Count: work.Count, Failed: failedText(err), Repository: repo,
		AllHeads: allHeads}
}

// failedText is the error of a read as the record keeps it, "" for a read that was made.
func failedText(err error) string {
	if err == nil {
		return ""
	}
	return storetext.FarSideErrorEnds(err.Error())
}

// roundRecordOf is the record of round's replacement of issue's pod made over read, the round
// recording reasons, under an operation identity of its own (GPT-6.1 Sol's point 3 on #5285 at
// fa9deb04): each replacement a round asks for is an act of its own, whatever pod it names. A
// round's replacement is the suspension of the issue's Sandbox over the pod, so it takes the pod,
// and the pod's uid is its target (GPT-6.1 Sol's point 4).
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

// launchRecordOf is the record of a launch's own replacement, as the runtime hands it, under the
// operation identity the runtime gave it, with what the act takes, its target, and whether it takes
// the live pod of its Sandbox with the volume (store.PodReplacement.WithPod, which the row holds).
// It records no scope of the read (heldRead.AllHeads false): runtime.TakenPod carries none, though
// the launch hands it the read of every head where a stop covers the pod and the ordinary read
// otherwise (internal/runtime/sandbox's launchTaken), and no finish of a launch's record names a
// scope (taken, launchTakenMessage).
func launchRecordOf(taken runtime.TakenPod) (store.PodReplacement, error) {
	encoded, err := json.Marshal(replacementRecord{Claim: taken.Claim, Why: taken.Why, heldRead: heldReadOf(taken.Work, taken.Err, taken.Repository, false)})
	if err != nil {
		return store.PodReplacement{}, err
	}
	return store.PodReplacement{Operation: taken.Operation, Issue: taken.Issue, PodUID: taken.PodUID, Act: taken.Act, WithPod: taken.WithPod,
		Record: encoded}, nil
}

// work is the read r holds, of pod.
func (r heldRead) work(pod string) (runtime.WorkspaceWork, error) {
	work := runtime.WorkspaceWork{Head: r.Head, Changed: r.Changed, Commits: r.Commits, Count: r.Count, PodUID: pod}
	if r.Failed != "" {
		return work, errors.New(r.Failed)
	}
	return work, nil
}

// read is a round's record as the read it holds (workspaceRead), of pod, with the repository the
// round's pod was built from as its origin and the read's scope as the record holds it, the
// ordinary read for a record that holds none. A repository that does not parse is none, as a pod
// that names none (repositoryDrift): this daemon writes only names that parse.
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

// taken is a launch's record, recorded, as the runtime handed it (runtime.TakenPod).
func (r replacementRecord) taken(recorded store.PodReplacement) runtime.TakenPod {
	taken := runtime.TakenPod{Operation: recorded.Operation, Claim: r.Claim, Issue: recorded.Issue, PodUID: recorded.PodUID, Why: r.Why,
		Act: recorded.Act, WithPod: recorded.WithPod}
	taken.Work, taken.Err = r.work(recorded.PodUID)
	return taken
}

// recordedRead is a record's read decoded from its stored form (heldRead.work): the work it found,
// or the error it failed with, as a notice is weighed (weight) and told, with the person's
// confirmation a round's replacement went on by over it (heldRead.Confirmed).
type recordedRead struct {
	work       runtime.WorkspaceWork
	err        error
	repository string
	confirmed  *heldConfirmation
}

// weight is how much the read tells the issue's architect: 2 for a read that found work that no
// branch or tag on origin holds, 1 for a read that failed, and 0 for a read that found nothing.
func (r recordedRead) weight() int {
	switch {
	case r.err != nil:
		return 1
	case r.work.HoldsWork():
		return 2
	}
	return 0
}

// tellingRecord is the record whose read the notice of one act tells, of records (oldest first, as
// the store holds them: the records an act's finish took, store.PodReplacementFinish.Took, or the
// two records of a yield): at is its place in records, -1 where none tells, and read is its read. A
// read that found work that no branch or tag on origin holds tells over one that failed, and a read
// that failed over one that found nothing, and of reads that weigh the same the one of the newest
// record tells (the Legion reviewer's item 2 on #5285 at 69e00593). One act can stand under the
// records of acts made over reads of their own, and the newest record is not always the last read
// before the take: a replacement by issue reads outside the pod's launch turn and records before it
// waits for that turn, so its record can be newer than a launch's whose read named commits. So the
// tie between two reads of one weight goes by when each record was written, not by when each read
// was made, and of two reads that both found work it can tell the one that names fewer commits (the
// Legion reviewer's Minor on #5285 at 4b123279). No record tells where every read found nothing:
// the act owes nobody a notice. A record this daemon cannot read tells nothing.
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

// movedRead is the record onto, a launch's record of the act that took the pod a round's call
// found taken, once the call's own record yields to it (store.Store.FinishPodReplacement). both is
// the two records, oldest first, as the store holds them. The two are of one act, so the one record
// left holds the read the act's notice would tell of the two, by the rule every such notice is told
// by (tellingRecord): onto holds the yielding record's read in place of its own where that record
// tells, and answers nil, onto as it is, where onto tells or neither does. So of these two records
// the launch's finish tells the same read whichever commits first, the yield or that finish. The
// yield weighs these two alone, and the launch's later finish every record it takes: with a third
// record of the same act, a tie between reads of one weight can go to another of the tied reads
// than it would had that finish come first, so another read's commits are named. The read told has
// the highest weight either way, so a read that found work is never passed over for one that failed
// or found nothing. Where the launch's act is not made, its record is forgotten and nothing is told
// (the Legion reviewer's Medium 1 on #5285 at 18d81dad, and its findings on podreplace.go:191 at
// aae2c628 and :200 at 75afee8b). A record this daemon cannot read moves nothing, as it tells
// nothing.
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

// launchMessage is the notice of a launch's own replacement, taken (launchTakenMessage), over the
// read the notice tells (tellingRecord) in place of the launch's own.
func launchMessage(taken runtime.TakenPod) func(recordedRead) string {
	return func(read recordedRead) string {
		taken.Work, taken.Err, taken.Repository = read.work, read.err, read.repository
		return launchTakenMessage(taken)
	}
}

// recordRoundReplacement writes the record of round's replacement of issue's pod, made over read,
// the round recording reasons (roundRecordOf), before the runtime is asked to act: through a
// process (replacePodForRound) or by issue (replaceIssuePodForRound) before the call, and at a
// launch (roundPodEndsAtLaunch) before the answer that has the launch suspend the pod. The record
// is written before the last word, so the last word is the last decision before the suspension
// (GPT-6.1 Sol's point 1 on #5285 at fa9deb04), and a pod the runtime finds gone at the call is a
// replacement whose record stands, and whose notice goes out (the Legion reviewer's minor point
// 3). A record that cannot be encoded or written is logged, and nothing is replaced: a reading
// nobody recorded may not delete a disk. It answers the record, and the error where none is
// written.
//
// The write reads the stops of the project's pauses in its own transaction, fenced on the pod and
// on whether read is the clean read of every head of its disk (allHeadsClean): a stop that covers
// the pod and committed after the round's last reading of the stops, the reading after its
// workspace read, refuses the record over any other read (runtime.ErrPauseStopCovers). That is
// no failure of the store's: it is logged as a keep for now (replacementFencedLine), nothing is
// replaced, and the round stays open for the next sweep, whose reading of the stops finds the stop
// and reads every head of the pod's disk (roundClock.needsAllHeads).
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

// replacementFencedLine is the line the daemon writes where the record of an update round's
// replacement read a stop of a project's pause that covers the round's pod (recordRoundReplacement,
// runtime.ErrPauseStopCovers), with the issue, the round, the pod, who would have replaced it and
// the read the replacement was decided over.
const replacementFencedLine = "supervise: a project's pause stopped a role in the pod of this update round after the round's last reading of the stops, and the record of the replacement read the stop; the replacement was decided over no clean read of every head of the pod's disk, so nothing is replaced and the round stays open"

// launchRecordFencedReason is why a launch into an update round's pod keeps the pod where the
// record of the round's replacement read a stop of a project's pause that covers it
// (roundPodEndsAtLaunch, runtime.ErrPauseStopCovers).
const launchRecordFencedReason = "the record of the replacement read a stop of a project's pause that covers the pod, committed after the launch's last reading of the stops, over no clean read of every head of the pod's disk"

// allHeadsClean is whether read, the read a round's replacement is decided over, is the launcher's
// read of every head of the pod's disk that found nothing origin lacks: the one read over which a
// stop lets the pod go (allHeadsRefusal), so the record of the replacement reads no stop over it
// (store.Store.RecordPodReplacement).
func allHeadsClean(read workspaceRead) bool {
	return read.allHeads && read.clean()
}

// recordedDue is due, a replacement's last word, for the replacement whose record, recorded, the
// caller wrote before it called the runtime (recordRoundReplacement). The runtime asks it under the
// pod's launch turn, one statement before the suspension, and asked records that it did: a call
// that answers nil having asked no last word found the pod taken already, and took nothing
// (replaceForRound). A last word that refuses takes the record away again (forgetReplacement): the
// replacement takes nothing, and the next sweep decides the round afresh.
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

// forgetReplacement takes away the record recorded of a replacement the runtime did not make
// (store.Store.ForgetPodReplacement): its last word refused it, or the call found the round's pod
// replaced by a launch as the round's own replacement, whose record the walk finishes. A store
// that refuses leaves it for a later sweep, which reads the act (finishStanding).
func (s *supervision) forgetReplacement(ctx context.Context, recorded store.PodReplacement) {
	if err := s.supervisor.store.ForgetPodReplacement(ctx, s.plan.project, recorded.Issue, recorded.Operation); err != nil && ctx.Err() == nil {
		s.log.Error("supervise: forget the record of a replacement that took nothing; it stands, and a later sweep reads whether its act was made",
			"issue", recorded.Issue, "pod", recorded.PodUID, "operation", recorded.Operation, "error", err)
	}
}

// finishReplacement finishes the record of operation, a replacement of issue's pod pod, now the
// act is made: it deletes the record, with every record of an act the act took with it (what each
// record's act takes, store.PodReplacement.Targets), and, in the same transaction, queues the
// issue's architect's workspace-taken notice where the read it tells found work or failed
// (store.Store.FinishPodReplacement). The notice is message, the caller's words of the act, over
// the read of every record the finish took that tells most (tellingRecord), so one act is told from
// the one read that says most of what it took, whichever of its records the caller finishes. yield
// is a round's call that took nothing, which yields to the record of a launch's act that took the
// pod with its Sandbox's volume: in the same transaction this record's read moves onto that record
// where it is the read that tells (movedRead), and this record goes, with nothing queued, so that
// record alone tells the architect once its act is confirmed, and is forgotten alone where its act
// is not made (roundReplaced; the Legion reviewer's Medium 1 on #5285 at 4b123279 and at 18d81dad).
// Where the act took a pod a project's pause held, the finish ends that hold and, in the same
// transaction, tells each wake of the issue still coming back in a release's words
// (workflow.ReleasedWakeTask): a wake taken while the hold stood was told that the pause kept its
// pod, which the act made false. It answers
// what the finish did, and the store's error where it refused, which it logs: the records then stand
// for a later sweep (finishStanding). A record that the finish of another act took, or another
// finish of the same act, is finished already: the finish answers it not found
// (store.PodReplacementFinish.Found) and no error, nothing is queued for it here (the Legion
// reviewer's Important 1 on #5285 at 7da847c0), and the finish that took it ended its round
// (endTakenRound). attrs name the replacement on its lines.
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

// recordLaunchTakes is the daemon's runtime.LaunchTakes: the record of a launch's own replacement
// of an issue pod, under the operation identity the runtime gave it, written before the
// replacement takes anything, where the read before it found work that origin does not hold or
// could not be made (runtime.TakenPod.Tells). A replacement over a read that found nothing owes
// nobody a notice, and is not recorded. An error fails the launch.
//
// The write reads the stops of the project's pauses in its own transaction, fenced on the pod the
// replacement takes (store.PauseStopFence): a record is written only over a read that found work
// or failed, never the clean read of every head, so a stop that covers the pod refuses it. Such a
// stop committed after the launch's last reading of the stops (runtime.PauseStopCovers, under the
// pod's launch turn), and the refusal, runtime.ErrPauseStopCovers, keeps the pod and has the
// launch wait for the pod's update round rather than charge its claim a failure
// (internal/runtime/sandbox's pauseStopAtRecord).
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

// tellLaunchTook is the daemon's runtime.LaunchTook, its word of a launch's own replacement of an
// issue pod (sandbox.Options.LaunchTook), which the runtime hands it once the act is made: the pod
// gone, and the Sandbox and its kept volume gone where the act takes the volume (GPT-6.1 Sol's
// point 4 on #5285 at fa9deb04). Where the read through a launcher of the pod before the
// replacement found work that no branch or tag on origin holds, or no read could be made
// (runtime.TakenPod.Tells), the record the launch wrote before the act (recordLaunchTakes) is
// finished with the issue's architect's notice of what it took, in one transaction
// (finishReplacement): each commit and the working-copy change by name, or that no read could be
// made and why (launchTakenMessage). A read that found nothing tells nobody. The record is the
// launch's one write of it: a record a sweep finished already is not written again
// (the Legion reviewer's points B and minor 7), and a store that refuses the finish leaves the
// record for a later sweep (finishStanding), so the launch, which is done, loses nothing of it.
//
// The finish takes every record of a target the act took (store.PodReplacement.Targets), a
// round's record of the pod among them: a round's call that ran out of time on the pod's launch
// turn, which the launch held for its whole try, leaves its record standing, and the launch's
// replacement of that pod takes it. Each such round ends here, as the act that took its pod, with
// no notice of its own (endTakenRounds), so within one daemon run no later walk reads the pod as
// one that went before its round was over (the Legion reviewer's Medium 2 on #5285 at 4b123279); a
// restart before the members' machines take the end can end the round again as a pod that went,
// as after every round's own finish (roundReplaced).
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

// endTakenRounds is the one end of the rounds a launch's finish took: right after each finish of a
// launch's record whose act is made, its own (tellLaunchTook) or the sweep's (finishStanding),
// it ends the round of each round's record of the issue that the finish took with it (took,
// store.PodReplacementFinish.Took), as the act that took its pod (endTakenRound), so one rule says
// which taken records end a round (the Legion reviewer's finding on podreplace.go:351 on #5285 at
// 18d81dad). No finish of a round's record takes the record of another round: a round is named by
// its pod (supervise.PodRound), and a round's record takes that pod alone (runtime.PodAct), so such
// a finish takes only records of its own round and launch records, and ends no other round. The
// group is the issue's claims as their machines hold them now, unmasked (machinesGroup), which no
// failed read of the store can keep from it. A record this daemon cannot read ends nothing.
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

// endRecordedRound ends the round of r, a round's record of a replacement whose act is made and
// that no other finish took (rec is r as this daemon reads it), over group, the issue's claims as
// their machines hold them, unmasked (noticeGroup): the sweep finishes r, and the round ends as the
// replacement r records, from the read made before it (roundReplaced), with the members that had
// not answered named. It answers what the finish of r did, and the store's refusal of that finish,
// after which r stands and the round stays open for a later sweep. A finish that finds r taken by
// the finish of another act refuses nothing: that finish ended the round as its act. Whom the end
// names is read of each member as it stands now (lostClaims, workOnRoundPod), over the store's
// record of the disk of the round's pod (roundPodHoldsEarlierWork), as every end of a round reads
// it.
func (s *supervision) endRecordedRound(ctx context.Context, group []supervise.Claim, r store.PodReplacement, rec replacementRecord) (store.PodReplacementFinish, error) {
	earlierWork := s.roundPodHoldsEarlierWork(ctx, r.Issue, rec.Round)
	lost := lostClaims(group, rec.Round, earlierWork)
	return s.roundReplaced(ctx, r.Issue, rec.Round, r.PodUID, rec.Reasons, roundEnd{}, lost, lost, rec.read(r.PodUID), group, earlierWork, r, false)
}

// endTakenRound ends the round of r, a round's record that the finish of another act took already,
// through a target both records name (store.PodReplacement.Targets): a launch's act on the round's
// pod (rec is r as this daemon reads it), over group, the issue's claims as their machines hold
// them, unmasked. That act took the pod, so the round ends as that act, with the members that had
// not answered named on its line (lostClaims, over roundPodHoldsEarlierWork, as every end of a
// round reads them), and with no notice of its own: that act's notice, told from the read of the
// records it took that tells most, r's among them, is the one word of it. It is the end of a round
// that a launch's finish took, whether the launch's own (tellLaunchTook; the Legion reviewer's
// Medium 2 and fix 2 on #5285 at 4b123279) or the sweep's (finishStanding). A round that is
// over already (roundOver: no claim records it any more, or the sweep has ended it) is ended no
// second time.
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

// standingRecord is a record of a replacement that a call or a daemon left standing
// (store.Store.PodReplacements), with rec, the record as this daemon reads it, which the walk
// decodes once (issueStanding).
type standingRecord struct {
	store.PodReplacement
	rec replacementRecord
}

// takes is whether the act r records takes pod (store.PodReplacement.Targets).
func (r standingRecord) takes(pod string) bool {
	return slices.Contains(r.Targets(), runtime.PodAct(pod))
}

// standingRecords is one issue's standing records in the order the walk decides them
// (issueStanding), with the walk's claims of the issue, the pod of the round they record open (""
// where none is open), and what the walk decided of the issue's targets before them
// (standingReplacements). finishStanding finishes them.
type standingRecords struct {
	issue    string
	records  []standingRecord
	claims   []supervise.Claim
	roundPod string
	decided  map[actKey]targetDecided
}

// actReading is how decideStanding takes a record whose act must be read.
type actReading int

const (
	// unread is the walk's: the record stands unread, and the walk hands it and every later record
	// to a finish (handOn).
	unread actReading = iota
	// readActs is the finish's: the runtime reads the act, and the record is finished, forgotten
	// or left standing as that read says.
	readActs
)

// handOn is what the walk's pass of decideStanding (unread) leaves a finish: every record from the
// first that needs a read of its act on, what the loop had decided of the issue's targets before
// that record, and whether a record that takes the pod of the open round needs a read.
type handOn struct {
	records  []standingRecord
	decided  map[actKey]targetDecided
	roundPod bool
}

// standingWalk is what the walk takes from the standing records (standingReplacements): the
// issues it decides nothing of at this walk (held), each issue's records it hands to a finish
// (finishing), and the finishes' marks it read (marked), which it takes where it commits
// (beginPodOperations).
type standingWalk struct {
	held      map[string]bool
	finishing map[string]standingRecords
	marked    map[string]bool
}

// standingReplacements reads, under the walk's turn and before its issues (walkPodUpdates), every
// record of a replacement that a call or a daemon left standing (store.Store.PodReplacements),
// and runs the one loop over each issue's records (decideStanding) with no read of an act: each
// read is two API server reads of up to 30 seconds (the sandbox runtime's ReadAct, apiTimeout),
// and this pass is the path that asks and decides every other issue. An issue with a record whose
// act must be read hands that record and every later one, in their order, to a goroutine of its
// own (finishStanding), so records of one target are still decided together. The walk registers
// that goroutine active before it gives up its turn, so no walk decides the issue and the
// controller's request opens no round over its pod until the finish returns.
//
// Where the issue records a round open, no record that takes the round's pod needs a read, and no
// record holds the round, the walk decides the issue before that finish starts: the records of
// other targets hold nothing of the round (decideStanding's rule), and their reads may not delay
// its decision past two minutes after its bound (dispatch://INFRA-8862 R2). A record that takes
// the round's pod is finished before the round is decided: where that act was made, by a launch's
// delete of the issue's Sandbox over its live pod say, the finish ends the round as that act, with
// that act's one notice (sweepOrder). An issue with no round open is decided only once its
// records' finish has returned, so no round opens over a pod an act may have taken.
//
// An issue that a finish marked since the last walk (endPodOperation) is decided with its records
// unread, as the walk decided an issue right after finishing its records itself, and the next
// periodic walk hands them on again: the walk a finish asks for hands nothing on (walkPodUpdates'
// handOn). So the first record that needs a read is read again about once a sweep; while a round
// is open, a later record that needs a read may wait for it until the round is over
// (decideStanding's budget). claims is the sweep's snapshot.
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

// issueStanding groups standing by issue, each issue's records in the order the walk decides them:
// sweepOrder, with every record that takes the pod of the round the issue records open first
// (openRoundPod), so decideStanding finishes those before the round is decided. Records whose
// targets differ decide nothing of each other, so that order changes no record's outcome. It
// decodes each record once; one this daemon cannot read stands and holds nothing.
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

// openRoundPod is the pod of the round group, the issue's claims, records open, and "" where the
// claims record none or the round is over (roundOver).
func (s *supervision) openRoundPod(issue string, group []supervise.Claim) string {
	round := openPodRound(group)
	if round == "" || s.roundOver(issue, group, round) {
		return ""
	}
	return strings.TrimPrefix(round, supervise.PodRoundPrefix)
}

// decideStanding is the one loop over an issue's standing records (f.records, in their order):
// the walk runs it with no read of an act, leaving unread each record that needs one and answering
// what it hands a finish (unread, handOn), and the finish runs it reading each act (readActs). It
// answers whether a record holds the issue's round, by the one rule of what holds: a record holds
// where it stands or stands unread, records a round, is not the walk's, and that round is not over
// over the walk's claims (roundOver). A record of no round, of a round that is over, or that this
// daemon cannot read holds nothing, and neither does a record the walk ends itself with no read: a
// round's record that a launch made as the round's own (viaLaunch) while this daemon remembers that
// launch (launchReplaced, endRoundALaunchReplaced), and a later record of a target the walk owns
// so.
//
// The runtime reads each act under the pod's launch turn, from the cluster's API (GPT-6.1 Sol's
// point 2 on #5285 at fa9deb04, the Legion reviewer's point A). Every act a record names is made
// under that turn: a launch's own replacement (recordLaunchTakes, then tellLaunchTook), a launch's
// replacement as the round's own (roundPodEndsAtLaunch), and a round's replacement by the
// runtime's call, whose last word comes under it (recordedDue). So a turn another holds is an act
// that may be under way, and its record stands for a later walk. The walk also excludes the
// scheduler's active operations before handing on any record: their calls can still be outside
// the runtime's launch turn. Only an inactive record is recovered or forgotten under that turn.
//
//   - A turn another holds, a read that fails, and an act the runtime cannot say was made leave
//     the record standing.
//   - An act not made — its target still in use: the issue's Sandbox runs the pod as its own, or
//     the Sandbox of the volume runs a live pod of its own on it — is forgotten, the holds a
//     round's last word put on its members are released (releaseRoundMembers), and the round
//     decides again, from a new read, at the walk the finish asks for once no record it left
//     standing holds the issue (finishStanding).
//   - An act made was made by the recorded replacement: its suspension landed, whether or not the
//     call answered so. The round ends as that replacement, from the read made before it
//     (roundReplaced), with the members that had not answered named, and the architect is told
//     what it took. A launch's record tells the architect in the launch's words. Each tells from
//     the read that tells most of the records its finish takes (below). A store that refuses the
//     finish leaves the record standing, and so does a finish that finds the record taken by
//     another act's finish, for this pass: that finish ends the round as its act, and until it has
//     posted that end the walk must not decide the round.
//
// The loop decides each target once (the Legion reviewer's Important 3 on #5285 at acda4d1e), and
// every record of a launch's delete of the issue's Sandbox over a live pod of it comes first
// (sweepOrder): such a record names that pod beside its own target, and the act that took the pod
// is the launch's, so it decides the pod before a round's record of it does (the Legion
// reviewer's Important on #5285 at 69e00593). A target is taken once, so the finish of the record
// that decides it takes every record of a target its act took (store.PodReplacement.Targets), with
// one notice, in the deciding record's words, from the read of all the records it took that tells
// most: a read that found work that no branch or tag on origin holds over one that failed, a read
// that failed over one that found nothing, and of reads that weigh the same the newest
// (tellingRecord; the Legion reviewer's item 2 on #5285 at 69e00593). The newest record is not
// always the last read before the take: a replacement by issue reads outside the pod's launch turn
// and records before it waits for that turn, so its record, over a read that failed, can be newer
// than a launch's whose read named commits. A later record of a target the loop has decided is
// decided by what that deciding record did:
//
//   - Gone: the deciding record's finish took it. A launch's record, or a record of the round that
//     ended, went with it. A round's record that a launch's finish took ends its round as the act
//     that took its pod, with no notice of its own, right after that finish (endTakenRounds, which
//     a launch's own finish outside a sweep calls too): the launch's notice is the one notice of
//     the act. A round that is over already is ended no second time, and the later record is only
//     logged when the loop reaches it.
//   - Stands: the deciding record stands (its turn is held, its read failed, the runtime cannot say
//     whether its act was made, the store refused its finish, or it stands unread), so the later
//     record stands with it.
//   - The walk's: the walk ends the target's round as a launch's replacement, so the later record
//     is the walk's too.
//
// A later record that the deciding finish did not take, since it was gone already, is decided
// alone, and so is a record whose deciding record's act was not made. A runtime that reads no act
// leaves every record standing; such a runtime replaces no pod.
//
// Where the issue records a round open, the round's decision waits for the finish, and each read
// may take a minute (standingReplacements), so the finish spends a budget: it reads each record
// that takes the round's pod whose act it has not read yet, and a record of another target only
// where it read nothing before it, and then one. Every other record that needs a read stands
// unread, and a later walk hands it on. So before the decision the finish reads the pod's own act
// once, which delays the decision only where no record of the open round stands, since that
// record's hold would delay it anyway, and the act of a launch's delete of the issue's Sandbox over
// the pod once; one Sandbox runs the pod, so in practice that is one read of up to a minute that
// holds nothing (dispatch://INFRA-8862 R2). A later record of an act already read is left unread
// safely: a read that left the first record standing or finished it decides that act's target for
// the later one (decidedOf), and a read that found the act not made found it so under the pod's
// launch turn, so the later record's act, the same one, was not made either when it was read.
func (s *supervision) decideStanding(ctx context.Context, f standingRecords, reading actReading) (handOn, bool) {
	holds := false
	var h handOn
	// went is every record a finish of this loop took, by operation; a launch's finish ended the
	// round of each round's record it took (endTakenRounds).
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

// sweepOrder is standing, which the store reads oldest first, in the order the sweep decides it
// (decideStanding): newest first, with every record of a launch's delete of the issue's Sandbox
// over a live pod of it (store.PodReplacement.WithPod) before every other record, whatever their
// ages.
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

// actKey is one target of an issue's acts: what an act takes and the uid of what it takes.
type actKey struct {
	issue string
	act   runtime.RecordedAct
}

// targetDecided is what a sweep decided of a target from the record that decided it
// (finishStanding): whether its finish committed, which is false for a record that stands, and
// whether the walk ends the round as a launch's replacement (walk).
type targetDecided struct {
	finished bool
	walk     bool
}

// targetKeys is the key of every target the act r records takes (store.PodReplacement.Targets),
// the one rule the store's finish reads too.
func targetKeys(r store.PodReplacement) []actKey {
	targets := r.Targets()
	keys := make([]actKey, len(targets))
	for i, act := range targets {
		keys[i] = actKey{issue: r.Issue, act: act}
	}
	return keys
}

// decidedOf is what the sweep decided of the first of keys it decided, and whether it decided any.
func decidedOf(decided map[actKey]targetDecided, keys []actKey) (targetDecided, bool) {
	for _, key := range keys {
		if was, ok := decided[key]; ok {
			return was, true
		}
	}
	return targetDecided{}, false
}

// decide records was as what the sweep decided of each of keys that it has not decided yet: the
// first record that decides a target decides it for the sweep.
func decide(decided map[actKey]targetDecided, keys []actKey, was targetDecided) {
	for _, key := range keys {
		if _, ok := decided[key]; !ok {
			decided[key] = was
		}
	}
}

// decideFinish records was, the finish of a record, as what the sweep decided of each of keys
// (decide), and each record the finish took as one that went with it (went).
func decideFinish(decided map[actKey]targetDecided, went map[string]bool, keys []actKey, was targetDecided, finish store.PodReplacementFinish) {
	decide(decided, keys, was)
	for _, r := range finish.Took {
		went[r.Operation] = true
	}
}

// readAct is the runtime's read of the act that r records (runtime.ActReader), under the pod's
// launch turn, where the record is forgotten in the same turn if the act was not made
// (store.Store.ForgetPodReplacement). A runtime that reads no act answers runtime.ActUncertain.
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
