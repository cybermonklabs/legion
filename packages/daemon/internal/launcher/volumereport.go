package launcher

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func (t *trimmer) flush() {
	if t.held == nil {
		return
	}
	was := t.doing
	t.doing = sweepRow
	if err := t.send(*t.held); err != nil {
		t.logf(volumeTrimLog+"the held report could not be sent either (%v); it stays held for the next attempt, unless a newer report that cannot be sent either replaces it", err)
	} else {
		t.held = nil
	}
	t.doing = was
}

func (t *trimmer) deliver(report shimwire.LauncherVolumeReport) {
	carried := false
	defer func() {
		if !carried {
			t.takeBack(report)
		}
	}()
	t.flush()
	err := t.send(report)
	carried = err == nil
	kept := report
	switch {
	case err == nil:
	case t.held == nil:
		t.held, carried = &kept, true
		t.logf(volumeTrimLog+"the report could not be sent (%v); holding it for the next attempt", err)
	default:
		held := *t.held
		kept = t.replace(held, report)
		t.held, carried = &kept, true
		t.logf(volumeTrimLog+"the report could not be sent (%v); it replaces the held report, taking in that report's %d recovered faults and %d refused /proc reads with its own, each kept or counted under the report's bound, and is held for the next attempt",
			err, len(held.Faults)+held.FaultsOmitted, len(held.RefusedReads)+held.RefusedReadsOmitted)
	}
	t.saidLeftOut(kept)
}

func (t *trimmer) replace(held, report shimwire.LauncherVolumeReport) shimwire.LauncherVolumeReport {
	return t.boundReport(carryHeld(held, report))
}

func (t *trimmer) takeBack(report shimwire.LauncherVolumeReport) {
	t.faults = append(slices.Clone(report.Faults), t.faults...)
	t.faultsDropped += report.FaultsOmitted
	t.keepNewestFaults()
	t.refusedDropped += report.RefusedReadsOmitted
	t.carryRefused(report.RefusedReads)
}

func carryHeld(held, report shimwire.LauncherVolumeReport) shimwire.LauncherVolumeReport {
	report.Faults = append(slices.Clone(held.Faults), report.Faults...)
	report.FaultsOmitted += held.FaultsOmitted
	refused := slices.Clone(held.RefusedReads)
	for _, one := range report.RefusedReads {
		if !slices.Contains(refused, one) {
			refused = append(refused, one)
		}
	}
	report.RefusedReads = refused
	report.RefusedReadsOmitted += held.RefusedReadsOmitted
	return report
}

func (t *trimmer) switchOff() {
	row, _ := t.switchedOffBy()
	report := shimwire.LauncherVolumeReport{
		Trimmer:             t.id,
		Episode:             max(t.episode, 1),
		RaisedBy:            t.raisedBy,
		UsedBytes:           int64(t.last.UsedBytes),
		FreeBytes:           int64(t.last.AvailableBytes),
		StopReason:          fmt.Sprintf("the trimmer switched itself off after %d panics in a row of %s", t.inARow[row], row),
		RefusedReads:        t.refusedReads,
		RefusedReadsOmitted: t.refusedDropped,
		Faults:              t.faults,
		FaultsOmitted:       t.faultsDropped,
		SwitchedOff:         true,
	}
	if report.RaisedBy == "" {
		report.RaisedBy = shimwire.VolumeEpisodeFirst
	}
	report = t.boundReport(report)
	t.faults, t.faultsDropped = nil, 0
	t.refusedReads, t.refusedDropped = nil, 0
	if t.held != nil {
		report = t.replace(*t.held, report)
		t.held = nil
	}
	t.deliver(report)
}

func (t *trimmer) deliverLast(ctx context.Context) {
	if t.held == nil {
		return
	}
	ticks, stop := t.ticks(volumeSettingsWait)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
		if t.settingsInForce() == nil {
			t.logf(volumeTrimLog + "no settings are in force: the last report of the switched-off trimmer is discarded")
			return
		}
		if err := t.send(*t.held); err != nil {
			if why := err.Error(); t.news(why) {
				contain(func() {
					t.logf(volumeTrimLog+"the last report of the switched-off trimmer could not be sent (%v); holding it for the next attempt", err)
					t.said = why
				})
			}
			continue
		}
		t.held = nil
		t.logf(volumeTrimLog + "the last report of the switched-off trimmer was sent")
		return
	}
}

func (t *trimmer) carryRefused(refused []string) {
	for _, one := range refused {
		switch {
		case slices.Contains(t.refusedReads, one):
		case len(t.refusedReads) < shimwire.VolumeReportRefusedReads:
			t.refusedReads = append(t.refusedReads, one)
		default:
			t.refusedDropped++
		}
	}
}

func (t *trimmer) report(ctx context.Context, out sweepOutcome) shimwire.LauncherVolumeReport {
	walk := t.sizes(ctx)
	report := t.boundReport(shimwire.LauncherVolumeReport{
		Trimmer:             t.id,
		Episode:             t.episode,
		RaisedBy:            t.raisedBy,
		UsedBytes:           int64(out.last.UsedBytes),
		FreeBytes:           int64(out.last.AvailableBytes),
		FreedBytes:          out.freed,
		StopReason:          out.reason,
		RefusedReads:        t.refusedReads,
		RefusedReadsOmitted: t.refusedDropped,
		Sizes:               walk.Sizes,
		SizesOmitted:        walk.SizesOmitted,
		SizesAt:             walk.At,
		SizesPartial:        walk.Partial,
		SizesMissing:        walk.Missing,
		SizesMissingOmitted: walk.MissingOmitted,
		Faults:              t.faults,
		FaultsOmitted:       t.faultsDropped,
	})
	t.faults, t.faultsDropped = nil, 0
	t.refusedReads, t.refusedDropped = nil, 0
	return report
}

const (
	volumeReportPathRunes       = 200
	volumeReportStopReasonRunes = 400
	volumeReportFaultRunes      = 2000
	volumeReportTrimmerRunes    = 100
)

func (t *trimmer) bound(report shimwire.LauncherVolumeReport) shimwire.LauncherVolumeReport {
	sizes := report.Sizes
	if len(sizes) > shimwire.VolumeReportSizes {
		var largest walkResult
		for _, size := range sizes {
			largest.keep(size)
		}
		sizes, report.SizesOmitted = largest.Sizes, report.SizesOmitted+largest.SizesOmitted
	}
	report.Sizes = nil
	if len(sizes) > 0 {
		report.Sizes = make([]shimwire.LauncherVolumeSize, len(sizes))
		for at, size := range sizes {
			size.Path = redact.Runes(size.Path, volumeReportPathRunes)
			size.Refused = redact.Runes(size.Refused, volumeReportPathRunes)
			report.Sizes[at] = size
		}
	}

	missing := report.SizesMissing
	if over := len(missing) - shimwire.VolumeReportSizesMissing; over > 0 {
		missing, report.SizesMissingOmitted = missing[:shimwire.VolumeReportSizesMissing], report.SizesMissingOmitted+over
	}
	report.SizesMissing = nil
	if len(missing) > 0 {
		report.SizesMissing = make([]shimwire.LauncherVolumeMissing, len(missing))
		for at, one := range missing {
			report.SizesMissing[at] = shimwire.LauncherVolumeMissing{
				Path:   redact.Runes(one.Path, volumeReportPathRunes),
				Reason: redact.Runes(one.Reason, volumeReportPathRunes),
			}
		}
	}

	refused := report.RefusedReads
	if over := len(refused) - shimwire.VolumeReportRefusedReads; over > 0 {
		refused, report.RefusedReadsOmitted = refused[:shimwire.VolumeReportRefusedReads], report.RefusedReadsOmitted+over
	}
	report.RefusedReads = cutEach(refused, volumeReportPathRunes)

	report.StopReason = redact.Runes(report.StopReason, volumeReportStopReasonRunes)
	report.Trimmer = redact.Runes(report.Trimmer, volumeReportTrimmerRunes)
	report.RaisedBy = redact.Runes(report.RaisedBy, volumeReportTrimmerRunes)

	faults := report.Faults
	if over := len(faults) - shimwire.VolumeReportFaults; over > 0 {
		faults, report.FaultsOmitted = faults[over:], report.FaultsOmitted+over
	}
	report.Faults = cutEach(faults, volumeReportFaultRunes)
	return report
}

func (t *trimmer) saidLeftOut(report shimwire.LauncherVolumeReport) {
	var cuts []string
	for _, cut := range []struct {
		omitted int
		what    string
	}{
		{report.SizesOmitted, "measured sizes"},
		{report.SizesMissingOmitted, "unmeasured paths"},
		{report.RefusedReadsOmitted, "refused /proc reads"},
		{report.FaultsOmitted, "recovered faults"},
	} {
		if cut.omitted > 0 {
			cuts = append(cuts, fmt.Sprintf("%d %s", cut.omitted, cut.what))
		}
	}
	if len(cuts) > 0 {
		t.logf(volumeTrimLog+"the report the daemon is sent leaves out %s, and every path, reason and stack in it is cut at this launcher's own bound: a frame over %d bytes is refused by the connection",
			strings.Join(cuts, ", "), shimwire.MaxFrameBytes)
	}
}
