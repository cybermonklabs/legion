package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/startup"
)

// A step's, a run's and a plan's write reaches the bus only from a build that publishes
// step.recorded and plan.recorded, so those tables are cut where every live server process serves
// such a build, not at the first stored event of either kind: Dispatch announces server.started
// once every live process serves one commit (cmd/dispatch/README.md, "server.started names the
// build every live process serves"), and until that announcement an old process of a roll keeps
// writing with no event, after the new processes have published their first.
//
// A build publishes them when its own row of server_build_announcements says so: the announcing
// process writes the event types its build publishes into that row's emits (cybermonklabs/legion
// #9599), and a row with no list, written by a build before that column, publishes none. The copy
// reads every announcement Dispatch ever made from that table, in the order it made them, and the
// stored server.started messages from the stream, each naming its row by its event id,
// dispatch-server-started-<commit>-<seq> (startup's Envelope).
//
// So the cut is the later of two times of the first stored announcement of a build that publishes
// both, plus cutMargin: when Dispatch found the fleet serving it (announced_at, its own database
// clock) and when it published the announcement (published_at). Everything after the later reaches
// the store as an event, since the writer stored that announcement and every message after it; an
// announcement published long after the fleet served the build (a NATS outage, say) would
// otherwise cut before step events the stream may no longer hold. A rollback below that release
// opens a window in the cut. During a roll back an old
// process writes with no event from the moment it starts, and its build is announced only once
// every process serves it; the only time that bounds its start is the announcement before it, when
// every live process still served a build that publishes the events. So a window opens at the
// announcement before the first one of a build that publishes none (its announced_at, the earlier
// time), less cutMargin and never before the cut, and the next announcement of a build that
// publishes both closes it, at the later of its two times, plus cutMargin; one still open at the
// copy's start closes there. The copy takes a step, run or plan
// row written before the cut or inside a window, by the same keys as any other row, so a rerun
// stores none of them twice, and a row the bus carries too is read once, from the bus.

// buildWindows are the step, run and plan tables' cut and the windows a rollback opens in it.
type buildWindows struct {
	cut    time.Time
	opens  []time.Time
	closes []time.Time
}

// bind is the cut and its windows by the names a page binds.
func (w buildWindows) bind() map[string]any {
	return map[string]any{serverStartedCut: w.cut, rollbackOpens: w.opens, rollbackCloses: w.closes}
}

// buildAnnouncement is one row of server_build_announcements: the announcement's place in the order
// Dispatch made them, the commit every live process served, the time its database clock showed
// the fleet serving it (to the second, as the message's started_at carries it), the later of that
// time and the time Dispatch published the announcement, and whether that build publishes
// step.recorded and plan.recorded.
type buildAnnouncement struct {
	Seq         int64
	Commit      string
	AnnouncedAt time.Time
	Later       time.Time
	Emits       bool
}

// eventID is the event id of the server.started message Dispatch publishes for the row, from the
// envelope Dispatch builds for it, so the two cannot name a row differently.
func (a buildAnnouncement) eventID() (string, error) {
	item, err := startup.Envelope(a.Commit, a.Seq, a.AnnouncedAt)
	if err != nil {
		return "", fmt.Errorf("build the %s envelope of announcement %d: %w", startup.Subject, a.Seq, err)
	}
	return item.EventID, nil
}

// eventsKind names the events whose builds cut the step, run and plan tables, as the windows run
// and its dry run print each kind's window count.
const eventsKind = stepRecorded + "," + planRecorded

// historyBuilds answers the step, run and plan tables' cut and the windows a rollback opens in it.
// started is the copy's start, which closes a window no later announcement closes. While those
// tables have no cut yet, it answers why instead, and the copy leaves them for a later run.
func (h *history) historyBuilds(ctx context.Context, db *dispatchDB, started time.Time) (buildWindows, string, error) {
	made, err := dispatchRead(ctx, db, func(rows pgx.Rows) ([]buildAnnouncement, error) {
		return pgx.CollectRows(rows, pgx.RowToStructByPos[buildAnnouncement])
	}, `SELECT seq, commit, date_trunc('second', announced_at), greatest(announced_at, published_at),
		coalesce(to_jsonb(emits) @> jsonb_build_array($1::text, $2::text), false)
		FROM server_build_announcements ORDER BY seq`, stepRecorded, planRecorded)
	if err != nil {
		return buildWindows{}, "", fmt.Errorf("read the builds Dispatch announced and the events each publishes: %w", err)
	}
	stored, err := h.storedAnnouncements(ctx)
	if err != nil {
		return buildWindows{}, "", err
	}
	isStored := make([]bool, len(made))
	for i, a := range made {
		id, err := a.eventID()
		if err != nil {
			return buildWindows{}, "", err
		}
		isStored[i] = stored[id]
	}
	first := slices.IndexFunc(made, func(a buildAnnouncement) bool { return a.Emits })
	if first < 0 {
		return buildWindows{}, fmt.Sprintf("Dispatch has announced no build whose emits lists %s and %s (server_build_announcements), so the step, run and plan tables have no cut: until every live server process serves such a build, an old process still writes them with no event",
			stepRecorded, planRecorded), nil
	}
	cutAt := -1
	for i := first; i < len(made) && cutAt < 0; i++ {
		if made[i].Emits && isStored[i] {
			cutAt = i
		}
	}
	if cutAt < 0 {
		return buildWindows{}, fmt.Sprintf("events.bus holds no %s of a build whose emits lists %s and %s: Dispatch first announced one, %s, as announcement %d at %s, and those tables are cut once the writer has stored such an announcement, since every write after it then reaches the store as an event",
			startup.Subject, stepRecorded, planRecorded, made[first].Commit, made[first].Seq, made[first].AnnouncedAt.UTC().Format(time.RFC3339)), nil
	}
	var windows buildWindows
	windows.cut = microsecondAfter(made[cutAt].Later.Add(cutMargin))
	slog.Info("history build cut", "commit", made[cutAt].Commit, "announcement", made[cutAt].Seq,
		"announced_at", made[cutAt].AnnouncedAt.UTC().Format(time.RFC3339Nano), "later_of_announced_and_published", made[cutAt].Later.UTC().Format(time.RFC3339Nano), "cut", windows.cut.Format(time.RFC3339Nano))
	// Each announcement of a build that publishes neither event opens a window of its own, so the
	// count is the announcements a reader counts by hand over the table; two rollbacks in a row
	// give two windows that overlap and close together, which a row inside both reads as one.
	var open []time.Time
	for i := cutAt + 1; i < len(made); i++ {
		a := made[i]
		slog.Info("history build announcement", "commit", a.Commit, "announcement", a.Seq,
			"announced_at", a.AnnouncedAt.UTC().Format(time.RFC3339Nano), "emits_the_events", a.Emits)
		if !a.Emits {
			opened := made[i-1].AnnouncedAt.Add(-cutMargin)
			if opened.Before(windows.cut) {
				opened = windows.cut
			}
			open = append(open, opened)
			continue
		}
		for _, opened := range open {
			windows.opens, windows.closes = append(windows.opens, opened), append(windows.closes, microsecondAfter(a.Later.Add(cutMargin)))
		}
		open = nil
	}
	for _, opened := range open {
		windows.opens, windows.closes = append(windows.opens, opened), append(windows.closes, started)
	}
	for i, from := range windows.opens {
		slog.Info("history rollback window", "kind", eventsKind, "from", from.Format(time.RFC3339Nano), "to", windows.closes[i].Format(time.RFC3339Nano))
	}
	slog.Info("history rollback windows", "kind", eventsKind, "count", len(windows.opens))
	return windows, "", nil
}

// storedAnnouncements are the event ids of the server.started messages events.bus holds.
func (h *history) storedAnnouncements(ctx context.Context) (map[string]bool, error) {
	rows, err := queryRows[struct{ ID string }](ctx, h.door,
		"SELECT DISTINCT JSONExtractString(raw, 'event_id') AS ID FROM events.bus WHERE "+serverStartedLane+" FORMAT JSONEachRow")
	if err != nil {
		return nil, fmt.Errorf("read the stored %s messages: %w", startup.Subject, err)
	}
	stored := map[string]bool{}
	for _, row := range rows {
		stored[row.ID] = true
	}
	return stored, nil
}
