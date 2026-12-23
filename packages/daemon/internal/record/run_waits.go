package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// RunWait is the declaration on one stored run. Its row supplies the run, task, role and claim.
// TakenEntry and TakenDelivery identify the work the session had taken at declaration time.
// An end stays on that row until the next declaration replaces it.
type RunWait struct {
	ID            string     `json:"id"`
	WaitingOn     string     `json:"waitingOn"`
	WakeAt        time.Time  `json:"wakeAt"`
	DeclaredAt    time.Time  `json:"declaredAt"`
	Session       string     `json:"session"`
	TakenEntry    int64      `json:"takenEntry"`
	TakenDelivery string     `json:"takenDelivery,omitempty"`
	EndedAt       *time.Time `json:"endedAt,omitempty"`
	EndCause      string     `json:"endCause,omitempty"`
	EndedBy       string     `json:"endedBy,omitempty"`
}

// PutRunWait replaces the declaration on the exact stored open run owned by token. Admission reads
// the declaration (LineFacts.DeclaredWaits), so the write owes a pass (RecordsWritten).
func (s *Postgres) PutRunWait(ctx context.Context, tx pgx.Tx, ref StepRef, token claim.Token, wait RunWait) error {
	if ref.zero() {
		return fmt.Errorf("declare a wait: %w", errNoRun)
	}
	if token == "" || wait.ID == "" || wait.Session == "" {
		return errors.New("a run wait needs its claim, id and session")
	}
	body, err := json.Marshal(wait)
	if err != nil {
		return fmt.Errorf("encode the wait of %s: %w", ref.describe(), err)
	}
	written, err := tx.Exec(ctx, `update step_starts set declared_wait = $8
		where `+runKey+` and run = 'open' and claim = $7`, ref.keyArgs(string(token), body)...)
	if err != nil {
		return fmt.Errorf("declare the wait of %s: %w", ref.describe(), err)
	}
	if written.RowsAffected() != 1 {
		return fmt.Errorf("declare the wait of %s: the claim no longer owns that open run", ref.describe())
	}
	noteRowsWritten(ctx, written)
	return nil
}

// EndRunWait ends only id on ref. A late end cannot cancel its replacement. The end owes a pass, as
// the declaration does (PutRunWait), so admission can restore the row on the current run's permit.
func (s *Postgres) EndRunWait(ctx context.Context, tx pgx.Tx, ref StepRef, id, cause, by string, at time.Time) (bool, error) {
	if ref.zero() {
		return false, fmt.Errorf("end a wait: %w", errNoRun)
	}
	if id == "" || cause == "" || by == "" {
		return false, errors.New("a wait end needs its id, cause and source")
	}
	written, err := tx.Exec(ctx, `update step_starts set declared_wait = declared_wait ||
		jsonb_build_object('endedAt', $8::timestamptz, 'endCause', $9::text, 'endedBy', $10::text)
		where `+runKey+` and declared_wait->>'id' = $7 and not (declared_wait ? 'endedAt')`,
		ref.keyArgs(id, at.UTC(), cause, by)...)
	if err != nil {
		return false, fmt.Errorf("end the wait of %s: %w", ref.describe(), err)
	}
	noteIssueRecordRowsWritten(ctx, written, ref.Issue())
	return written.RowsAffected() == 1, nil
}

// RunOfWait resolves a wait's timer, and a send guard's check of a wait id, to the stored run that
// owns that id. A news report reads its wait by its claim as well (RunOfClaimWait).
func (s *Postgres) RunOfWait(ctx context.Context, tx pgx.Tx, issue, id string) (Run, bool, error) {
	if issue == "" || id == "" {
		return Run{}, false, errors.New("read a wait: its issue and id are required")
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+`
		from step_starts where issue = $1 and declared_wait->>'id' = $2`, issue, id))
	if err != nil {
		return Run{}, false, fmt.Errorf("read wait %s of %s: %w", id, issue, err)
	}
	return run, found, nil
}

// RunOfClaimWait resolves a news report to the stored run of issue whose claim is token and whose
// wait id is id, the whole id: the run of another claim is never the one it reads, whatever either
// id holds; a report that names no claim reads no run. A timer names its wait by the id alone
// (RunOfWait).
func (s *Postgres) RunOfClaimWait(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, id string) (Run, bool, error) {
	if issue == "" || id == "" {
		return Run{}, false, errors.New("read a reported wait: its issue and id are required")
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+`
		from step_starts where issue = $1 and claim = $2 and declared_wait->>'id' = $3`, issue, string(token), id))
	if err != nil {
		return Run{}, false, fmt.Errorf("read wait %s of %s on %s: %w", id, token, issue, err)
	}
	return run, found, nil
}

// WaitingRuns reads declarations with no recorded end, including runs that have since ended.
// The reconciler decides their current standing and records each end in the fact transaction.
func (s *Postgres) WaitingRuns(ctx context.Context, tx pgx.Tx, project string) ([]Run, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	runs, err := queryRuns(ctx, tx, `select `+string(runColumns)+` from step_starts
		where declared_wait is not null and not (declared_wait ? 'endedAt')
		and issue in (select key from issues where project = $1)
		order by issue, task, kind, place, starts`, project)
	if err != nil {
		return nil, fmt.Errorf("read the waits of %s: %w", project, err)
	}
	return runs, nil
}

// WaitEndCause reads whether run still owns its open phase and declaring session.
// A same-session relaunch, release or update round changes none of these terms. The retro of no
// phase is judged on its own run (RetroOfNoPhase): it moves the issue nowhere and holds neither
// the merge nor the close, so neither the issue's standing nor its task's place at the merge
// ends its wait.
func WaitEndCause(ctx context.Context, records Store, tx pgx.Tx, issue Issue, run Run) (string, error) {
	if run.Mark != RunOpen {
		return "run ended", nil
	}
	if run.Ref.Generation() != issue.Generation {
		return "new generation", nil
	}
	ownRun, err := RetroOfNoPhase(ctx, records, tx, run)
	if err != nil {
		return "", err
	}
	if !ownRun {
		if cause, err := phaseWaitEndCause(ctx, records, tx, issue, run); err != nil || cause != "" {
			return cause, err
		}
	}
	rows, err := records.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	row, _ := StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Place().Place)
	if row.Completed() {
		return "completed", nil
	}
	session, _, err := records.ClaimSession(ctx, tx, run.Claim)
	if err != nil {
		return "", err
	}
	if run.Wait != nil && session != run.Wait.Session {
		return "fresh session", nil
	}
	return "", nil
}

// phaseWaitEndCause is the part of WaitEndCause that reads where the issue and the run's task
// stand: the issue in the workflow, its tree neither closed nor lingering, and the run's step
// open at its phase with its task neither held nor stopped (StepStands).
func phaseWaitEndCause(ctx context.Context, records Store, tx pgx.Tx, issue Issue, run Run) (string, error) {
	if !InWorkflow(issue) {
		return "left the workflow", nil
	}
	root := &issue
	if issue.Tree != issue.Key {
		var err error
		root, err = records.Issue(ctx, tx, issue.Tree)
		if err != nil {
			return "", err
		}
	}
	if root == nil || root.Lingers() {
		return "tree closed or lingers", nil
	}
	at, known := run.Phase()
	if !known {
		return "run has no working phase", nil
	}
	stands, err := records.StepStands(ctx, tx, issue.Key, issue.Generation, run.Claim, at)
	if err != nil {
		return "", err
	}
	if !stands {
		return "step no longer open", nil
	}
	return "", nil
}

// RetroOfNoPhase is whether run is the step run of the open retro of no phase of its run, beside
// the merge or after the close (RunRetro.Open), worked by that retro's agent: a retro run whose
// claim is the agent the retro opened for. It reads the retro of the run's own issue and
// generation; the run's task is the task that merges, whose retro it is.
func RetroOfNoPhase(ctx context.Context, records Store, tx pgx.Tx, run Run) (bool, error) {
	if run.Ref.Kind() != PlaceRetro {
		return false, nil
	}
	retro, err := records.RunRetro(ctx, tx, run.Ref.Issue(), run.Ref.Generation())
	if err != nil || retro == nil {
		return false, err
	}
	return retro.Open() && retro.Agent == run.Claim, nil
}
