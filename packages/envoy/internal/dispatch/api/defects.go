package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const defectKind, defectWithdrawKind = "defect", "defect_withdraw"

type defectRecord struct {
	ID           string
	Task, Check  *string
	Reporter     engineevent.DefectReporter
	Summary      string
	EvidenceLink string
	State        string
}

func defectPerson(actor model.Actor) bool {
	_, person := personLogin(actor)
	return person && actor.Credential.IsPerson() && !actor.Credential.ApproveOnly
}

func defectSession(issue engineIssue, actor model.Actor) bool {
	credential := actor.Credential
	return credential != nil && !credential.ReadOnly && !credential.Delegated && !credential.ResultsOnly &&
		!credential.Holds(model.ScopeLegionStatus) && !credential.Holds(legionRuntimeScope) &&
		actor.Proven && credentialProvesSession(actor) && actor.Project != nil && *actor.Project == issue.Project
}

func (s *server) postDefect(w http.ResponseWriter, r *http.Request) {
	in := v2Body[engineevent.EngineDefectRequest](r)
	if strings.TrimSpace(in.Summary) == "" {
		writeError(w, r, apicode.InvalidBody, "Describe the defect in summary.")
		return
	}
	var reporter engineevent.DefectReporter
	task := in.TaskID
	req := engineRequest{ID: in.RequestID, Kind: defectKind, RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch, ExpectedRevision: in.ExpectedRevision}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (string, error) {
		if defectPerson(actor) {
			return "", nil
		}
		if !defectSession(issue, actor) {
			return "writer_not_permitted", nil
		}
		if in.SessionRequestID == nil && actor.ID == issue.Custodian {
			reporter = engineevent.DefectReporter{Session: &actor.ID, AgentKey: &actor.ID}
			return "", nil
		}
		if in.SessionRequestID == nil || issue.Mode != "a2" {
			return "writer_not_permitted", nil
		}
		var assignedTask, agent string
		err := tx.QueryRow(ctx, `select r.task_id, coalesce(nullif(r.agent_key,''), r.session_id)
			from work_session_requests r
			where r.issue_key=$1 and r.request_id=$2 and r.session_id=$3 and r.run_epoch=$4 and r.mode_epoch=$5
			and r.state in ('wanted','reported') and r.current_attempt is not null`,
			issue.Key, *in.SessionRequestID, actor.ID, issue.RunEpoch, issue.ModeEpoch).Scan(&assignedTask, &agent)
		if errors.Is(err, pgx.ErrNoRows) {
			return "writer_not_permitted", nil
		}
		if err != nil {
			return "", err
		}
		if task == nil {
			task = &assignedTask
		} else if *task != assignedTask {
			var held bool
			if err := tx.QueryRow(ctx, `select exists(select from work_tasks where issue_key=$1 and task_id=$2)`, issue.Key, *task).Scan(&held); err != nil {
				return "", err
			}
			if !held {
				return "writer_not_permitted", nil
			}
		}
		reporter = engineevent.DefectReporter{Session: &actor.ID, AgentKey: &agent}
		return "", nil
	}, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		defect := defectRecord{ID: uuid.NewString(), Task: task, Check: in.CheckID, Reporter: reporter,
			Summary: strings.TrimSpace(in.Summary), EvidenceLink: in.EvidenceLink, State: "open"}
		obligation, err := s.insertDefect(ctx, tx, issue, actor, defect)
		if err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		return committedWorkResult(engineevent.EngineRequestDefectResult{DefectID: defect.ID, ObligationID: obligation})
	})
}

func (s *server) postDefectWithdraw(w http.ResponseWriter, r *http.Request) {
	id, in := r.PathValue("defect_id"), v2Body[engineevent.EngineDefectWithdrawRequest](r)
	if !validWorkUUID(id) {
		writeError(w, r, apicode.InvalidBody, "Name the full defect ID.")
		return
	}
	if in.Reason != "fixed" && in.Reason != "invalid" && in.Reason != "duplicate" {
		writeError(w, r, apicode.InvalidBody, "The withdrawal reason must be fixed, invalid, or duplicate.")
		return
	}
	var defect defectRecord
	defect.ID = id
	req := engineRequest{ID: in.RequestID, Kind: defectWithdrawKind, RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch, ExpectedRevision: in.ExpectedRevision, DefectID: id}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (string, error) {
		if !defectPerson(actor) && !defectSession(issue, actor) {
			return "writer_not_permitted", nil
		}
		err := tx.QueryRow(ctx, `select task_id, check_id, reporter, summary, evidence_link, state
			from issue_defects where defect_id=$1 and issue_key=$2`, id, issue.Key).
			Scan(&defect.Task, &defect.Check, &defect.Reporter, &defect.Summary, &defect.EvidenceLink, &defect.State)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !defectPerson(actor) && actor.ID != issue.Custodian &&
			(defect.Reporter.Session == nil || *defect.Reporter.Session != actor.ID) {
			return "writer_not_permitted", nil
		}
		return "", err
	}, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		if defect.State == "open" {
			if err := s.withdrawDefect(ctx, tx, issue, actor, defect, in.Reason); err != nil {
				return engineevent.EngineHTTPAnswer{}, err
			}
		}
		return committedWorkResult(engineevent.EngineRequestDefectWithdrawResult{State: "withdrawn"})
	})
}

func (s *server) insertDefect(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, defect defectRecord) (*string, error) {
	if _, err := tx.Exec(ctx, `insert into issue_defects(defect_id,issue_key,task_id,check_id,reporter,summary,evidence_link,run_epoch)
		values ($1,$2,$3,$4,$5,$6,$7,$8)`, defect.ID, issue.Key, defect.Task, defect.Check, defect.Reporter, defect.Summary, defect.EvidenceLink, issue.RunEpoch); err != nil {
		return nil, err
	}
	return s.publishOpenDefect(ctx, tx, issue, actor, defect)
}

func (s *server) publishOpenDefect(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, defect defectRecord) (*string, error) {
	address, addressProject, err := defectAddress(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	if err := events.LockEngineProjects(ctx, tx, []string{issue.Project, addressProject}); err != nil {
		return nil, err
	}
	architect := engineevent.DefectRecordedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	payload := &architect.Payload
	payload.DefectID, payload.TaskID, payload.CheckID, payload.Reporter = defect.ID, defect.Task, defect.Check, defect.Reporter
	payload.Summary, payload.EvidenceLink, payload.State, payload.Reason = defect.Summary, defect.EvidenceLink, "open", json.RawMessage("null")
	engine := engineevent.DefectRecordedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventDefectRecorded, architect, engine); err != nil {
		return nil, err
	}
	var obligation *string
	if address != "" {
		id, err := s.addressDefect(ctx, tx, actor, address, issue.Key, defect.ID)
		if err != nil {
			return nil, err
		}
		obligation = &id
	}
	return obligation, s.refreshEngineCloseBasis(ctx, tx, issue.Key, actor)
}

func defectAddress(ctx context.Context, tx pgx.Tx, key string) (address, project string, err error) {
	err = tx.QueryRow(ctx, `select case when i.closed_at is null and i.status <> 'done' then i.key else coalesce(p.key,'') end,
		case when i.closed_at is null and i.status <> 'done' then i.project_key else coalesce(p.project_key,i.project_key) end
		from issues i join projects src on src.key=i.project_key
		left join issues p on p.key=i.parent_key and p.closed_at is null and p.status in ('in_progress','testing','verifying')
		and (p.project_key=i.project_key or src.visibility='public')
		and (p.claimed_by->>'kind'='session' or exists(select from work_records where issue_key=p.key))
		where i.key=$1`, key).Scan(&address, &project)
	return address, project, err
}

func (s *server) addressDefect(ctx context.Context, tx pgx.Tx, actor model.Actor, address, subject, defect string) (string, error) {
	var revision int64
	if err := tx.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key=$1),0)`, address).Scan(&revision); err != nil {
		return "", err
	}
	var child *string
	if address != subject {
		child = &subject
	}
	id, _, err := s.openWorkObligation(ctx, tx, actor, engineevent.EngineWorkObligation{
		AddressedIssue: address, Kind: defectKind, SourceKind: defectKind, SourceID: defect, SubjectIssue: child, RecordRevision: revision,
	})
	return id, err
}

func (s *server) withdrawDefect(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, defect defectRecord, reason string) error {
	if _, err := tx.Exec(ctx, `update issue_defects set state='withdrawn', withdraw_reason=$2, withdrawn_at=clock_timestamp() where defect_id=$1`, defect.ID, reason); err != nil {
		return err
	}
	architect := engineevent.DefectWithdrawnArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	payload := &architect.Payload
	payload.DefectID, payload.TaskID, payload.CheckID, payload.Reporter = defect.ID, defect.Task, defect.Check, defect.Reporter
	payload.Summary, payload.EvidenceLink, payload.State, payload.Reason = defect.Summary, defect.EvidenceLink, "withdrawn", reason
	engine := engineevent.DefectWithdrawnEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventDefectWithdrawn, architect, engine); err != nil {
		return err
	}
	if err := s.cancelDefectObligation(ctx, tx, actor, defect.ID); err != nil {
		return err
	}
	return s.refreshEngineCloseBasis(ctx, tx, issue.Key, actor)
}

func (s *server) cancelDefectObligation(ctx context.Context, tx pgx.Tx, actor model.Actor, id string) error {
	var address, obligation string
	err := tx.QueryRow(ctx, `update work_obligations set state='cancelled', cancel_reason='premise_stale'
		where kind='defect' and source_id=$1 and state='open' returning addressed_issue, obligation_id::text`, id).Scan(&address, &obligation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key=$1`, address))
	if err != nil {
		return err
	}
	architect := engineevent.WorkObligationCancelledArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	architect.Payload.ObligationID, architect.Payload.Reason, architect.Payload.Detail = obligation, "premise_stale", "The defect was withdrawn."
	engine := engineevent.WorkObligationCancelledEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	engine.Payload.ObligationID = obligation
	return s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkObligationCancelled, architect, engine)
}

func lockDefectOwners(ctx context.Context, tx pgx.Tx, key, defect string, others ...string) ([]string, error) {
	if defect != "" {
		var address string
		err := tx.QueryRow(ctx, `select addressed_issue from work_obligations
			where kind='defect' and source_id=$1 and state='open'`, defect).Scan(&address)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if address != "" {
			others = append(others, address)
		}
	}
	if _, err := lockPatchOwnersAndParent(ctx, tx, key, false, false, others...); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct project_key from issues where key=$1
		or key=(select parent_key from issues where key=$1) or key=any($2)`, key, others)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
