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

func (e *Engine) volumeNearFull(ctx context.Context, tx pgx.Tx, fact intake.VolumeNearFull) (intake.Result, error) {
	if e.cfg.Pods == nil {
		return intake.Result{}, nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return intake.Result{}, err
	}
	report := fact.Report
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
		fmt.Fprintf(&out, "; %q holds at least %d bytes (%d older than an hour, %d older than a day, of what the walk could read): the walk could not make %d of its reads under it, the first at %q",
			size.Path, size.Bytes, size.BytesOverHour, size.BytesOverDay, size.Refusals, size.Refused)
	}
	if len(report.Sizes) > 0 {
		out.WriteString("; each size is the apparent size of the files at or under its path, with a file linked under more than one name counted under each name, so the sizes can sum past the bytes the volume uses")
	}
	if report.SizesOmitted > 0 {
		fmt.Fprintf(&out, "; %d more sizes are left out of this report", report.SizesOmitted)
	}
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

func quotedList(list []string) string {
	quoted := make([]string, len(list))
	for at, one := range list {
		quoted[at] = strconv.Quote(one)
	}
	return strings.Join(quoted, ", ")
}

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
