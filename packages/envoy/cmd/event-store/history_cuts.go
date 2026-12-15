package main

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// cutMargin is added to every cut the bus gives: Postgres stamps a row's write and the stream a
// message's publish, each on its own clock. The copy refuses to start while the two disagree by
// more than half of it (checkSkew), so a row written before its message's publish is written before
// the cut.
const cutMargin = 10 * time.Minute

// The types of Dispatch's events of a step's write and of a plan's write, each published on its
// issue's lane under a subject that ends in its type.
const (
	stepRecorded = "step.recorded"
	planRecorded = "plan.recorded"
)

// The names a page binds its cuts by (historyTable.args), besides its key and its page's size.
const (
	// The cuts cutSources give, each the publish time of the oldest stored message on its subjects
	// plus cutMargin.
	dispatchLanesCut = "dispatch_lanes"
	stepRecordedCut  = "step_recorded"
	planRecordedCut  = "plan_recorded"
	// copyStartCut is the copy's start on Dispatch's clock: the cut of the rows no bus event
	// carries.
	copyStartCut = "copy_start"
	// observationProjects and observationCutTimes are legion_observations' cuts, a project's at the
	// same place in each (observationCuts).
	observationProjects = "observation_projects"
	observationCutTimes = "observation_cuts"
	// The whole reads whose rows the copy marks (wholeReads), a read's at the same place in each:
	// its project, its transaction, the first id of its rows, the stamp its rows carry, its time and
	// the time of the project's good whole read before it.
	wholeReadProjects = "whole_read_projects"
	wholeReadTxs      = "whole_read_txs"
	wholeReadFirstIDs = "whole_read_first_ids"
	wholeReadStamps   = "whole_read_stamps"
	wholeReadTimes    = "whole_read_times"
	wholeReadPrevious = "whole_read_previous"
)

// A cutSource is a set of subjects of events.bus the copy refuses to start without: while none of
// its messages is stored, the copy waits for one. lacking names, in the refusal, what it waits for.
type cutSource struct {
	name     string
	subjects string
	// cuts marks a source whose oldest stored message's publish time, plus cutMargin, is the cut a
	// page binds by name; every other source only gates the copy's start.
	cuts    bool
	lacking string
}

// natsMatch is the ClickHouse condition that a message's subject matches the NATS filter pattern,
// '*' one token and '>' the rest, as a NATS consumer's filter matches it.
func natsMatch(pattern string) string {
	expression := regexp.QuoteMeta(pattern)
	expression = strings.ReplaceAll(expression, `\*`, `[^.]+`)
	expression = strings.ReplaceAll(expression, ">", ".+")
	return "match(subject, " + clickHouseString("^"+expression+"$") + ")"
}

// clickHouseString is s as a ClickHouse string literal.
func clickHouseString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// dispatchLanes are the subjects Dispatch's outbox publishes its events on: an issue's lanes, a
// document's and a project's (outbox's envelope). Its other subjects, notifications.dispatch.server.started
// among them, carry no write of a table the copy reads.
var dispatchLanes = "(" + natsMatch(bus.DispatchTopicPrefix+"issue.>") + " OR " +
	natsMatch(bus.DispatchTopicPrefix+"document.>") + " OR " + natsMatch(bus.DispatchTopicPrefix+"project.>") + ")"

// stateLane is the daemons' state lane as Dispatch's intake filters it (legion's intake.go,
// stateSubject): a Legion deployment's token and then `.state`. The Legion family's other lanes,
// the wake reports, the hand-offs to a session and the controller's notices, carry no observation.
var stateLane = natsMatch(contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix)

// cutSources are the subjects the copy waits for, in the order the refusal and the log name them.
// Three of them cut a page's rows. The three capture families only gate the start, as the writer's
// stream carries each, and so does the state lane, which legion_observations is cut from per
// project (observationCuts).
var cutSources = []cutSource{
	{name: "legion_family", subjects: natsMatch(legionFamily), lacking: "message of " + legionFamily},
	{name: "dispatch_family", subjects: natsMatch(dispatchFamily), lacking: "message of " + dispatchFamily},
	{name: "github_family", subjects: natsMatch(githubFamily), lacking: "message of " + githubFamily},
	{name: "state_lane", subjects: stateLane,
		lacking: "state message (" + contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix + "), which cuts legion_observations"},
	{name: dispatchLanesCut, subjects: dispatchLanes, cuts: true,
		lacking: "message on Dispatch's issue, document or project lanes, which cut the event log, the handoffs and the versions"},
	{name: stepRecordedCut, subjects: natsMatch(bus.DispatchTopicPrefix+"issue.>") + " AND endsWith(subject, '." + stepRecorded + "')", cuts: true,
		lacking: stepRecorded + ", Dispatch's event of a step's write, which cuts the step nodes and tuples"},
	{name: planRecordedCut, subjects: natsMatch(bus.DispatchTopicPrefix+"issue.>") + " AND endsWith(subject, '." + planRecorded + "')", cuts: true,
		lacking: planRecorded + ", Dispatch's event of a plan's write, which cuts the plan nodes and tuples"},
}

// cuts reads, for each of cutSources, the publish time of the oldest message events.bus holds on
// its subjects, in one scan of the stream's subjects and publish times. It answers the cut of each
// source that cuts, that time plus cutMargin rounded up to the microsecond Postgres keeps, by name,
// and refuses while any source holds no message, naming each such.
func (h *history) cuts(ctx context.Context) (map[string]any, error) {
	var columns []string
	for _, source := range cutSources {
		columns = append(columns, fmt.Sprintf("toString(toUnixTimestamp64Nano(minIf(published_at, %s))) AS `%s`, toString(countIf(%s)) AS `%s_count`",
			source.subjects, source.name, source.subjects, source.name))
	}
	rows, err := queryRows[map[string]string](ctx, h.door, "SELECT "+strings.Join(columns, ", ")+" FROM events.bus FORMAT JSONEachRow")
	if err != nil || len(rows) != 1 {
		return nil, fmt.Errorf("read the oldest stored message of each cut's subjects: %d rows, %w", len(rows), err)
	}
	bound := map[string]any{}
	var lacking []string
	for _, source := range cutSources {
		if rows[0][source.name+"_count"] == "0" {
			lacking = append(lacking, source.lacking)
			continue
		}
		oldest, err := nanoseconds(rows[0][source.name])
		if err != nil {
			return nil, fmt.Errorf("read the oldest stored message of %s: %w", source.name, err)
		}
		if !source.cuts {
			slog.Info("history start gate", "of", source.name, "oldest_published", oldest.Format(time.RFC3339Nano))
			continue
		}
		cut := microsecondAfter(oldest.Add(cutMargin))
		bound[source.name] = cut
		slog.Info("history cut", "of", source.name, "oldest_published", oldest.Format(time.RFC3339Nano), "cut", cut.Format(time.RFC3339Nano))
	}
	if len(lacking) > 0 {
		return nil, fmt.Errorf("events.bus holds no %s: each is the oldest such message the writer stored, so the copy starts once the writer has stored one of each", strings.Join(lacking, "; no "))
	}
	return bound, nil
}

// checkSkew reads the publish time of the newest message events.bus holds and, right after it,
// Dispatch's clock, and refuses to start while they are more than half the margin apart: either
// the two clocks disagree that much or the writer has stored nothing that recent, and a cut is
// then no longer the time it names on Dispatch's clock. It answers Dispatch's clock, the copy's
// start.
func (h *history) checkSkew(ctx context.Context, db *dispatchDB) (time.Time, error) {
	rows, err := queryRows[struct{ Newest string }](ctx, h.door, "SELECT toString(toUnixTimestamp64Nano(max(published_at))) AS newest FROM events.bus FORMAT JSONEachRow")
	if err != nil || len(rows) != 1 {
		return time.Time{}, fmt.Errorf("read the newest stored message: %d rows, %w", len(rows), err)
	}
	newest, err := nanoseconds(rows[0].Newest)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the newest stored message: %w", err)
	}
	now, err := dispatchRead(ctx, db, func(rows pgx.Rows) (time.Time, error) { return pgx.CollectExactlyOneRow(rows, pgx.RowTo[time.Time]) },
		"SELECT clock_timestamp()")
	if err != nil {
		return time.Time{}, fmt.Errorf("read Dispatch's clock: %w", err)
	}
	now = now.UTC()
	skew := now.Sub(newest)
	slog.Info("history clocks", "dispatch_now", now.Format(time.RFC3339Nano), "newest_published", newest.Format(time.RFC3339Nano), "skew", skew)
	if skew.Abs() > cutMargin/2 {
		return time.Time{}, fmt.Errorf("the newest message events.bus holds was published at %s and Dispatch's clock reads %s, %s apart, more than half the %s margin: "+
			"the stream's clock and Dispatch's disagree, or the writer has stored nothing lately, so the copy refuses to start",
			newest.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), skew.Abs(), cutMargin)
	}
	return now, nil
}
