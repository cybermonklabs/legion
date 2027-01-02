package record

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func keptCounts(row, owner string) string {
	return `(` + row + `.claimed_by is null or not exists (
		select 1 from outbox claimer join issues claimed on claimed.key = claimer.issue
		where claimer.id = ` + row + `.claimed_by and claimed.tree = ` + owner + `.tree))
		and (` + row + `.held_by_claim is null or not exists (
		select 1 from claims holder join pending_task_deliveries held on held.claim_token = holder.token
		where holder.token = ` + row + `.held_by_claim and held.delivery_id = ` + row + `.held_by_delivery
		and held.confirmed_at is null and holder.tree = ` + owner + `.tree))`
}

var (
	keptNameable     = builtSQL(keptCounts("kept", "owner"))
	approvalNameable = builtSQL(keptCounts("readmitted_approvals", "owner"))
)

func (s *Postgres) AddParkedDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error {
	return s.keepDecision(ctx, tx, decision, true)
}

// OweDecisionAgain keeps a decision that a catch-up told and nobody read. Where the same decision is
// kept again already, it stays as it is, with the row that claims it or the start that holds it.
func (s *Postgres) OweDecisionAgain(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error {
	return s.keepDecision(ctx, tx, decision, false)
}

func (s *Postgres) keepDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision, anew bool) error {
	reopened, err := KeptDecisionTakenBack(ctx, tx, s, decision.Mark())
	if err != nil || reopened {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version)
		values ($1, $2, $3, $4, $5, nullif($6::bigint, 0), $7, nullif($8::integer, 0))
		on conflict (issue, ref) do update set decision = excluded.decision, actor = excluded.actor,
		at = excluded.at, seq = excluded.seq, artifact = excluded.artifact, version = excluded.version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null
		where case when parked_decisions.seq is not null and excluded.seq is not null
			and excluded.decision in ($10, $11, $12)
		then parked_decisions.seq < excluded.seq or ($9 and parked_decisions.seq = excluded.seq)
		else parked_decisions.at < excluded.at or ($9 and parked_decisions.at = excluded.at) end`,
		decision.Issue, decision.Ref, string(decision.Decision), decision.Actor, decision.At, decision.Seq,
		decision.Artifact, decision.Version, anew, DecisionAskAnswered, DecisionAskResolved, DecisionAskReply); err != nil {
		return fmt.Errorf("keep the decision %s on %s: %w", decision.Ref, decision.Issue, err)
	}
	return nil
}

const keptAskReopenedSource = "kept-ask-reopened:"

const (
	keptApprovalGivenSource        = "kept-approval-given"
	approvalWithdrawnSource        = "approval-withdrawn"
	approvalAnswerSource           = "approval-answer"
	carriedApprovalWithdrawnSource = "carried-approval-withdrawn"
)

func (s *Postgres) ForgetReopenedAsk(ctx context.Context, tx pgx.Tx, issue, ref string, opened EventMark, answerAt *time.Time) (DecisionKind, error) {
	if opened.Seq <= 0 && opened.At.IsZero() && answerAt == nil {
		return "", nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
		select $1, jsonb_build_object('seq', $2::bigint, 'at', $3::timestamptz, 'answer_at', $5::timestamptz)::text
		where exists (select 1 from issues where key = $4)
		on conflict do nothing`, keptAskReopenedSource+ref, opened.Seq, opened.At, issue, answerAt); err != nil {
		return "", fmt.Errorf("remember that %s opened: %w", ref, err)
	}
	var decision DecisionKind
	err := tx.QueryRow(ctx, `delete from parked_decisions where issue = $1 and ref = $2 and decision in ($3, $4)
		and case when seq is not null and $5::bigint > 0 then seq < $5
			when $7::timestamptz is not null then decision = $3 and at = $7
			else at < $6::timestamptz end
		returning decision`, issue, ref, DecisionAskAnswered, DecisionAskResolved, opened.Seq, opened.At, answerAt).Scan(&decision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("forget the decision on reopened ask %s: %w", ref, err)
	}
	return decision, nil
}

func (s *Postgres) KeptAskReopened(ctx context.Context, tx pgx.Tx, mark DecisionMark) (bool, error) {
	if mark.Decision != DecisionAskAnswered && mark.Decision != DecisionAskResolved {
		return false, nil
	}
	var reopened bool
	err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1
		and case when $2::bigint > 0 and (event_id::jsonb->>'seq')::bigint > 0
		then $2 < (event_id::jsonb->>'seq')::bigint
		when event_id::jsonb->>'answer_at' is not null
		then $4::boolean and $3::timestamptz = (event_id::jsonb->>'answer_at')::timestamptz
		else $3::timestamptz < (event_id::jsonb->>'at')::timestamptz end)`,
		keptAskReopenedSource+mark.Ref, mark.Seq, mark.At, mark.Decision == DecisionAskAnswered).Scan(&reopened)
	if err != nil {
		return false, fmt.Errorf("read whether %s opened after its kept decision: %w", mark.Ref, err)
	}
	return reopened, nil
}

const parkedApprovalTakenBack = `(exists (
	select 1 from processed_events withdrawal where withdrawal.source = '` + approvalWithdrawnSource + `'
	and withdrawal.event_id::jsonb->>'artifact' = kept.artifact
	and (withdrawal.event_id::jsonb->>'at')::timestamptz = kept.at
	and (coalesce(withdrawal.event_id::jsonb->>'ask', '') = '' or not exists (
		select 1 from processed_events answer where answer.source = '` + approvalAnswerSource + `'
		and answer.event_id::jsonb->>'issue' = kept.issue
		and answer.event_id::jsonb->>'artifact' = kept.artifact
		and (answer.event_id::jsonb->>'at')::timestamptz = kept.at
		and (kept.seq is null or (answer.event_id::jsonb->>'seq')::bigint = kept.seq)
		and (kept.version is null or (answer.event_id::jsonb->>'version')::integer = kept.version)
		and coalesce(answer.event_id::jsonb->>'ask', '') not in ('', withdrawal.event_id::jsonb->>'ask'))))
	or ` + carriedApprovalTakenBack + `)`

const carriedApprovalTakenBack = `exists (select 1 from processed_events withdrawal where withdrawal.source = '` + carriedApprovalWithdrawnSource + `'
		and withdrawal.event_id::jsonb->>'issue' = kept.issue
		and withdrawal.event_id::jsonb->>'artifact' = kept.artifact
		and (withdrawal.event_id::jsonb->>'version')::integer = kept.version
		and withdrawal.event_id::jsonb->>'actor' = kept.actor
		and (withdrawal.event_id::jsonb->>'at')::timestamptz = kept.at)`

// KeptDecisionTakenBack reports whether a kept decision's answer was withdrawn or its ask reopened.
func KeptDecisionTakenBack(ctx context.Context, tx pgx.Tx, store Store, mark DecisionMark) (bool, error) {
	if mark.Decision != DecisionDesignApproved {
		return store.KeptAskReopened(ctx, tx, mark)
	}
	if mark.Artifact == "" || mark.At.IsZero() {
		return false, nil
	}
	var taken bool
	err := tx.QueryRow(ctx, `select `+parkedApprovalTakenBack+`
		from (values ($1::text, $2::text, $3::timestamptz, nullif($4::bigint, 0), nullif($5::integer, 0), $6::text))
		as kept(issue, artifact, at, seq, version, actor)`, mark.Issue, mark.Artifact, mark.At, mark.Seq, mark.Version, mark.Actor).Scan(&taken)
	if err != nil {
		return false, fmt.Errorf("read whether a person took back the approval on %s: %w", mark.Ref, err)
	}
	return taken, nil
}

func (s *Postgres) ParkedDecisions(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, error) {
	return parkedDecisions(ctx, tx, tree, false)
}

func (s *Postgres) UnclaimedKept(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, KeptApproval, error) {
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions kept join issues owner on owner.key = kept.issue
		where owner.tree = $1 order by kept.issue, kept.ref for update of kept`, tree); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("lock the decisions owed to %s: %w", tree, err)
	}
	if _, err := tx.Exec(ctx, `delete from parked_decisions kept using issues owner
		where owner.tree = $1 and kept.issue = owner.key and kept.decision = $2
		and `+parkedApprovalTakenBack, tree, DecisionDesignApproved); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("forget the withdrawn decisions owed to %s: %w", tree, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where issue = $1 for update`, tree); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("lock the approval kept for %s: %w", tree, err)
	}
	decisions, err := parkedDecisions(ctx, tx, tree, true)
	if err != nil {
		return nil, KeptApproval{}, err
	}
	var approval KeptApproval
	err = tx.QueryRow(ctx, `select step, readmitted_approvals.artifact, approved_version, latest_version from readmitted_approvals
		join issues owner on owner.key = readmitted_approvals.issue
		where readmitted_approvals.issue = $1 and `+string(approvalNameable), tree).Scan(&approval.Step, &approval.Artifact,
		&approval.Approved, &approval.Latest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, KeptApproval{}, fmt.Errorf("read the approval kept for %s: %w", tree, err)
	}
	// kept for one release: design-gate-rows
	if err == nil && !approval.Step.Valid() {
		approval = KeptApproval{}
	}
	if approval.Approved > 0 {
		if _, err = keptApprovalAnswer(ctx, tx, tree, &approval); err != nil {
			return nil, KeptApproval{}, err
		}
	}
	return decisions, approval, nil
}

// keptApprovalAnswer fills in the review's identity as the keep recorded it and returns its document.
func keptApprovalAnswer(ctx context.Context, tx pgx.Tx, root string, approval *KeptApproval) (string, error) {
	var document string
	err := tx.QueryRow(ctx, `select event_id::jsonb->>'artifact', (event_id::jsonb->>'at')::timestamptz,
		coalesce(event_id::jsonb->>'ask', ''), coalesce(event_id::jsonb->>'review_issue', ''),
		coalesce(event_id::jsonb->>'reviewer', '') from processed_events
		where source = $1 and event_id::jsonb->>'issue' = $2 and event_id::jsonb->>'step' = $3
		and ($4::text = '' or event_id::jsonb->>'artifact' = $4) and (event_id::jsonb->>'approved')::integer = $5
		order by event_id limit 1`, keptApprovalGivenSource, root, string(approval.Step.OrSpec()), approval.Artifact,
		approval.Approved).Scan(&document, &approval.AnswerAt, &approval.Ask, &approval.ReviewIssue, &approval.Reviewer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the answer that gave the approval kept for %s: %w", root, err)
	}
	approval.AnswerAt = approval.AnswerAt.UTC()
	return document, nil
}

func parkedDecisions(ctx context.Context, tx pgx.Tx, tree string, nameable bool) ([]ParkedDecision, error) {
	rows, err := tx.Query(ctx, `select kept.issue, kept.ref, kept.decision, kept.actor, kept.at,
		coalesce(kept.seq, 0), kept.artifact, coalesce(kept.version, 0), coalesce(kept.claimed_by, 0),
		coalesce(kept.held_by_claim, ''), coalesce(kept.held_by_delivery, '')
		from parked_decisions kept join issues owner on owner.key = kept.issue
		where owner.tree = $1 and (not $2 or ((`+string(keptNameable)+`)
			and not (kept.decision = $3 and `+parkedApprovalTakenBack+`)))
		order by kept.at desc, kept.ref`, tree, nameable, DecisionDesignApproved)
	if err != nil {
		return nil, fmt.Errorf("read the decisions owed to %s: %w", tree, err)
	}
	defer rows.Close()
	var decisions []ParkedDecision
	for rows.Next() {
		var decision ParkedDecision
		if err := rows.Scan(&decision.Issue, &decision.Ref, &decision.Decision, &decision.Actor,
			&decision.At, &decision.Seq, &decision.Artifact, &decision.Version, &decision.ClaimedBy,
			&decision.HeldBy.Claim, &decision.HeldBy.Delivery); err != nil {
			return nil, fmt.Errorf("scan a decision owed to %s: %w", tree, err)
		}
		decisions = append(decisions, decision)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the decisions owed to %s: %w", tree, err)
	}
	return decisions, nil
}

// KeepReadmittedApproval keeps approval for root's next start. Where root's gate holds that approval
// as a person's, with the moment they gave it, the keep remembers the answer that gave it: that moment,
// and the approval request it answered where the daemon recorded one (RecordApprovalAnswer). A take-back
// of that answer then finds it (ForgetWithdrawnApproval). An approval whose answer a person took back
// is not kept: nothing is then owed for root.
func (s *Postgres) KeepReadmittedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error {
	given, err := s.givenApproval(ctx, tx, root, approval)
	if err != nil {
		return err
	}
	if given.NamesAnswer() {
		withdrawn, err := s.KeptApprovalWithdrawn(ctx, tx, given)
		if err != nil {
			return err
		}
		if withdrawn {
			if err := rememberGivenApproval(ctx, tx, root, KeptApproval{}); err != nil {
				return err
			}
			return s.DropReadmittedApproval(ctx, tx, root)
		}
	}
	if err := rememberGivenApproval(ctx, tx, root, given); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ($1, $2, $3, $4, $5)
		on conflict (issue) do update set step = excluded.step, artifact = excluded.artifact,
		approved_version = excluded.approved_version, latest_version = excluded.latest_version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null`,
		root, string(approval.Step), approval.Artifact, approval.Approved, approval.Latest); err != nil {
		return fmt.Errorf("keep the approval of %s's %s step at version %d below version %d: %w",
			root, approval.Step, approval.Approved, approval.Latest, err)
	}
	return nil
}

// givenApproval answers approval with the answer that gave it, as root's gate and the recorded answers
// hold it: the document, the moment a person gave it and the approval request it answered. It names no
// answer where the gate holds no such approval or no moment of it.
func (s *Postgres) givenApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) (KeptApproval, error) {
	approval.AnswerAt, approval.Ask, approval.ReviewIssue, approval.Reviewer = time.Time{}, "", "", ""
	gates, err := s.GatesOf(ctx, tx, root)
	if err != nil {
		return KeptApproval{}, err
	}
	gate, held := gates[approval.Step.OrSpec()]
	if !held || approval.Artifact != "" && gate.ArtifactID != approval.Artifact {
		return approval, nil
	}
	person := gate.ApprovedByPerson()
	if person == nil || person.Version != approval.Approved || gate.ArtifactID == "" || person.Mark.At.IsZero() {
		return approval, nil
	}
	approval.Artifact, approval.AnswerAt = gate.ArtifactID, person.Mark.At.UTC()
	return recordedApprovalIdentity(ctx, tx, approval, person.Mark.Seq)
}

// rememberGivenApproval replaces what the daemon remembers of the answer that gave the approval kept for
// root with the answer that approval names, or with nothing where it names none.
func rememberGivenApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id::jsonb->>'issue' = $2`,
		keptApprovalGivenSource, root); err != nil {
		return fmt.Errorf("forget when the approval kept for %s was given: %w", root, err)
	}
	if !approval.NamesAnswer() {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
		values ($1, jsonb_build_object('issue', $2::text, 'step', $3::text, 'artifact', $4::text, 'approved', $5::integer,
			'at', $6::timestamptz, 'ask', $7::text, 'review_issue', $8::text, 'reviewer', $9::text)::text)
		on conflict do nothing`,
		keptApprovalGivenSource, root, string(approval.Step.OrSpec()), approval.Artifact, approval.Approved, approval.AnswerAt,
		approval.Ask, approval.ReviewIssue, approval.Reviewer); err != nil {
		return fmt.Errorf("remember when the approval kept for %s was given: %w", root, err)
	}
	return nil
}

// OweApprovalAgain keeps approval for root again, where nothing else is kept for root and nobody took back
// the answer that gave it, with that answer where the approval names one.
func (s *Postgres) OweApprovalAgain(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error {
	withdrawn, err := s.KeptApprovalWithdrawn(ctx, tx, approval)
	if err != nil || withdrawn {
		return err
	}
	owed, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ($1, $2, $3, $4, $5)
		on conflict (issue) do nothing`,
		root, string(approval.Step.OrSpec()), approval.Artifact, approval.Approved, approval.Latest)
	if err != nil {
		return fmt.Errorf("owe the approval of %s's %s step at version %d again: %w", root, approval.Step.OrSpec(), approval.Approved, err)
	}
	if owed.RowsAffected() == 0 {
		return nil
	}
	return rememberGivenApproval(ctx, tx, root, approval)
}

// RecordApprovalAnswer records a person's review and the approval request it answered, where it answered one.
func RecordApprovalAnswer(ctx context.Context, tx pgx.Tx, issue, artifact string, version int, mark EventMark, ask, reviewer string) error {
	if artifact == "" || version <= 0 || mark.At.IsZero() {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
		values ($1, jsonb_build_object('issue', $2::text, 'artifact', $3::text, 'version', $4::integer, 'seq', $5::bigint,
			'at', $6::timestamptz, 'ask', $7::text, 'reviewer', $8::text)::text)
		on conflict do nothing`, approvalAnswerSource, issue, artifact, version, mark.Seq, mark.At, ask, reviewer); err != nil {
		return fmt.Errorf("record the answer that approved version %d of %s on %s: %w", version, artifact, issue, err)
	}
	return nil
}

func recordedApprovalIdentity(ctx context.Context, tx pgx.Tx, approval KeptApproval, seq int64) (KeptApproval, error) {
	err := tx.QueryRow(ctx, `with answers as (
		select event_id::jsonb as answer from processed_events where source = $1
		and event_id::jsonb->>'artifact' = $2 and (event_id::jsonb->>'version')::integer = $3
		and (event_id::jsonb->>'at')::timestamptz = $4::timestamptz),
	witnesses as (
		select distinct answer->>'issue' as issue, answer->>'reviewer' as reviewer from answers
		where nullif(answer->>'reviewer', '') is not null and ($5::bigint = 0 or (answer->>'seq')::bigint = $5))
	select coalesce((select max(answer->>'ask') from answers), ''),
		coalesce((select min(issue) from witnesses having count(*) = 1), ''),
		coalesce((select min(reviewer) from witnesses having count(*) = 1), '')`,
		approvalAnswerSource, approval.Artifact, approval.Approved, approval.AnswerAt, seq).
		Scan(&approval.Ask, &approval.ReviewIssue, &approval.Reviewer)
	if err != nil {
		return KeptApproval{}, fmt.Errorf("read who approved version %d of %s and which request it answered: %w",
			approval.Approved, approval.Artifact, err)
	}
	return approval, nil
}

// GateApprovalWithdrawn checks the person's review for reporting while the gate keeps the state it reached.
func GateApprovalWithdrawn(ctx context.Context, tx pgx.Tx, store Store, gate DesignGate) (bool, error) {
	if gate.OnBasis() || gate.ApprovedVersion == nil || gate.ArtifactID == "" {
		return false, nil
	}
	approval := KeptApproval{Artifact: gate.ArtifactID, Approved: *gate.ApprovedVersion, AnswerAt: gate.ApprovedMark.At}
	if approval.NamesAnswer() {
		var err error
		if approval, err = recordedApprovalIdentity(ctx, tx, approval, gate.ApprovedMark.Seq); err != nil {
			return false, err
		}
	}
	return store.KeptApprovalWithdrawn(ctx, tx, approval)
}

// CarriedApprovalReview identifies a review Dispatch carried from an earlier approval.
type CarriedApprovalReview struct {
	Artifact string
	Version  int
	Actor    string
	At       time.Time
}

func recordWithdrawnCarriedApproval(ctx context.Context, tx pgx.Tx, issue string, review CarriedApprovalReview) error {
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
		values ($1, jsonb_build_object('issue', $2::text, 'artifact', $3::text, 'version', $4::integer,
			'actor', $5::text, 'at', $6::timestamptz)::text)
		on conflict do nothing`, carriedApprovalWithdrawnSource, issue, review.Artifact, review.Version, review.Actor, review.At); err != nil {
		return fmt.Errorf("record that the carried approval of %s version %d was taken back: %w", review.Artifact, review.Version, err)
	}
	return nil
}

// ApprovalWithdrawal is what a take-back of an answer on an approval request did to the approvals the
// daemon keeps. Forgotten is the approval kept for the tree root that the answer gave. Unmatched names
// each approval of a document that the answer reviewed, kept or told before the daemon recorded which
// answer gave it, that the take-back could not be matched to: it stays as it was.
type ApprovalWithdrawal struct {
	Forgotten       KeptApproval
	Unmatched       []KeptApproval
	UnmatchedParked []string
}

// ForgetWithdrawnApproval records that a person took back the answer they gave at answerAt on the
// approval request ask of issue, which reviewed documents, and forgets the approval kept for issue's
// tree root that the answer gave, whatever claims or holds it. An approval that names the answer that
// gave it is matched by that answer. One kept before the daemon recorded its answer is forgotten only
// where the answer taken back approved the same version of its document, unambiguously
// (withdrawnVersion); where that version is unknown the approval stays and is answered as unmatched.
// An approval given at another moment, or of another document, stays owed.
func (s *Postgres) ForgetWithdrawnApproval(ctx context.Context, tx pgx.Tx, issue, ask string, documents []string,
	answerAt time.Time, carries []CarriedApprovalReview) (ApprovalWithdrawal, error) {
	var root string
	err := tx.QueryRow(ctx, `select tree from issues where key = $1`, issue).Scan(&root)
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovalWithdrawal{}, nil
	}
	if err != nil {
		return ApprovalWithdrawal{}, fmt.Errorf("read the tree of %s: %w", issue, err)
	}
	named := slices.DeleteFunc(slices.Clone(documents), func(document string) bool { return document == "" })
	for _, review := range carries {
		if !slices.Contains(named, review.Artifact) {
			continue
		}
		if err := recordWithdrawnCarriedApproval(ctx, tx, issue, review); err != nil {
			return ApprovalWithdrawal{}, err
		}
	}
	versions := make(map[string]int, len(named))
	for _, document := range named {
		version, err := s.withdrawnVersion(ctx, tx, root, document, ask, answerAt)
		if err != nil {
			return ApprovalWithdrawal{}, err
		}
		versions[document] = version
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
			values ($1, jsonb_build_object('artifact', $2::text, 'at', $3::timestamptz, 'ask', $4::text, 'version', $5::integer)::text)
			on conflict do nothing`, approvalWithdrawnSource, document, answerAt, ask, version); err != nil {
			return ApprovalWithdrawal{}, fmt.Errorf("remember that a person took back the answer on %s of %s: %w", issue, document, err)
		}
	}
	var withdrawal ApprovalWithdrawal
	if len(named) > 0 {
		if _, err := tx.Exec(ctx, `delete from parked_decisions kept
			where kept.issue = $1 and kept.decision = $2 and kept.artifact = any($3::text[])
			and `+parkedApprovalTakenBack, issue, DecisionDesignApproved, named); err != nil {
			return ApprovalWithdrawal{}, fmt.Errorf("forget the parked approvals on %s: %w", issue, err)
		}
		rows, err := tx.Query(ctx, `select ref from parked_decisions
			where issue = $1 and decision = $2 and (artifact = '' or (artifact = any($3::text[]) and version is null))
			order by ref`, issue, DecisionDesignApproved, named)
		if err != nil {
			return ApprovalWithdrawal{}, fmt.Errorf("read the unmatched parked approvals on %s: %w", issue, err)
		}
		if withdrawal.UnmatchedParked, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return ApprovalWithdrawal{}, fmt.Errorf("read the unmatched parked approvals on %s: %w", issue, err)
		}
	}
	kept, document, found, err := s.readmittedWithAnswer(ctx, tx, root)
	if err != nil {
		return ApprovalWithdrawal{}, err
	}
	if found && slices.Contains(named, document) {
		version := versions[document]
		carried := false
		if len(carries) > 0 && kept.ReviewIssue != "" && kept.Reviewer != "" {
			carried, err = s.KeptApprovalWithdrawn(ctx, tx, kept)
			if err != nil {
				return ApprovalWithdrawal{}, err
			}
		}
		switch {
		case carried, kept.NamesAnswer() && kept.AnswerAt.Equal(answerAt) && asksAgree(kept.Ask, ask),
			!kept.NamesAnswer() && version > 0 && version == kept.Approved:
			if err := s.DropReadmittedApproval(ctx, tx, root); err != nil {
				return ApprovalWithdrawal{}, err
			}
			withdrawal.Forgotten = kept
		case !kept.NamesAnswer() && version == 0, unmatchedCarriedApproval(kept, document, carries):
			withdrawal.Unmatched = append(withdrawal.Unmatched, kept)
		}
	}
	told, err := unmatchedToldApprovals(ctx, tx, named, versions, carries)
	if err != nil {
		return ApprovalWithdrawal{}, err
	}
	withdrawal.Unmatched = append(withdrawal.Unmatched, told...)
	return withdrawal, nil
}

// withdrawnVersion answers the version of document that the answer given at answerAt on the approval
// request ask approved: as the recorded answer holds it, or the recorded moment of an approval kept for a
// root, or else as a gate of the document in root's tree holds it as a person's approval. It answers 0 where none of them
// holds it, where they disagree, or where another recorded answer approved the same version at another
// moment, since an approval kept before the daemon recorded its answer could then be of either.
func (s *Postgres) withdrawnVersion(ctx context.Context, tx pgx.Tx, root, document, ask string, answerAt time.Time) (int, error) {
	var least, most int
	if err := tx.QueryRow(ctx, `select coalesce(min(version), 0), coalesce(max(version), 0) from (
		select coalesce((event_id::jsonb->>'version')::integer, (event_id::jsonb->>'approved')::integer) as version
		from processed_events where source = any($1::text[]) and event_id::jsonb->>'artifact' = $2
		and (event_id::jsonb->>'at')::timestamptz = $3::timestamptz
		and ($4::text = '' or coalesce(event_id::jsonb->>'ask', '') in ('', $4))) answers`,
		[]string{approvalAnswerSource, keptApprovalGivenSource}, document, answerAt, ask).Scan(&least, &most); err != nil {
		return 0, fmt.Errorf("read the version of %s that the answer taken back approved: %w", document, err)
	}
	if least != most {
		return 0, nil
	}
	version := least
	if version == 0 {
		gates, err := gatesWhere(ctx, tx, `artifact_id = $1 and issue in (select key from issues where tree = $2)`,
			"for artifact "+document+" in tree "+root, document, root)
		if err != nil {
			return 0, err
		}
		for _, gate := range gates {
			person := gate.ApprovedByPerson()
			if person == nil || !person.Mark.At.Equal(answerAt) {
				continue
			}
			if version != 0 && version != person.Version {
				return 0, nil
			}
			version = person.Version
		}
	}
	if version == 0 {
		return 0, nil
	}
	var another bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1
		and event_id::jsonb->>'artifact' = $2 and (event_id::jsonb->>'version')::integer = $3
		and (event_id::jsonb->>'at')::timestamptz <> $4::timestamptz)`,
		approvalAnswerSource, document, version, answerAt).Scan(&another); err != nil {
		return 0, fmt.Errorf("read whether another answer approved version %d of %s: %w", version, document, err)
	}
	if another {
		return 0, nil
	}
	return version, nil
}

// readmittedWithAnswer reads and locks the approval kept for root, with the answer that gave it where the
// keep recorded one, and answers the document it approved.
func (s *Postgres) readmittedWithAnswer(ctx context.Context, tx pgx.Tx, root string) (KeptApproval, string, bool, error) {
	var approval KeptApproval
	err := tx.QueryRow(ctx, `select step, artifact, approved_version, latest_version from readmitted_approvals
		where issue = $1 for update`, root).Scan(&approval.Step, &approval.Artifact, &approval.Approved, &approval.Latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeptApproval{}, "", false, nil
	}
	if err != nil {
		return KeptApproval{}, "", false, fmt.Errorf("read the approval kept for %s: %w", root, err)
	}
	document, err := keptApprovalAnswer(ctx, tx, root, &approval)
	if err != nil {
		return KeptApproval{}, "", false, err
	}
	document = cmp.Or(document, approval.Artifact)
	if document == "" {
		gates, err := s.GatesOf(ctx, tx, root)
		if err != nil {
			return KeptApproval{}, "", false, err
		}
		document = gates[approval.Step.OrSpec()].ArtifactID
	}
	return approval, document, true, nil
}

func unmatchedToldApprovals(ctx context.Context, tx pgx.Tx, documents []string, versions map[string]int, carries []CarriedApprovalReview) ([]KeptApproval, error) {
	var subjects []string
	for _, document := range documents {
		if versions[document] == 0 || slices.ContainsFunc(carries, func(review CarriedApprovalReview) bool { return review.Artifact == document }) {
			subjects = append(subjects, ApprovalTakeBackSubject(document))
		}
	}
	if len(subjects) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 and event_id::jsonb->>'subject' = any($2::text[])
		and event_id::jsonb->'approval' is not null order by event_id`,
		keptToldToSource, subjects)
	if err != nil {
		return nil, fmt.Errorf("read the told approvals of %v that name no answer: %w", documents, err)
	}
	records, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the told approvals of %v that name no answer: %w", documents, err)
	}
	var unmatched []KeptApproval
	for _, record := range records {
		var told keptToldTo
		if err := json.Unmarshal([]byte(record), &told); err != nil {
			return nil, fmt.Errorf("read a told approval of %v: %w", documents, err)
		}
		if approval := told.Approval; approval != nil && !slices.Contains(unmatched, *approval) &&
			(!approval.NamesAnswer() && versions[approval.Artifact] == 0 || unmatchedCarriedApproval(*approval, approval.Artifact, carries)) {
			unmatched = append(unmatched, *approval)
		}
	}
	return unmatched, nil
}

func unmatchedCarriedApproval(approval KeptApproval, document string, carries []CarriedApprovalReview) bool {
	if approval.NamesAnswer() && approval.ReviewIssue != "" && approval.Reviewer != "" {
		return false
	}
	return slices.ContainsFunc(carries, func(review CarriedApprovalReview) bool {
		return review.Artifact == document && review.Version == approval.Approved &&
			(!approval.NamesAnswer() || review.At.Equal(approval.AnswerAt))
	})
}

// KeptApprovalWithdrawn answers whether a person took back the answer that gave approval. An approval
// that names its answer is matched by that answer: its moment, its document where the approval names
// one, and its approval request where both name one. One that names no answer, kept before the daemon
// recorded its answer, is matched only by a take-back whose answer approved the same version of its
// document, as far as the daemon could tell that version when it recorded the take-back
// (ForgetWithdrawnApproval).
func (s *Postgres) KeptApprovalWithdrawn(ctx context.Context, tx pgx.Tx, approval KeptApproval) (bool, error) {
	if approval.Approved <= 0 {
		return false, nil
	}
	var answerAt *time.Time
	if approval.NamesAnswer() {
		answerAt = &approval.AnswerAt
	}
	var withdrawn bool
	err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1
		and case when $2::timestamptz is not null
			then (event_id::jsonb->>'at')::timestamptz = $2::timestamptz
				and ($3::text = '' or event_id::jsonb->>'artifact' = $3::text)
				and ($4::text = '' or coalesce(event_id::jsonb->>'ask', '') in ('', $4::text))
			else $3::text <> '' and event_id::jsonb->>'artifact' = $3::text
				and coalesce((event_id::jsonb->>'version')::integer, 0) = $5::integer end)
		or `+carriedApprovalTakenBack+`
		from (values ($6::text, $3::text, $2::timestamptz, $5::integer, $7::text)) as kept(issue, artifact, at, version, actor)`,
		approvalWithdrawnSource, answerAt, approval.Artifact, approval.Ask, approval.Approved, approval.ReviewIssue, approval.Reviewer).Scan(&withdrawn)
	if err != nil {
		return false, fmt.Errorf("read whether a person took back the approval of version %d of %q: %w", approval.Approved, approval.Artifact, err)
	}
	return withdrawn, nil
}

func asksAgree(kept, taken string) bool {
	return kept == "" || taken == "" || kept == taken
}

func (s *Postgres) DropReadmittedApprovalOf(ctx context.Context, tx pgx.Tx, root string, steps []DesignStep) error {
	if _, err := tx.Exec(ctx, "delete from readmitted_approvals where issue = $1 and coalesce(nullif(step, ''), $2) = any($3::text[])",
		root, string(DesignStepSpec), steps); err != nil {
		return fmt.Errorf("drop the approval kept for %s of the steps %v: %w", root, steps, err)
	}
	return nil
}

func (s *Postgres) DropReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) error {
	if _, err := tx.Exec(ctx, "delete from readmitted_approvals where issue = $1", root); err != nil {
		return fmt.Errorf("drop the approval kept for %s: %w", root, err)
	}
	return nil
}

func (s *Postgres) ReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) (approved, latest int, err error) {
	err = tx.QueryRow(ctx, "select approved_version, latest_version from readmitted_approvals where issue = $1", root).Scan(&approved, &latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read the approval kept for %s: %w", root, err)
	}
	return approved, latest, nil
}

func keptMarks(kept KeptDecisions) ([]string, []time.Time, []int64) {
	refs := make([]string, 0, len(kept.Decisions))
	at := make([]time.Time, 0, len(kept.Decisions))
	seq := make([]int64, 0, len(kept.Decisions))
	for _, named := range kept.Decisions {
		refs = append(refs, named.Ref)
		at = append(at, named.At)
		seq = append(seq, named.Seq)
	}
	return refs, at, seq
}

func (s *Postgres) ClaimKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) error {
	if len(kept.Decisions) > 0 {
		refs, at, seq := keptMarks(kept)
		claimed, err := tx.Exec(ctx, `update parked_decisions kept set claimed_by = $4, held_by_claim = null, held_by_delivery = null
			from unnest($2::text[], $3::timestamptz[], $5::bigint[]) as named (ref, at, seq), issues owner
			where owner.key = kept.issue and owner.tree = $1 and kept.ref = named.ref
			and kept.at = named.at and (named.seq = 0 or kept.seq is null or kept.seq = named.seq)
			and `+string(keptNameable), tree, refs, at, row, seq)
		if err != nil {
			return fmt.Errorf("claim the decisions named to %s for outbox row %d: %w", tree, row, err)
		}
		if claimed.RowsAffected() != int64(len(kept.Decisions)) {
			return fmt.Errorf("outbox row %d names %d decisions owed to %s and could claim %d: a row names only what it claims",
				row, len(kept.Decisions), tree, claimed.RowsAffected())
		}
	}
	if kept.Approved > 0 {
		claimed, err := tx.Exec(ctx, `update readmitted_approvals set claimed_by = $4, held_by_claim = null, held_by_delivery = null
			from issues owner
			where owner.key = readmitted_approvals.issue and readmitted_approvals.issue = $1
			and approved_version = $2 and latest_version = $3 and `+string(approvalNameable),
			tree, kept.Approved, kept.Latest, row)
		if err != nil {
			return fmt.Errorf("claim the approval named to %s for outbox row %d: %w", tree, row, err)
		}
		if claimed.RowsAffected() != 1 {
			return fmt.Errorf("outbox row %d names the approval kept for %s and could not claim it: a row names only what it claims", row, tree)
		}
	}
	return nil
}

func (s *Postgres) ReleaseKeptClaims(ctx context.Context, tx pgx.Tx, row int64) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	trees, err := releasedTrees(ctx, tx, `with decisions as (
		update parked_decisions set claimed_by = null where claimed_by = $1 returning issue
	), approvals as (
		update readmitted_approvals set claimed_by = null where claimed_by = $1 returning issue
	), released as (
		select issue from decisions union all select issue from approvals
	)`, row)
	if err != nil {
		return nil, fmt.Errorf("release the claims of outbox row %d: %w", row, err)
	}
	return trees, nil
}

// ReleaseNoticeClaims releases what outbox row source of issue, or a copy of it that an earlier
// release queued, claims of named. A claim of any other row stands.
func (s *Postgres) ReleaseNoticeClaims(ctx context.Context, tx pgx.Tx, issue string, source int64, named KeptDecisions) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	refs, _, _ := keptMarks(named)
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions where ref = any($1::text[]) order by issue, ref for update`, refs); err != nil {
		return fmt.Errorf("lock the decisions that the notice of outbox row %d names: %w", source, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where issue = $1 for update`, issue); err != nil {
		return fmt.Errorf("lock the approval that the notice of outbox row %d names: %w", source, err)
	}
	for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
		if _, err := tx.Exec(ctx, `update `+table+` set claimed_by = null where claimed_by in (select id from outbox
			where kind = $1 and issue = $2 and coalesce((payload->>'resend_of')::bigint, id) = $3)`,
			string(OutboxKindNotice), issue, source); err != nil {
			return fmt.Errorf("release the claims of the notice of outbox row %d and its copies: %w", source, err)
		}
	}
	return nil
}

func (s *Postgres) ReleaseHeldDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string,
	marks []DecisionMark) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if len(marks) == 0 {
		return nil, nil
	}
	refs := make([]string, 0, len(marks))
	for _, mark := range marks {
		refs = append(refs, mark.Ref)
	}
	trees, err := releasedTrees(ctx, tx, `with released as (
		update parked_decisions set held_by_claim = null, held_by_delivery = null
		where held_by_claim = $1 and held_by_delivery = $3 and ref = any($2::text[]) returning issue
	)`, string(token), refs, delivery)
	if err != nil {
		return nil, fmt.Errorf("release what the task %s held for %s names of another tree: %w", delivery, token, err)
	}
	return trees, nil
}

func (s *Postgres) ReleaseHeldApproval(ctx context.Context, tx pgx.Tx, token claim.Token, delivery, tree string,
	approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `update readmitted_approvals set held_by_claim = null, held_by_delivery = null
		where issue = $1 and approved_version = $2 and latest_version = $3 and held_by_claim = $4 and held_by_delivery = $5`,
		tree, approval.Approved, approval.Latest, string(token), delivery); err != nil {
		return fmt.Errorf("release the approval of %s the task %s held for %s names: %w", tree, delivery, token, err)
	}
	return nil
}

func (s *Postgres) HeldKeptRefs(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select ref from parked_decisions where held_by_claim = $1 and held_by_delivery = $2`,
		string(token), delivery)
	if err != nil {
		return nil, fmt.Errorf("read what the delivery %s on %s holds: %w", delivery, token, err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("scan what the delivery %s on %s holds: %w", delivery, token, err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read what the delivery %s on %s holds: %w", delivery, token, err)
	}
	return refs, nil
}

func releasedTrees(ctx context.Context, tx pgx.Tx, release string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, release+`
		select distinct owner.tree from issues owner
		where owner.key in (select issue from released) order by owner.tree`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var trees []string
	for rows.Next() {
		var tree string
		if err := rows.Scan(&tree); err != nil {
			return nil, err
		}
		trees = append(trees, tree)
	}
	return trees, rows.Err()
}

// ForgetKeptDecisions deletes what outbox row named to tree and answers what it deleted. A decision
// whose issue has left tree, or that another row claims, is not deleted.
func (s *Postgres) ForgetKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) (KeptDecisions, error) {
	var forgotten KeptDecisions
	if len(kept.Decisions) > 0 {
		refs, at, seq := keptMarks(kept)
		rows, err := tx.Query(ctx, `delete from parked_decisions kept
			using unnest($2::text[], $3::timestamptz[], $5::bigint[]) as named (ref, at, seq), issues owner
			where owner.key = kept.issue and owner.tree = $1 and kept.ref = named.ref
			and kept.at = named.at and (named.seq = 0 or kept.seq is null or kept.seq = named.seq)
			and (kept.claimed_by = $4 or kept.claimed_by is null)
			returning kept.issue, kept.ref`,
			tree, refs, at, row, seq)
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the decisions named to %s: %w", tree, err)
		}
		deleted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Issue, Ref string }])
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the decisions named to %s: %w", tree, err)
		}
		for _, mark := range kept.Decisions {
			if slices.Contains(deleted, struct{ Issue, Ref string }{mark.Issue, mark.Ref}) {
				forgotten.Decisions = append(forgotten.Decisions, mark)
			}
		}
		if _, err := tx.Exec(ctx, `update parked_decisions kept set claimed_by = null
			from unnest($2::text[], $3::timestamptz[], $5::bigint[]) as named (ref, at, seq), issues owner
			where owner.key = kept.issue and owner.tree <> $1 and kept.ref = named.ref
			and kept.at = named.at and (named.seq = 0 or kept.seq is null or kept.seq = named.seq)
			and kept.claimed_by = $4`, tree, refs, at, row, seq); err != nil {
			return KeptDecisions{}, fmt.Errorf("leave the decisions named to %s that its tree no longer owes: %w", tree, err)
		}
	}
	if kept.Approved > 0 {
		deleted, err := tx.Exec(ctx, `delete from readmitted_approvals using issues owner
			where owner.key = readmitted_approvals.issue and owner.tree = $1 and readmitted_approvals.issue = $1
			and approved_version = $2 and latest_version = $3 and (claimed_by = $4 or claimed_by is null)
			and coalesce(nullif(step, ''), 'spec') = $5 and ($6 = '' or readmitted_approvals.artifact = $6)`,
			tree, kept.Approved, kept.Latest, row, string(kept.Step.OrSpec()), kept.Artifact)
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the approval named to %s: %w", tree, err)
		}
		if deleted.RowsAffected() > 0 {
			forgotten.KeptApproval = kept.KeptApproval
		}
	}
	return forgotten, nil
}

// ForgetClaimedApproval deletes the approval kept for root while outbox row claims it, and answers whether
// it did. An admission that keeps the approval for a new run clears the claim.
func (s *Postgres) ForgetClaimedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval, row int64) (bool, error) {
	deleted, err := tx.Exec(ctx, `delete from readmitted_approvals
		where issue = $1 and approved_version = $2 and latest_version = $3 and claimed_by = $4`,
		root, approval.Approved, approval.Latest, row)
	if err != nil {
		return false, fmt.Errorf("tell the approval that outbox row %d claims for %s: %w", row, root, err)
	}
	return deleted.RowsAffected() > 0, nil
}
