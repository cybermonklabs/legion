package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The bounds on what an issue's architect is told about its pod's volume filling, and the two
// log lines that say which way a report went.
//
// A filling pod can report every sweep, and the notice is a wake of the architect's session.
// VolumeNoticeCap is the most an architect hears for one trimmer and one episode: three is
// enough to show a trend — it is filling, the trimmer is not keeping up, here is what is in it —
// and a fourth says nothing the third did not. Two kinds of report pass a bound
// (volumeNoticeHeldBy): one whose episode a rise raised skips the hour below and not the cap, so
// each rise episode costs up to three notices however recent the pod's last one was, and the
// report that the trimmer switched itself off skips both. Every other report of one pod waits
// VolumeNoticePodInterval from the pod's newest notice, whatever trimmer or episode wrote it, so
// an episode that ends and another that opens a minute later is still one notice an hour.
//
// Both lines begin with VolumeNoticeLinePrefix and each names the issue, the pod, the trimmer,
// the episode and the count, because the issue's production check reads them from the daemon's
// log to prove the bounds hold. They are constants so the check and this package name one
// string.
const (
	VolumeNoticeCap         = 3
	VolumeNoticePodInterval = time.Hour

	VolumeNoticeLinePrefix = "volume near full: "
	VolumeNoticeWritten    = VolumeNoticeLinePrefix + "the issue's architect was told its pod's volume is filling"
	VolumeNoticeSuppressed = VolumeNoticeLinePrefix + "a bound held the notice of a sweep that left the pod's volume above its low mark"
)

// volumeNearFull applies one sweep of an issue pod's volume as that pod's launcher reported it
// (intake.VolumeNearFull). The launcher reports only a sweep that ended with the volume still
// above its low mark, and the one report no sweep makes — the trimmer having switched itself off
// after three faults — so every fact that arrives here is one the architect may need; what this
// decides is which of them it is told, and it records the telling in the same transaction as the
// notice.
//
// An issue the daemon does not record, and one whose tree has left the workflow
// (record.TreeLeft), write nothing: there is nobody in such a tree to act, as there is nobody for
// a worker-died of a member of such a tree. An engine built without the pod tables records
// nothing either, exactly as it wakes nothing (Config.Pods).
//
// The bounds are read and written through the store, never kept here, because a daemon that
// restarts in the middle of a filling pod's episode would otherwise start the count over and
// tell that architect three more times — on exactly the pod that keeps reporting.
func (e *Engine) volumeNearFull(ctx context.Context, tx pgx.Tx, fact intake.VolumeNearFull) (intake.Result, error) {
	if e.cfg.Pods == nil {
		return intake.Result{}, nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if treeLeft, err := record.TreeLeft(ctx, e.store, tx, issue.Tree); err != nil || treeLeft {
		return intake.Result{}, err
	}
	report := fact.Report
	// The pod is the session's, never the report's: a launcher is authenticated for one pod and
	// cannot name another's volume (sandbox's volumeReported).
	report.PodUID = fact.PodUID
	counts, err := e.cfg.Pods.VolumeNoticeCounts(ctx, tx, issue.Key, fact.PodUID, report.Trimmer, report.Episode)
	if err != nil {
		return intake.Result{}, err
	}
	now := e.now()
	if held := volumeNoticeHeldBy(report, counts, now); held != "" {
		e.logOnCommit(ctx, VolumeNoticeSuppressed, "issue", issue.Key, "pod", fact.PodUID, "trimmer", report.Trimmer,
			"episode", report.Episode, "notices", counts.Notices, "bound", held,
			"raisedBy", report.RaisedBy, "usedBytes", report.UsedBytes, "freeBytes", report.FreeBytes)
		return intake.Result{}, nil
	}
	// The count and the notice are one write: a notice the listener cannot hand to an architect
	// that is not there is still a notice spent, and a transaction that rolls back has spent
	// none.
	notices, err := e.cfg.Pods.RecordVolumeNotice(ctx, tx, issue.Key, fact.PodUID, report.Trimmer, report.Episode, now)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.VolumeNearFullNotice, Role: claim.RoleArchitect,
		Reason: volumeNoticeReason(issue.Key, report), Volume: &report}); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, VolumeNoticeWritten, "issue", issue.Key, "pod", fact.PodUID, "trimmer", report.Trimmer,
		"episode", report.Episode, "notices", notices,
		"raisedBy", report.RaisedBy, "usedBytes", report.UsedBytes, "freeBytes", report.FreeBytes,
		"switchedOff", report.SwitchedOff)
	return intake.Result{}, nil
}

// volumeNoticeHeldBy is the bound that holds report back, and "" for a report that is sent. The
// order is the order the rules override each other in:
//
//   - A trimmer that has switched itself off is sent whatever the counts stand at. The
//     protection this notice exists for has stopped, on exactly the pod that has been reporting,
//     and the bounds would otherwise swallow the one report that says so.
//   - Three notices for one trimmer and episode is all an architect hears of that episode,
//     however long it runs and whatever raises a reading inside it. A new trimmer identifier is
//     a new line and starts the count over, which the key gives: a restarted roles container
//     mints one.
//   - A report whose episode a rise raised (shimwire.VolumeEpisodeRise) is sent however recent
//     the pod's last notice was, where one whose episode a recovery raised waits for the hour.
//     The launcher raises an episode that way at the start of a reported sweep, where the lower
//     of that start and the one before it stands five points or more above the episode's
//     anchor, and at no smaller climb (internal/launcher's riseAt). The anchor is the lowest
//     start of the episode's reported sweeps where no rise raised it, and the floor that raised
//     it where one did, which never moves, so until a recovery a chain whose anchor is A at its
//     first rise holds at most (100 − A) / 5 rises, rounded down: (100 − high mark) / 5 for one
//     anchored at the high mark. An anchor above 95% can never be passed, since a reading is at
//     most 100%, so no rise follows one; the bound above holds every episode to three notices
//     however it was raised. This function reads the word alone.
//   - Everything else waits an hour from the pod's newest notice, whatever trimmer or episode
//     wrote it — a recovery-raised episode included, which is a volume doing what it did before.
func volumeNoticeHeldBy(report record.VolumeNearFull, counts store.VolumeNoticeCounts, now time.Time) string {
	if report.SwitchedOff {
		return ""
	}
	if counts.Notices >= VolumeNoticeCap {
		return fmt.Sprintf("%d notices already written for this trimmer and episode", counts.Notices)
	}
	if report.RaisedBy == shimwire.VolumeEpisodeRise {
		return ""
	}
	if !counts.LastAt.IsZero() && now.Sub(counts.LastAt) < VolumeNoticePodInterval {
		return fmt.Sprintf("the pod's last notice was %s ago, inside the %s this bound gives one pod",
			now.Sub(counts.LastAt).Round(time.Second), VolumeNoticePodInterval)
	}
	return ""
}

// volumeNoticeReason is the sentence the architect reads: which pod of which issue, how full the
// volume is, what the sweep freed, why it stopped, each /proc read the kernel refused, and what
// is on the volume with the two age splits that tell a working set from cold bytes. The notice's
// own Volume member carries the same facts in a shape a reader can compute with; this is what a
// person or an agent reads in the message.
//
// It is written in the past tense, because the frame carries no time for the sweep it reports and
// a report the launcher held through an outage reaches the daemon after it (launcher's deliver):
// the volume was above its low mark when the sweep ended, which says nothing of it now. The freed
// bytes are the sweep's first reading's used bytes less its last's (launcher's sweep), so they are
// negative when the volume's used bytes grew; such a sweep is told as the volume growing by that
// many bytes while it ran, and never as a negative number freed.
//
// Everything that comes from the pod rather than from this package is rendered with %q: a
// name two levels under /legion, a directory's or a file's, is one a role of that pod chose —
// /legion/scratch is writable by the role uid — and the sentence is read by the architect's own
// agent session, so a newline in such a name must be text inside the sentence and not a line of
// its own, with nothing to mark it as data. The trimmer's identifier and what raised its episode
// are rendered the same way, although the launcher mints the one and takes the other from one of
// three constants: the frame's own rule checks only that the identifier is present and reads
// neither one's contents (shimwire.LauncherVolumeReport.Validate), so the sentence's safety rests
// on this daemon rather than on the sender being Legion's own launcher. The structured Volume
// member keeps the raw name, which is data a reader computes
// with rather than prose.
//
// How many entries each list carries is the launcher's bound (internal/launcher's bound), and
// where that bound left entries out the sentence says so: a reader must not take a cut list for
// the whole of what the trimmer measured.
//
// A size is what the launcher's walk measured (internal/launcher's measureTree): the apparent
// size of every regular file at or under its path, counted once for each name the walk met it
// under. So a sparse file counts at its length rather than at the blocks it holds, a file linked
// under two names — bun links its install cache into a workspace's node_modules — counts under
// both, and the sizes can sum past the used bytes this same sentence gives. The sentence says
// so in one clause after the last size, once however many sizes it carries, and not at all where
// the report carries none.
//
// The report of a switched-off trimmer is made by no sweep (launcher's switchOff), so its
// sentence names no bytes freed and no episode: its freed bytes are zero because nothing swept,
// and its episode and what raised it are filled in for the frame's own rule where the trimmer
// never raised one, so the sentence cannot tell an episode the trimmer raised from one the frame
// was given. The structured Volume member still carries all three. Its used and free bytes are
// the trimmer's last reading of the volume, whenever that was, and both zero where it made none,
// which is how the sentence tells the two apart: the frame carries no mark of its own for a
// trimmer that made no reading, and a reading of a mounted volume does not have both at zero.
//
// The opening clause of a switched-off trimmer counts nothing, and what the report carries does
// the counting: what stops the trimmer is three recovered panics in a row of one kind of its
// work, its readings of the volume, a row that also counts its wait for settings and its interval
// clock with the line that starts it, or its sweeps and their reports (volumeFaultLimit and
// faultRow, launcher's volumetrim.go), which the stop reason the launcher sends says and the
// sentence quotes, while Faults holds the newest three faults of both rows, those recovered since
// the trimmer's last report and those of a report it still held, which goes into this one
// (launcher's switchOff), so an earlier one it left out makes four.
func volumeNoticeReason(issue string, report record.VolumeNearFull) string {
	var out strings.Builder
	switch {
	case report.SwitchedOff:
		fmt.Fprintf(&out, "the cache trimmer on %s's pod %s has switched itself off and frees nothing more until the pod's roles container restarts (trimmer %q)",
			issue, report.PodUID, report.Trimmer)
		if report.UsedBytes == 0 && report.FreeBytes == 0 {
			out.WriteString(": it made no reading of the volume")
		} else {
			fmt.Fprintf(&out, ": its last reading of the volume was %d bytes used, %d free", report.UsedBytes, report.FreeBytes)
		}
	default:
		fmt.Fprintf(&out, "the volume %s's roles share on pod %s was still above its low mark when the sweep ended (trimmer %q, episode %d raised by %q): %d bytes used, %d free, ",
			issue, report.PodUID, report.Trimmer, report.Episode, report.RaisedBy, report.UsedBytes, report.FreeBytes)
		if report.FreedBytes < 0 {
			// The magnitude as uint64, which holds it for every int64, the least one included.
			fmt.Fprintf(&out, "and the volume grew by %d bytes while the sweep ran", uint64(-report.FreedBytes))
		} else {
			fmt.Fprintf(&out, "%d freed by the sweep", report.FreedBytes)
		}
	}
	if report.StopReason != "" {
		fmt.Fprintf(&out, "; it stopped because %q", report.StopReason)
	}
	if len(report.RefusedReads) > 0 {
		fmt.Fprintf(&out, "; the kernel refused the /proc of %s", quotedList(report.RefusedReads))
		if report.RefusedReadsOmitted > 0 {
			fmt.Fprintf(&out, " and %d more this report leaves out", report.RefusedReadsOmitted)
		}
	}
	for _, size := range report.Sizes {
		if size.Refused == "" {
			fmt.Fprintf(&out, "; %q holds %d bytes (%d older than an hour, %d older than a day)",
				size.Path, size.Bytes, size.BytesOverHour, size.BytesOverDay)
			continue
		}
		// A size the walk could read only in part — the kernel refused a read under it, or it
		// holds a directory deeper than the walk descends — is what the walk could read and no
		// more, so it is told as a lower bound with the first read the walk did not make, which
		// is where a reader looks for the rest (record.VolumeSize).
		fmt.Fprintf(&out, "; %q holds at least %d bytes (%d older than an hour, %d older than a day, of what the walk could read): the walk could not make %d of its reads under it, the first at %q",
			size.Path, size.Bytes, size.BytesOverHour, size.BytesOverDay, size.Refusals, size.Refused)
	}
	if len(report.Sizes) > 0 {
		out.WriteString("; each size is the apparent size of the files at or under its path, with a file linked under more than one name counted under each name, so the sizes can sum past the bytes the volume uses")
	}
	if report.SizesOmitted > 0 {
		fmt.Fprintf(&out, "; %d more sizes are left out of this report", report.SizesOmitted)
	}
	// Two facts and not one: a walk that was cut ended early, and a target the walk measured
	// none of, or the volume root or an immediate child of it that it did not list in full, may
	// be one whose read the kernel refused, which cuts no walk — a directory it could not open or
	// list, a file whose lstat was refused — and is told with the read the kernel refused
	// (record.VolumeNearFull, record.VolumeMissing).
	if report.SizesPartial {
		out.WriteString("; the size walk was cut before it reached every target")
	}
	if len(report.SizesMissing) > 0 {
		fmt.Fprintf(&out, "; the size walk measured none of %s", missingList(report.SizesMissing))
		if report.SizesMissingOmitted > 0 {
			fmt.Fprintf(&out, " and %d more it leaves out", report.SizesMissingOmitted)
		}
	}
	if !report.SizesAt.IsZero() {
		fmt.Fprintf(&out, "; measured at %s", report.SizesAt.UTC().Format(time.RFC3339))
	}
	// The count and each fault's first line alone. A fault is a recovered panic with its whole
	// stack behind it (the trimmer's recover, launcher's volumetrim.go), kilobytes of it, and
	// Volume.Faults carries them whole already: this sentence is stored in an outbox row and
	// published to a role topic, so the stack is left out of it. The first line's length is the
	// sender's: this package cuts at the first newline and applies no rune limit.
	if len(report.Faults) > 0 {
		fmt.Fprintf(&out, "; faults the trimmer recovered from: %d", len(report.Faults)+report.FaultsOmitted)
		for _, fault := range report.Faults {
			first, _, _ := strings.Cut(fault, "\n")
			fmt.Fprintf(&out, "; %q", first)
		}
		if report.FaultsOmitted > 0 {
			fmt.Fprintf(&out, "; %d older faults are left out of this report", report.FaultsOmitted)
		}
	}
	return out.String()
}

// quotedList is each element of list quoted and joined, which is how every list the pod chose
// the contents of reaches the sentence above: a name with a newline or a quotation mark in it is
// text inside the sentence rather than a line of its own.
func quotedList(list []string) string {
	quoted := make([]string, len(list))
	for at, one := range list {
		quoted[at] = strconv.Quote(one)
	}
	return strings.Join(quoted, ", ")
}

// missingList is the targets a size walk measured none of, and the volume root or an immediate
// child of it where the walk did not list one in full, as quotedList writes a list, each followed
// by the reason the kernel gave where it has one, quoted the same way: the reason comes from the
// pod as the path does.
func missingList(list []record.VolumeMissing) string {
	quoted := make([]string, len(list))
	for at, one := range list {
		quoted[at] = strconv.Quote(one.Path)
		if one.Reason != "" {
			quoted[at] += " (because " + strconv.Quote(one.Reason) + ")"
		}
	}
	return strings.Join(quoted, ", ")
}
