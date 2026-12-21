package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

var (
	ErrPolicyChangeNotPending = errors.New("policy change is not pending")
	ErrPolicyChangeNotAuthor  = errors.New("only the author can confirm a policy change")
	ErrPolicyReportMismatch   = errors.New("policy change report hash does not match")
	ErrPolicyNoChange         = errors.New("policy change leaves the snapshot unchanged")
)

type PolicyChangeRecord struct {
	ID              uuid.UUID
	Change          policyrev.PolicyChange
	BaseRevision    int64
	Report          json.RawMessage
	ReportHash      string
	State           string
	AppliedRevision int64
	CreatedAt       time.Time
	ExpiresAt       time.Time
	DecidedAt       time.Time
	Approvals       []PolicyChangeApproval
}

type PolicyChangeApproval struct {
	Owner      string    `json:"owner"`
	Approver   string    `json:"approver"`
	ReportHash string    `json:"report_hash"`
	At         time.Time `json:"at"`
}

func (s *Store) CreatePolicyChange(ctx context.Context, c PolicyChangeRecord) error {
	if c.Change.Name != "" || c.Change.Via == "conversion" {
		return errors.New("only a full policy load can record a conversion")
	}
	if len(c.Report) == 0 || c.ReportHash == "" {
		return errors.New("a policy change needs its dry-run report and hash")
	}
	_, err := s.Pool.Exec(ctx, `insert into policy_changes(id,author,via,items,base_revision,report,report_hash,state,expires_at)
		values ($1,$2,$3,$4,$5,$6,$7,'pending',$8)`, c.ID, c.Change.Author, c.Change.Via, c.Change, c.BaseRevision, c.Report, c.ReportHash, c.ExpiresAt)
	return err
}

func (s *Store) PolicyChange(ctx context.Context, id uuid.UUID) (PolicyChangeRecord, error) {
	return ReadPolicyChange(ctx, s.Pool, id)
}

// ReadPolicyChange can read the proposal and its approvals in the apply transaction, which
// holds the change lock so that an approval cannot change between the check and publication.
func ReadPolicyChange(ctx context.Context, q PolicyQueryer, id uuid.UUID) (PolicyChangeRecord, error) {
	c := PolicyChangeRecord{ID: id}
	var decided *time.Time
	err := q.QueryRow(ctx, `select items,coalesce(base_revision,0),report,coalesce(report_hash,''),
		case when state='pending' and expires_at <= clock_timestamp() then 'expired' else state end,
		coalesce(applied_revision,0),created_at,expires_at,decided_at,
		(select json_agg(a order by a.owner) from (
			select owner,approver,report_hash,at from policy_change_approvals where change_id=$1
		) a)
		from policy_changes where id=$1`, id).Scan(&c.Change, &c.BaseRevision, &c.Report, &c.ReportHash, &c.State,
		&c.AppliedRevision, &c.CreatedAt, &c.ExpiresAt, &decided, &c.Approvals)
	if err != nil {
		return PolicyChangeRecord{}, err
	}
	if decided != nil {
		c.DecidedAt = *decided
	}
	return c, nil
}

func (s *Store) ApprovePolicyChange(ctx context.Context, id uuid.UUID, session BrowserSessionRef, owner, reportHash string) error {
	if session.Login == "" {
		return ErrBrowserSessionEnded
	}
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := HoldBrowserSessionTx(ctx, tx, session, time.Now()); err != nil {
			return err
		}
		if err := lockPolicyChange(ctx, tx, id); err != nil {
			return err
		}
		var pending bool
		var hash string
		if err := tx.QueryRow(ctx, `select state='pending' and expires_at > clock_timestamp(),coalesce(report_hash,'')
			from policy_changes where id=$1`, id).Scan(&pending, &hash); err != nil {
			return err
		}
		if !pending {
			return ErrPolicyChangeNotPending
		}
		if reportHash == "" || reportHash != hash {
			return ErrPolicyReportMismatch
		}
		_, err := tx.Exec(ctx, `insert into policy_change_approvals(change_id,owner,approver,report_hash,at)
			values ($1,$2,$3,$4,clock_timestamp())
			on conflict (change_id,owner) do update set approver=excluded.approver,report_hash=excluded.report_hash,at=excluded.at`,
			id, owner, session.Login, reportHash)
		return err
	})
}

func (s *Store) WithdrawPolicyChange(ctx context.Context, id uuid.UUID) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockPolicyChange(ctx, tx, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update policy_changes set state='withdrawn',decided_at=clock_timestamp()
			where id=$1 and state='pending' and expires_at > clock_timestamp()`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrPolicyChangeNotPending
		}
		return err
	})
}

func lockPolicyChange(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	return tx.QueryRow(ctx, `select 1 from policy_changes where id=$1 for update`, id).Scan(new(int))
}

// ApplyPolicyChange takes the person's lock before the policy head, in the order grant
// approvals take those locks. The check rechecks confirmation and owner approvals before
// publishing the proposed content.
func (s *Store) ApplyPolicyChange(ctx context.Context, id uuid.UUID, session BrowserSessionRef, candidate policyrev.Candidate, check func(tx pgx.Tx, head policyrev.Head) error) (policyrev.Head, error) {
	if session.Login == "" {
		return policyrev.Head{}, ErrBrowserSessionEnded
	}
	var applied policyrev.Head
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := HoldBrowserSessionTx(ctx, tx, session, time.Now()); err != nil {
			return err
		}
		if err := lockPolicyHead(ctx, tx); err != nil {
			return err
		}
		head, err := ReadPolicyHead(ctx, tx)
		if err != nil {
			return err
		}
		if err := lockPolicyChange(ctx, tx, id); err != nil {
			return err
		}
		c, err := ReadPolicyChange(ctx, tx, id)
		if err != nil {
			return err
		}
		if session.Login != c.Change.Author {
			return ErrPolicyChangeNotAuthor
		}
		if c.State != "pending" {
			return ErrPolicyChangeNotPending
		}
		if c.BaseRevision != head.Revision || candidate.Base != head.Revision {
			return policyrev.ErrHeadMoved
		}
		if candidate.ProfileGeneration != head.ProfileGeneration || candidate.ProfileFileDigest != head.ProfileFileDigest ||
			candidate.ConfigurationDigest != head.ConfigurationDigest || candidate.DescriptorVersion != head.DescriptorVersion || candidate.Conversion != nil {
			return policyrev.ErrConfiguration
		}
		if check == nil {
			return errors.New("applying a policy change requires a confirmation check")
		}
		if err := check(tx, head); err != nil {
			return err
		}
		if candidate.SnapshotDigest == head.SnapshotDigest {
			return ErrPolicyNoChange
		}
		validated := head.ValidatedRevision == head.Revision
		if err := insertPolicyRevision(ctx, tx, &head, candidate); err != nil {
			return err
		}
		if s.PolicyChangeFault != nil {
			if err := s.PolicyChangeFault("after-revision"); err != nil {
				return err
			}
		}
		if err := writePolicyItems(ctx, tx, id, head.Revision, c.Change); err != nil {
			return err
		}
		if validated {
			head.ValidatedRevision = head.Revision
		}
		if _, err := tx.Exec(ctx, `update policy_head set revision=$1,validated_revision=nullif($2::bigint,0) where singleton`, head.Revision, head.ValidatedRevision); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update policy_changes set state='applied',applied_revision=$2,decided_at=clock_timestamp()
			where id=$1 and state='pending' and expires_at > clock_timestamp()`, id, head.Revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrPolicyChangeNotPending
		}
		applied = head
		return nil
	})
	if err != nil {
		return policyrev.Head{}, err
	}
	return applied, nil
}

func checkPolicyConversion(ctx context.Context, tx pgx.Tx, conversion policyrev.PolicyChange) error {
	if conversion.Name == "" || conversion.Author != "broker:conversion" || conversion.Via != "conversion" {
		return errors.New("a policy conversion requires a name and the broker:conversion author and via=conversion")
	}
	var exists bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from policy_conversions where name=$1)`, conversion.Name).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("policy conversion %q already committed", conversion.Name)
	}
	return nil
}

func writePolicyConversion(ctx context.Context, tx pgx.Tx, base, revision int64, conversion policyrev.PolicyChange) error {
	id, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into policy_changes(id,author,via,items,base_revision,state,applied_revision,expires_at,decided_at)
		values ($1,$2,$3,$4,nullif($5::bigint,0),'applied',$6,now(),now())`, id, conversion.Author, conversion.Via, conversion, base, revision); err != nil {
		return err
	}
	if err := writePolicyItems(ctx, tx, id, revision, conversion); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into policy_conversions(name,revision,change_id) values ($1,$2,$3)`, conversion.Name, revision, id)
	return err
}
