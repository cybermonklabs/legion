package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// HoldClass is the actor class whose deliberate stop a claim hold keeps: an operator may consume
// a hold of either class, the controller only a controller's.
type HoldClass string

const (
	HoldByOperator   HoldClass = "operator"
	HoldByController HoldClass = "controller"
)

// ClaimHold is a claim's deliberate stop that the upgrade conversion kept, with the identity the
// claim had when it was captured. No start of the claim runs while its hold stands.
type ClaimHold struct {
	ID              int64
	ConversionID    string
	Token           claim.Token
	Class           HoldClass
	Project         string
	Tree            string
	Issue           string
	Role            claim.Role
	TreeEpoch       int64
	ClaimGeneration int64
	IssueGeneration *int64
	Session         string
	Incarnation     string
	Entry           *int64
	DeliveryID      string
	OwedStartRow    int64
	Reason          string
	HeldAt          time.Time
}

// PersonHold is a task's, or with no task an issue's own phase's, wait for a person that the
// upgrade conversion kept. No launch of that task, or of the issue, runs while it stands.
type PersonHold struct {
	ID           int64
	ConversionID string
	Issue        string
	Generation   uint64
	PlanVersion  int64
	Task         string
	HoldReason   string
	WaitsFor     string
	HeldAt       time.Time
}

const claimHoldColumns = `id, conversion_id::text, token, class, project, tree, issue, role, tree_epoch, claim_generation,
	issue_generation, session, incarnation, entry, coalesce(delivery_id, ''), coalesce(owed_start_row, 0), reason, held_at`

func scanClaimHold(row pgx.Row) (ClaimHold, error) {
	var h ClaimHold
	var token, class, role string
	err := row.Scan(&h.ID, &h.ConversionID, &token, &class, &h.Project, &h.Tree, &h.Issue, &role, &h.TreeEpoch, &h.ClaimGeneration,
		&h.IssueGeneration, &h.Session, &h.Incarnation, &h.Entry, &h.DeliveryID, &h.OwedStartRow, &h.Reason, &h.HeldAt)
	h.Token, h.Class, h.Role = claim.Token(token), HoldClass(class), claim.Role(role)
	return h, err
}

// StandingClaimHoldsTx reads the unconsumed hold of each of tokens that has one.
func StandingClaimHoldsTx(ctx context.Context, tx pgx.Tx, tokens []claim.Token) (map[claim.Token]ClaimHold, error) {
	names := make([]string, len(tokens))
	for i, token := range tokens {
		names[i] = string(token)
	}
	rows, err := tx.Query(ctx, `select `+claimHoldColumns+` from claim_holds
		where token = any($1::text[]) and consumed_at is null order by token`, names)
	if err != nil {
		return nil, fmt.Errorf("read the standing holds of %d claims: %w", len(tokens), err)
	}
	defer rows.Close()
	holds := map[claim.Token]ClaimHold{}
	for rows.Next() {
		hold, err := scanClaimHold(rows)
		if err != nil {
			return nil, fmt.Errorf("read the standing holds of %d claims: %w", len(tokens), err)
		}
		holds[hold.Token] = hold
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the standing holds of %d claims: %w", len(tokens), err)
	}
	return holds, nil
}

// StandingPersonHoldsTx reads the unconsumed person holds of issue at generation, its tasks' and
// its own (Task ""), in task order.
func StandingPersonHoldsTx(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]PersonHold, error) {
	rows, err := tx.Query(ctx, `select id, conversion_id::text, issue, generation, plan_version, task, hold_reason, waits_for, held_at
		from person_holds where issue = $1 and generation = $2 and consumed_at is null order by task collate "C"`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read the standing person holds of %s: %w", issue, err)
	}
	defer rows.Close()
	var holds []PersonHold
	for rows.Next() {
		var h PersonHold
		var gen int64
		if err := rows.Scan(&h.ID, &h.ConversionID, &h.Issue, &gen, &h.PlanVersion, &h.Task, &h.HoldReason, &h.WaitsFor, &h.HeldAt); err != nil {
			return nil, fmt.Errorf("read the standing person holds of %s: %w", issue, err)
		}
		h.Generation = uint64(gen)
		holds = append(holds, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the standing person holds of %s: %w", issue, err)
	}
	return holds, nil
}

// ErrClaimNotHeld is the answer to a consumption of a claim no hold of the upgrade repair ever
// stood on.
var ErrClaimNotHeld = errors.New("no hold of the upgrade repair stands on the claim")

// HoldAuthorityError refuses an actor without authority over the hold's class: an operator
// consumes either class, the controller only a controller's.
type HoldAuthorityError struct {
	Hold ClaimHold
	By   HoldClass
}

func (e *HoldAuthorityError) Error() string {
	return fmt.Sprintf("%s is held by %s, of conversion %s, and %s does not consume a hold of that class",
		e.Hold.Token, e.Hold.Class, e.Hold.ConversionID, e.By)
}

// HoldStaleError refuses a consumption whose claim or issue is no longer the one the hold
// captured, so no launch of it is the launch the hold holds.
type HoldStaleError struct {
	Hold ClaimHold
	Of   string
	Held string
	Now  string
}

func (e *HoldStaleError) Error() string {
	return fmt.Sprintf("the hold of %s captured %s %s, and the store holds %s now",
		e.Hold.Token, e.Of, e.Held, e.Now)
}

// ConsumeClaimHoldRequest is one actor's consumption of the standing hold of a claim. A held
// issue still stands when pods.Standing.InWorkflow answers true with OutOfWorkflow; record owns
// the out-of-workflow statuses, so the caller gives OutOfWorkflow (record.OutOfWorkflow).
type ConsumeClaimHoldRequest struct {
	Token         claim.Token
	By            HoldClass
	Session       string
	ConsumptionID string
	OutOfWorkflow func(status string) bool
}

// ClaimHoldConsumption is the consumption a hold carries. Consumed is false when an earlier
// consumption had already taken the hold, and By, Session, ConsumptionID and At are that one's.
type ClaimHoldConsumption struct {
	Hold          ClaimHold
	Consumed      bool
	By            HoldClass
	Session       string
	ConsumptionID string
	At            time.Time
}

// ConsumeClaimHold takes the claim's standing hold in one transaction that locks the hold row,
// then refuses an actor without authority over its class, an issue whose generation moved or that
// has left the workflow, and an identity the claim no longer has. A claim that runs a process
// incarnation the hold did not capture has moved; one that runs none, as the conversion that
// queued it left it, has not. A worker's hold that captured a run key has moved when the claim's
// run at its issue's generation, its open run first, else its latest, is another run or none; a
// hold that captured none compares no run. A consumption ID that a consumed hold of the claim
// already carries, from any conversion, answers that consumption and takes no later hold. It
// writes no start: the launch the hold held is let out by the machine's ConsumeHold event.
func ConsumeClaimHold(ctx context.Context, pool TxPool, req ConsumeClaimHoldRequest) (ClaimHoldConsumption, error) {
	var taken ClaimHoldConsumption
	if req.ConsumptionID == "" {
		return taken, fmt.Errorf("consume the hold of %s: the request names no consumption id", req.Token)
	}
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		taken, err = consumeClaimHoldTx(ctx, tx, req)
		return err
	})
	return taken, err
}

func consumeClaimHoldTx(ctx context.Context, tx pgx.Tx, req ConsumeClaimHoldRequest) (ClaimHoldConsumption, error) {
	var taken ClaimHoldConsumption
	var id int64
	var at *time.Time
	var by, session, consumption string
	err := tx.QueryRow(ctx, `select id, consumed_at, coalesce(consumed_by, ''), coalesce(consumed_by_session, ''),
		coalesce(consumption_id, '') from claim_holds where token = $1
		order by coalesce(consumption_id = $2, false) desc, id desc limit 1 for update`,
		string(req.Token), req.ConsumptionID).Scan(&id, &at, &by, &session, &consumption)
	if errors.Is(err, pgx.ErrNoRows) {
		return taken, fmt.Errorf("consume the hold of %s: %w", req.Token, ErrClaimNotHeld)
	}
	if err != nil {
		return taken, fmt.Errorf("read the hold of %s: %w", req.Token, err)
	}
	hold, err := scanClaimHold(tx.QueryRow(ctx, `select `+claimHoldColumns+` from claim_holds where id = $1`, id))
	if err != nil {
		return taken, fmt.Errorf("read the hold of %s: %w", req.Token, err)
	}
	taken.Hold = hold
	if at != nil {
		taken.By, taken.Session, taken.ConsumptionID, taken.At = HoldClass(by), session, consumption, *at
		return taken, nil
	}
	if req.By != HoldByOperator && !(req.By == HoldByController && hold.Class == HoldByController) {
		return taken, &HoldAuthorityError{Hold: hold, By: req.By}
	}
	if err := holdIssueStands(ctx, tx, hold, req.OutOfWorkflow); err != nil {
		return taken, err
	}
	if err := holdIdentityStands(ctx, tx, hold); err != nil {
		return taken, err
	}
	var consumedAt time.Time
	if err := tx.QueryRow(ctx, `update claim_holds set consumed_at = now(), consumed_by = $2, consumed_by_session = $3,
		consumption_id = $4 where id = $1 and consumed_at is null returning consumed_at`,
		id, string(req.By), req.Session, req.ConsumptionID).Scan(&consumedAt); err != nil {
		return taken, fmt.Errorf("consume the hold of %s: %w", req.Token, err)
	}
	taken.Consumed, taken.By, taken.Session, taken.ConsumptionID, taken.At =
		true, req.By, req.Session, req.ConsumptionID, consumedAt
	return taken, nil
}

func holdIssueStands(ctx context.Context, tx pgx.Tx, hold ClaimHold, outOfWorkflow func(status string) bool) error {
	if hold.Issue == "" {
		return nil
	}
	if outOfWorkflow == nil {
		return fmt.Errorf("consume the hold of %s: the request names no reader of the statuses out of the workflow", hold.Token)
	}
	capturedNone := hold.IssueGeneration == nil || *hold.IssueGeneration == 0
	var generation int64
	var issuePhase, status string
	err := tx.QueryRow(ctx, `select generation, phase, status from issues where key = $1`, hold.Issue).
		Scan(&generation, &issuePhase, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		if capturedNone {
			return nil
		}
		return &HoldStaleError{Hold: hold, Of: "the issue", Held: hold.Issue, Now: "no issue of that key"}
	}
	if err != nil {
		return fmt.Errorf("read the issue of the hold of %s: %w", hold.Token, err)
	}
	if capturedNone {
		return &HoldStaleError{Hold: hold, Of: "the issue", Held: "no issue of the key " + hold.Issue,
			Now: "the issue at generation " + strconv.FormatInt(generation, 10)}
	}
	if *hold.IssueGeneration != generation {
		return &HoldStaleError{Hold: hold, Of: "the generation of " + hold.Issue,
			Held: strconv.FormatInt(*hold.IssueGeneration, 10), Now: strconv.FormatInt(generation, 10)}
	}
	if !(pods.Standing{Phase: phase.Phase(issuePhase), Status: status}).InWorkflow(outOfWorkflow) {
		return &HoldStaleError{Hold: hold, Of: "the place of " + hold.Issue + " in the workflow",
			Held: "a workflow issue", Now: issuePhase + "/" + status}
	}
	return nil
}

const claimRunKeyNow = `(select jsonb_build_object('issue', r.issue, 'generation', r.generation, 'task', r.task,
		'kind', r.kind, 'place', r.place, 'starts', r.starts)
	from retained_runs r
	where r.issue = c.issue and r.claim = c.token
		and r.generation = (select i.generation from issues i where i.key = c.issue)
	order by r.run = 'open' desc, r.started_at desc nulls last, r.starts desc, r.task, r.kind, r.place
	limit 1)`

func holdIdentityStands(ctx context.Context, tx pgx.Tx, hold ClaimHold) error {
	var tree, incarnation, delivery, heldRun, runNow string
	var treeEpoch, generation, servedEntry int64
	var runStands bool
	err := tx.QueryRow(ctx, `select c.tree, c.tree_epoch, c.generation, c.served_entry, coalesce(c.locator->>'incarnation', ''),
		coalesce(d.delivery_id, ''), coalesce(h.run_key = run.key, h.run_key is null), coalesce(h.run_key::text, ''),
		coalesce(run.key::text, '')
		from claims c left join pending_task_deliveries d on d.claim_token = c.token
		cross join lateral (select `+claimRunKeyNow+` as key) run
		left join claim_holds h on h.id = $2
		where c.token = $1`, string(hold.Token), hold.ID).
		Scan(&tree, &treeEpoch, &generation, &servedEntry, &incarnation, &delivery, &runStands, &heldRun, &runNow)
	if errors.Is(err, pgx.ErrNoRows) {
		return &HoldStaleError{Hold: hold, Of: "the claim", Held: string(hold.Token), Now: "no claim of that token"}
	}
	if err != nil {
		return fmt.Errorf("read the claim of the hold of %s: %w", hold.Token, err)
	}
	if claim.IsController(hold.Role, hold.Issue, hold.Tree) {
		if hold.Tree != tree {
			return &HoldStaleError{Hold: hold, Of: "the tree", Held: hold.Tree, Now: tree}
		}
		return heldIncarnationStands(hold, incarnation)
	}
	if hold.TreeEpoch != treeEpoch {
		return &HoldStaleError{Hold: hold, Of: "the tree epoch",
			Held: strconv.FormatInt(hold.TreeEpoch, 10), Now: strconv.FormatInt(treeEpoch, 10)}
	}
	if hold.ClaimGeneration != generation {
		return &HoldStaleError{Hold: hold, Of: "the claim generation",
			Held: strconv.FormatInt(hold.ClaimGeneration, 10), Now: strconv.FormatInt(generation, 10)}
	}
	if !runStands {
		return &HoldStaleError{Hold: hold, Of: "the run", Held: heldRun, Now: orNoneHeld(runNow)}
	}
	if hold.Entry != nil && *hold.Entry != servedEntry {
		return &HoldStaleError{Hold: hold, Of: "the entry",
			Held: strconv.FormatInt(*hold.Entry, 10), Now: strconv.FormatInt(servedEntry, 10)}
	}
	if hold.DeliveryID != "" && hold.DeliveryID != delivery {
		return &HoldStaleError{Hold: hold, Of: "the delivery", Held: hold.DeliveryID, Now: orNoneHeld(delivery)}
	}
	return heldIncarnationStands(hold, incarnation)
}

func heldIncarnationStands(hold ClaimHold, incarnation string) error {
	if incarnation == "" || hold.Incarnation == incarnation {
		return nil
	}
	return &HoldStaleError{Hold: hold, Of: "the incarnation", Held: orNoneHeld(hold.Incarnation), Now: incarnation}
}

func orNoneHeld(value string) string {
	if value == "" {
		return "none"
	}
	return value
}

// OwedHoldLaunch is a claim whose newest hold a consumption took while the claim, queued, has
// not launched since: the consumption committed and the launch it lets out was not made. Hold is
// that hold and Generation the claim generation it captured. Stale is the reason the claim's
// issue no longer stands as the consumption found it, so the launch is not owed; nil when it
// stands.
type OwedHoldLaunch struct {
	Token      claim.Token
	By         HoldClass
	Hold       int64
	Generation int64
	Stale      error
}

// OwedHoldLaunches reads each claim that a hold's consumption owes a launch: its newest hold is
// consumed, and the claim is queued with no process at the generation the hold captured, which
// every launch raises. It checks each claim's issue with the consumption's rule, outOfWorkflow.
func OwedHoldLaunches(ctx context.Context, pool TxPool, outOfWorkflow func(status string) bool) ([]OwedHoldLaunch, error) {
	var owed []OwedHoldLaunch
	err := TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		owed = nil
		rows, err := tx.Query(ctx, `select h.id, h.consumed_by from claim_holds h join claims c on c.token = h.token
			where h.consumed_at is not null and h.id = (select max(l.id) from claim_holds l where l.token = h.token)
				and c.state = 'queued' and c.locator is null and not c.over and c.generation = h.claim_generation
			order by h.token`)
		if err != nil {
			return err
		}
		type consumed struct {
			id int64
			by string
		}
		taken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (consumed, error) {
			var c consumed
			err := row.Scan(&c.id, &c.by)
			return c, err
		})
		if err != nil {
			return err
		}
		for _, c := range taken {
			hold, err := scanClaimHold(tx.QueryRow(ctx, `select `+claimHoldColumns+` from claim_holds where id = $1`, c.id))
			if err != nil {
				return err
			}
			launch := OwedHoldLaunch{Token: hold.Token, By: HoldClass(c.by), Hold: hold.ID, Generation: hold.ClaimGeneration}
			if err := holdIssueStands(ctx, tx, hold, outOfWorkflow); err != nil {
				var stale *HoldStaleError
				if !errors.As(err, &stale) {
					return err
				}
				launch.Stale = err
			}
			owed = append(owed, launch)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the launches consumed holds owe: %w", err)
	}
	return owed, nil
}
