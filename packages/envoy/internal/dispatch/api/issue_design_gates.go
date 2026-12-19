package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An issue's design gates are the documents the Legion deployment's gate records on that issue,
// one per step it gates (design_gates, migration 20261110214252_issue_design_gates): `criteria`
// the Verification document, `spec` the primary document. A project's row says which steps a
// deployment gates at all (PUT /api/v1/projects/{key}/gated-steps, PATCH /api/v2/projects/{key}
// with gated_steps); this says which document each of those steps named on one issue, so
// Dispatch's `superseded_approval` advice prints a design-gate clause for a document a gate
// really records and stays quiet about every other document. A row of the retired `decisions`
// step, which a daemon of the release before wrote, stays until the root's pull request deletes
// it, and every read of the rows leaves it out.
//
// The write belongs to the deployment's daemon and to no person, which is why the route declares
// no personal scope — its declaration states no OAuthScopes: the daemon presents the
// credential the deployment configured, as it does on PUT /api/v1/projects/{key}/gated-steps,
// and such a credential holds no person scope. The shared token holds no scope at all, and the
// daemon's own broker token holds legion-status alone (brokerTokenActor), which no route's
// scope list names. Nothing is lost by letting a machine write it, because the record is what
// that deployment's gate did, not a choice a person makes here.
//
// The write appends no issue event and publishes nothing, whether the set changed or not. The
// record is the daemon's own fact about its own gate, so an event would feed the daemon's intake
// with facts it caused, and it would move the activity feed of every gated issue each time a
// daemon republished what Dispatch already holds. A change of the record is kept in
// design_gate_changes instead (writeDesignGates), which only the merge window's journal and GET
// /api/v2/design-gate-changes read.

// issueDesignGate is one step of an issue's gate: the step word, the document that step records,
// and Holds, whether the deployment's gate holds the issue's tree on that step. The step is one
// of model.GatedStepsKnown, or the retired `decisions`, which the write admits and drops. The
// route answers this shape, and the issue read carries it; the route takes issueDesignGateInput,
// the same fields read as a request.
//
// Holds is the daemon's answer and not Dispatch's: which steps a tree is gated on is the daemon's
// rule, and it is not the project's list alone, since a root's architect may register its
// Verification document as `criteria` beside a deployment whose list names `spec` and not
// `criteria`, and that row holds the tree. It is null for an entry that does not carry it, which
// is every entry a daemon older than the field publishes (design_gates.holds, migration
// 20261114020013_design_gates_holds), and the superseded-approval advice answers such a row by the
// project's list (supersededApprovalGates).
type issueDesignGate struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec"`
	ArtifactID string `json:"artifact_id"`
	Holds      *bool  `json:"holds"`
}

// issueDesignGates is the stored set the route answers: the issue and its gates in the order
// model.GatedStepsKnown names the steps, which is the order a gate runs them.
type issueDesignGates struct {
	Issue       string            `json:"issue"`
	Gates       []issueDesignGate `json:"gates"`
	Open        *bool             `json:"open"`
	PublishedAt *time.Time        `json:"published_at"`
}

// issueDesignGateInput is one entry of the body PUT /api/v1/issues/{key}/design-gates takes: an
// issueDesignGate as the daemon publishes it. It is a type of its own because a request body
// requires what its handler refuses the lack of, and a response the fields Go's marshaller always
// writes (openAPIRequestBodyTypes), and the two differ here: the route refuses an entry with no
// step or no document, and takes one with no holds, which every daemon older than the field
// publishes, and stores it as null.
type issueDesignGateInput struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec" required:"true"`
	ArtifactID string `json:"artifact_id" required:"true"`
	Holds      *bool  `json:"holds"`
}

// issueDesignGatesInput is the body PUT /api/v1/issues/{key}/design-gates takes. Gates is
// required, and a pointer for projectGatedStepsInput.Steps' reason: a body that names no list is
// refused (400 INVALID_ISSUE, putIssueDesignGates below) rather than read as the empty one, so a
// malformed publish cannot clear an issue's record, while an explicit `[]` is the publish that
// clears it.
type issueDesignGatesInput struct {
	Gates *[]issueDesignGateInput `json:"gates" required:"true"`
	Open  *bool                   `json:"open"`
	Actor *model.Actor            `json:"actor"`
}

// putIssueDesignGates publishes the documents an issue's design-gate steps record. The daemon
// sends the issue's whole set, so the transaction deletes the rows the body does not name and
// upserts the ones it does: the stored set is what was published and nothing older survives
// beside it. A list naming anything but the known steps is refused before the database's own
// check would raise, a step named twice is refused as the project's own publish refuses it (one
// record per step is all the gate keeps), and a gate naming no document is refused because the
// document is what the row is about. Each entry's holds is stored as it was given, and an entry
// that gives none is stored as null. A gate of the retired `decisions` step, which a daemon of the
// release before still publishes, is admitted and dropped, so the delete takes that issue's stored
// row of the step away.
func (s *server) putIssueDesignGates(w http.ResponseWriter, r *http.Request) {
	var input issueDesignGatesInput
	body, err := decodeJSONBody(r, &input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var fields map[string]jsonMember
	if err := json.Unmarshal(body, &fields); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	_, openPresent := fields["open"]
	// The actor is resolved as every write's is, so a caller that names none is turned away
	// here, and the publication records it.
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if input.Gates == nil {
		writeError(w, r, apicode.InvalidIssue, fmt.Sprintf(
			"gates is required: the document each design-gate step (%s) records on this issue, or [] for an issue whose gates record none",
			strings.Join(model.GatedStepsKnown, ", ")))
		return
	}
	gates, err := validDesignGates(r, *input.Gates)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	publication := designGatePublication{
		by: writer.actor, daemon: provesIssueDaemon(writer.credential, key), open: input.Open, openPresent: openPresent,
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	// The issue is read in the write's own transaction, under its owner's advisory lock, which
	// every writer of the issue takes (store.LockOwner): the lock and the read are one batch,
	// the read is a plain select in the statement after the lock, and the refusal and the write
	// decide on the same row (INFRA-636: while no earlier build is in the fleet, no row lock of an
	// owner table, which would give the transaction its id before the reads; beside an earlier
	// build LockOwnerAndRead also takes the issue's row, as that build's writers do). The lock is
	// exclusive and held to the commit, so a second publish of the same issue waits for it and the
	// two replace the set one after the other: the stored set is always one whole set, the set of
	// the one that finishes last (TestTwoDesignGatePublishesOfOneIssueAtOnceLeaveOneWholeSet). The
	// code is written here rather than taken from loadIssue, which answers the package's plain
	// NOT_FOUND: the daemon must tell a Dispatch that knows no such issue from a Dispatch that does
	// not serve this route at all, and that one answers the router's own `404 {"code":"NOT_FOUND"}`
	// (routes/router.go), which is the plain code loadIssue would give here too. The daemon ends a
	// publication on this code alone, so the two must differ: with loadIssue's code every
	// publication against a Dispatch older than the route would be dropped as a refusal no retry
	// repairs.
	var issue string
	if err := store.LockOwnerAndRead(r.Context(), tx, store.IssueOwner(r.PathValue("key")), `
		select key from issues where key = $1
	`, []any{r.PathValue("key")}, &issue); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, apicode.IssueNotFound, fmt.Sprintf("no issue %s", r.PathValue("key")))
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	var stored issueDesignGates
	stored.PublishedAt, stored.Open, err = writeDesignGates(r.Context(), tx, issue, gates, publication)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	stored.Issue, stored.Gates = issue, gates
	WriteJSON(w, http.StatusOK, stored)
}

// validDesignGates is a published set of design gates held to what design_gates keeps - each
// step one of model.GatedStepsKnown, named once, with the document it records - read as the
// gates the route answers (each entry's holds as it was given, nil where it gave none) and sorted
// into the order a reader gets the set back in, model.GatedStepsKnown's, whatever order the
// publish named the steps in: the rows are a set keyed by step, so the answer is sorted where a
// project's list is stored in the order it was published. A set it refuses is 400 INVALID_ISSUE.
// A gate of the retired `decisions` step, which a daemon of the release before still publishes,
// is admitted and dropped, so writeDesignGates' delete takes the issue's stored row of the step
// away. The answer is never nil, so an empty publish stays the publish that clears the set. Both
// versions' writes of the set read their body's entries here, PUT
// /api/v1/issues/{key}/design-gates and PATCH /api/v2/issues/{key}'s design_gates.
func validDesignGates(r *http.Request, published []issueDesignGateInput) ([]issueDesignGate, error) {
	gates, err := designGatesOf(published)
	if err != nil {
		return nil, err
	}
	for _, gate := range published {
		warnOfALoneCR(r, "artifact_id", gate.ArtifactID)
	}
	return gates, nil
}

// designGatesOf is validDesignGates' decision, which a capability check of a PATCH makes too
// (judgeIssuePatch): published as the set its write stores, or its 400 INVALID_ISSUE.
func designGatesOf(published []issueDesignGateInput) ([]issueDesignGate, error) {
	gates := make([]issueDesignGate, 0, len(published))
	for _, entry := range published {
		gates = append(gates, issueDesignGate(entry))
	}
	for index, gate := range gates {
		// kept for one release: steps-write-admits
		if gate.Step != retiredDecisionsStep && !slices.Contains(model.GatedStepsKnown, gate.Step) {
			return nil, errorf(apicode.InvalidIssue,
				"%q is not a design-gate step: gates names %s", gate.Step, strings.Join(model.GatedStepsKnown, ", "))
		}
		if slices.ContainsFunc(gates[:index], func(earlier issueDesignGate) bool { return earlier.Step == gate.Step }) {
			return nil, errorf(apicode.InvalidIssue,
				"%q is named twice: gates names each design-gate step once, with the one document that step records", gate.Step)
		}
		if gate.ArtifactID == "" {
			return nil, errorf(apicode.InvalidIssue,
				"%q names no document: artifact_id is the document that step's gate recorded", gate.Step)
		}
	}
	// kept for one release: steps-write-admits
	gates = slices.DeleteFunc(gates, func(gate issueDesignGate) bool { return gate.Step == retiredDecisionsStep })
	slices.SortFunc(gates, func(left, right issueDesignGate) int {
		return slices.Index(model.GatedStepsKnown, left.Step) - slices.Index(model.GatedStepsKnown, right.Step)
	})
	return gates, nil
}

type designGatePublication struct {
	by          model.Actor
	daemon      bool
	open        *bool
	openPresent bool
}

// writeDesignGates stores gates, a set validDesignGates holds, as the issue's whole set: the
// rows the set does not name are deleted and the ones it does upserted, so the stored set is
// what was published and nothing older survives beside it. It records the publication too, with
// its writer, and answers the stored publication's time and open. Both versions' writes of the
// set call it, PUT /api/v1/issues/{key}/design-gates and PATCH /api/v2/issues/{key}, whose body
// carries no open. Where the record it leaves (designGateRecord) differs from the one it found, it
// appends one design_gate_changes row. It reads the record it found first, which takes no
// transaction id, and then runs two statements, the delete and one insert of the publication that
// also upserts the named gates, appends the change and returns the stored publication, so the
// transaction holds its id for the delete, that statement and the commit alone
// (TestXidWindowRouteTable).
func writeDesignGates(ctx context.Context, tx pgx.Tx, issue string, gates []issueDesignGate, publication designGatePublication) (*time.Time, *bool, error) {
	found, err := readDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	left := designGateRecord{gates: gates, open: found.open, openPresent: found.openPresent}
	if publication.daemon {
		left.open, left.openPresent = publication.open, publication.openPresent
	}
	steps := make([]string, len(gates))
	documents := make([]string, len(gates))
	holds := make([]*bool, len(gates))
	for index, gate := range gates {
		steps[index] = gate.Step
		documents[index] = gate.ArtifactID
		holds[index] = gate.Holds
	}
	if _, err := tx.Exec(ctx, `
		delete from design_gates where issue = $1 and not (step = any($2::text[]))
	`, issue, steps); err != nil {
		return nil, nil, err
	}
	by, err := encodeJSON(publication.by)
	if err != nil {
		return nil, nil, err
	}
	args := []any{issue}
	var writes []string
	// The delete above stands for the publish that names no gate — the one that clears a record,
	// and the one the daemon sends for every issue a generation clear empties — so the gates'
	// insert is in the statement only when there is a row to write: an insert selecting from
	// empty arrays writes nothing and asks the database for it anyway. holds is written whatever
	// it was, null included: the publish is the whole of what the row says, so an entry that
	// carries no answer replaces the one an earlier publish gave rather than leaving it standing
	// beside a document it may not have been given for.
	if len(gates) > 0 {
		writes = append(writes, `gates as (
			insert into design_gates (issue, step, artifact_id, holds)
			select $1::text, published.step, published.artifact_id, published.holds
			from unnest($2::text[], $3::text[], $4::boolean[]) as published(step, artifact_id, holds)
			on conflict (issue, step) do update set artifact_id = excluded.artifact_id, holds = excluded.holds
		)`)
		args = append(args, steps, documents, holds)
	}
	// A daemon republishes what Dispatch already holds, so a change is a record its readers read
	// differently, and a republish of the same record appends nothing.
	if !left.equal(found) {
		writes = append(writes, `changed as (insert into design_gate_changes (issue) values ($1::text))`)
	}
	with := ""
	if len(writes) > 0 {
		with = "with " + strings.Join(writes, ", ") + "\n\t\t"
	}
	at := func(offset int) string { return fmt.Sprintf("$%d", len(args)+offset) }
	// The merge bot admits a head by the stored open (mergebotstore.DesignGate), and the verdict is
	// the daemon's gate's, so only the daemon's own broker token (provesIssueDaemon) writes it.
	// Anyone else's publication records one that carried no open where the issue has none, and
	// leaves a stored one, the daemon's closed verdict included, as it was: its conflict sets the
	// row to itself, which changes no column and returns the stored publication. The statement is
	// an insert, so its result shows the write, as the gates' upsert inside it writes.
	var statement string
	if publication.daemon {
		statement = with + `insert into design_gate_publications(issue,published_at,open,open_present,published_by)
		values($1,clock_timestamp(),` + at(1) + `::boolean,` + at(2) + `::boolean,` + at(3) + `)
		on conflict(issue) do update set published_at=excluded.published_at,open=excluded.open,open_present=excluded.open_present,published_by=excluded.published_by
		returning published_at, open`
		args = append(args, publication.open, publication.openPresent, by)
	} else {
		statement = with + `insert into design_gate_publications(issue,published_at,open,open_present,published_by)
		values($1,clock_timestamp(),null,false,` + at(1) + `)
		on conflict(issue) do update set issue=design_gate_publications.issue
		returning published_at, open`
		args = append(args, by)
	}
	var publishedAt time.Time
	var open *bool
	if err := tx.QueryRow(ctx, statement, args...).Scan(&publishedAt, &open); err != nil {
		return nil, nil, err
	}
	return &publishedAt, open, nil
}
