package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// A move of an issue to backlog, or the removal of its legion label, stops the issue and each
// issue below it by Dispatch's parent links, in any project; a return to todo starts them again
// (R36 of dispatch://INFRA-3570/spec). Dispatch tells each issue below that it stands under
// backlog by its ancestor_in_backlog (refs.AncestorInBacklogTerm), and a write that moves the bit
// appends an issue.updated naming it on each issue whose bit it moved (queueInheritedEvents).

// issueBacklogStateSelect reads, with no lock, whether the issue $1 stands in backlog and whether
// it carries the legion label: what decides whether a write crosses the backlog boundary
// (crossesBacklog) and so takes the dependency lock.
const issueBacklogStateSelect = `select status = 'backlog', exists (select 1 from unnest(labels) label where ` + legion.LabelSQL + `)
	from issues where key = $1`

// errBacklogMoved is an attempt's refusal of itself where the issue entered or left backlog, or
// gained or lost its legion label, between the read that chose the attempt's locks and its owner
// lock: writeIssue runs the attempt again from the issue as it then stands, at most
// backlogMoveAttempts times in all.
var errBacklogMoved = errors.New("the issue's backlog status or legion label moved under the write")

// backlogMoveAttempts bounds how many attempts writeIssue makes of one write whose issue keeps
// moving across the backlog boundary between an attempt's first read and its owner lock.
const backlogMoveAttempts = 3

// hasLegionLabel is whether labels hold the legion label in any ASCII case, as legion.LabelSQL
// matches it: strings.EqualFold folds no other letter into one of "legion". A label as a request
// sends it is matched without the spaces normalizeLabels trims.
func hasLegionLabel(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool {
		return strings.EqualFold(strings.TrimSpace(label), legion.Label)
	})
}

// crossesBacklog is whether a write of input, whose status is status, can change what stands
// stopped under backlog, on an issue that stands in backlog where inBacklog and carries the
// legion label where legionLabelled: a reparent, a status write into or out of backlog, and a
// label replacement that drops the label the issue carries.
func crossesBacklog(input updateIssueInput, status string, parentProvided, inBacklog, legionLabelled bool) bool {
	return parentProvided ||
		input.Status != nil && (status == "backlog" || inBacklog) ||
		input.Labels != nil && legionLabelled && !hasLegionLabel(*input.Labels)
}

// backlogStop is what a write that crosses the backlog boundary read under the dependency lock
// (readBacklogStop). Every such write holds that lock, so none of it moves before the write
// commits but the label, which a write of labels_add can add with no dependency lock; the write
// checks the issue's own two values again under its owner lock.
type backlogStop struct {
	// inBacklog and legionLabelled are the issue's own: whether it stands in backlog, and whether
	// it carries the legion label.
	inBacklog, legionLabelled bool
	// standsBefore is whether an ancestor of the issue stands in backlog under its present parent,
	// and standsAfter the same under the parent the write leaves it under.
	standsBefore, standsAfter bool
	// walk is each issue under the issue with no issue in backlog between the two, nearest first,
	// each after its parent, where the write starts or stops what stands under the issue, and none
	// where it leaves that as it stood: the chain each event's ancestors are read from. told is
	// those of them whose own stop the write moves (backlogTells), which it tells.
	walk, told []refs.IssueDescendant
}

// afterInBacklog is whether the issue stands in backlog once a write of input, whose status is
// status, has run: a removal of the legion label moves it there, a status write moves it where
// its status says, and any other write leaves it as it stands.
func (stop backlogStop) afterInBacklog(input updateIssueInput, status string) bool {
	switch {
	case input.Labels != nil && stop.legionLabelled && !hasLegionLabel(*input.Labels):
		return true
	case input.Status != nil:
		return status == "backlog"
	}
	return stop.inBacklog
}

// readBacklogStop reads, under the dependency lock, what a write of the issue key that crosses
// the backlog boundary stops or starts: the issue's own state, whether it stands under backlog
// before the write and after it, under parent where the write names one (parentProvided, nil for
// none), and the issues under it whose ancestor_in_backlog it moves. An issue no row holds answers
// nothing, and the read under the owner lock refuses the write.
func readBacklogStop(ctx context.Context, tx pgx.Tx, key string, input updateIssueInput, status string, parent *string, parentProvided bool) (backlogStop, error) {
	var stop backlogStop
	err := tx.QueryRow(ctx, `select i.status = 'backlog', exists (select 1 from unnest(i.labels) label where `+legion.LabelSQL+`),
		`+refs.AncestorInBacklogTerm("i.parent_key")+` from issues i where i.key = $1`, key).
		Scan(&stop.inBacklog, &stop.legionLabelled, &stop.standsBefore)
	if errors.Is(err, pgx.ErrNoRows) {
		return backlogStop{}, nil
	}
	if err != nil {
		return backlogStop{}, err
	}
	stop.standsAfter = stop.standsBefore
	if parentProvided {
		stop.standsAfter = false
		if parent != nil {
			if err := tx.QueryRow(ctx, `select `+refs.AncestorInBacklogTerm("$1::text"), *parent).Scan(&stop.standsAfter); err != nil {
				return backlogStop{}, err
			}
		}
	}
	// The issues under the issue stand stopped where it stands in backlog or under backlog, so
	// their ancestor_in_backlog moves only where that changes.
	if (stop.inBacklog || stop.standsBefore) == (stop.afterInBacklog(input, status) || stop.standsAfter) {
		return stop, nil
	}
	descendants, err := refs.IssueDescendantRows(ctx, tx, key)
	if err != nil {
		return backlogStop{}, err
	}
	stop.walk = standingOnlyUnder(key, descendants)
	for _, row := range stop.walk {
		if backlogTells(row) {
			stop.told = append(stop.told, row)
		}
	}
	return stop, nil
}

// standingOnlyUnder is each issue of descendants, the rows of refs.IssueDescendantRows from key,
// that has no issue in backlog between it and key: the issues whose ancestor_in_backlog follows
// key's own stop. An issue in backlog is among them, since key is above it, and the issues under
// it are not. A row that a raced reparent's cycle brings back is taken once.
func standingOnlyUnder(key string, descendants []refs.IssueDescendant) []refs.IssueDescendant {
	open := map[string]bool{key: true}
	taken := map[string]bool{key: true}
	below := make([]refs.IssueDescendant, 0, len(descendants))
	for _, row := range descendants {
		if taken[row.Key] || !open[row.Parent] {
			continue
		}
		taken[row.Key] = true
		below = append(below, row)
		if row.Status != "backlog" {
			open[row.Key] = true
		}
	}
	return below
}

// backlogTells is whether a write that starts or stops what stands under an issue tells row, an
// issue of standingOnlyUnder's, with an issue.updated naming ancestor_in_backlog: the issues in
// the workflow (todo, in_progress, testing, needs_review, retro), whose agents the stop ends or the
// return starts again. An issue in backlog, icebox, triage or done wants no agent whatever stands
// above it, and its own next status write carries the bit as it then stands.
func backlogTells(row refs.IssueDescendant) bool {
	switch row.Status {
	case "backlog", "icebox", model.IssueStatusTriage, "done":
		return false
	}
	return true
}

// refuseStopWriter refuses, 403 LEGION_STOP_WRITER, the writer of call where it may not stop or
// start the issue key of project through Dispatch backlog: a move to backlog, the removal of the
// legion label, or a reparent that puts the issue under backlog or takes it from there. Only an
// authorized person or the project's controller may (R36 and R38 of
// dispatch://INFRA-3570/spec): a credential that holds the person scope, whatever client sends it
// (a person's browser, a personal token, a person's sign-in on the dispatch command), and the
// session the project's Legion daemon published as its controller (controllerStopRole), whether
// or not the deployment grants that controller P0. Two writers beside them are not agents:
// Dispatch's own repair of the parent status rule (parentStatusFixWriter), and, where statusOnly
// (a move to backlog and nothing else), the marked status write (POST
// /api/v2/issues/{key}/status-writes) of the issue's own Legion daemon under its broker token,
// which is how a daemon of this release carries an earlier release's owner stop to backlog once.
// Every other writer is refused, an architect's, an implementer's, a pod's broker session without
// the person scope, another project's controller and a daemon's plain write among them.
//
// The rule holds in every Dispatch project, not only one a Legion daemon runs: the spec lists the
// workflow changes of R34 to R42 among the exceptions to "a project that changes nothing runs as
// today", and R38 says to enforce the same decision across all write paths in every project.
func refuseStopWriter(ctx context.Context, tx pgx.Tx, call issueWriteCall, project string, statusOnly bool) error {
	writer := call.writer
	switch {
	case writer.credential.Holds(model.ScopePerson):
		return nil
	case writer.credential == nil && writer.actor.Kind == parentStatusRuleActor.Kind && writer.actor.ID == parentStatusRuleActor.ID:
		return nil
	case statusOnly && call.writeID != "" && provesIssueDaemon(writer.credential, call.key):
		return nil
	}
	role, err := controllerStopRole(ctx, tx, writer, project)
	if err != nil {
		return err
	}
	if role == "" {
		return errorf(apicode.LegionStopWriter, "only a person or the project's controller moves %s to backlog, removes its legion label, or moves it under backlog or out from under it", call.key)
	}
	return nil
}
