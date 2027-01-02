package issues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func sameRoleHolders(a, b []model.IssueRoleHolderRecord) bool {
	return slices.EqualFunc(a, b, func(x, y model.IssueRoleHolderRecord) bool {
		return x.Role == y.Role && x.Session == y.Session
	})
}

type issueRoleHolder struct {
	Role    string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session string `json:"session" required:"true"`
}

type issueRoleHolders struct {
	Issue    string                        `json:"issue"`
	Holders  []model.IssueRoleHolderRecord `json:"holders"`
	Revision int64                         `json:"revision" minimum:"0"`
}

type issueRoleHoldersInput struct {
	Holders          *[]issueRoleHolder `json:"holders" required:"true"`
	ExpectedRevision *int64             `json:"expected_revision" minimum:"0"`
	Actor            *model.Actor       `json:"actor"`
}

func (in issueRoleHoldersInput) asSetInput() legionkit.IssueRoleHolderSetInput {
	if in.Holders == nil {
		return legionkit.IssueRoleHolderSetInput{Actor: in.Actor}
	}
	holders := make([]legionkit.IssueRoleHolderSetEntry, len(*in.Holders))
	for index, holder := range *in.Holders {
		holders[index] = legionkit.IssueRoleHolderSetEntry{Role: holder.Role, Session: holder.Session}
	}
	return legionkit.IssueRoleHolderSetInput{Holders: &holders, Actor: in.Actor}
}

type roleSession struct {
	role, session string
}

func writeRoleHoldersIssueNotFound(w http.ResponseWriter, r *http.Request, key string) {
	core.WriteError(w, r, apicode.IssueNotFound, fmt.Sprintf("no issue %s", key))
}

func writeRoleHoldersNotProven(w http.ResponseWriter, r *http.Request, project, key string) {
	daemon := core.LegionDaemonSessionOf(key)
	core.WriteError(w, r, apicode.RoleHolderNotProven, fmt.Sprintf(
		"project %s records proven sessions, so it takes the role holders of %s only on a credential that proves the session it publishes as: session %s, or session legion-daemon:<P> on a broker token that names project P. This request's credential does not prove session %s.",
		project, key, daemon, daemon))
}

const maxRoleHolderSessionBytes = 256

func v1RoleHoldersAnswer(stored legionkit.IssueRoleHolderSet, revision int64) issueRoleHolders {
	return issueRoleHolders{Issue: stored.Issue, Holders: foldRoleHolders(stored.Holders), Revision: revision}
}

func sessionRoleHoldersAnswer(stored legionkit.IssueRoleHolderSet, _ int64) legionkit.IssueRoleHolderSet {
	return stored
}

type roleHolderShape[A any] struct {
	oneSessionPerRole bool
	answer            func(stored legionkit.IssueRoleHolderSet, revision int64) A
}

var v1RoleHolderShape = roleHolderShape[issueRoleHolders]{oneSessionPerRole: true, answer: v1RoleHoldersAnswer}

var sessionRoleHolderShape = roleHolderShape[legionkit.IssueRoleHolderSet]{oneSessionPerRole: false, answer: sessionRoleHoldersAnswer}

func foldWins(a, b legionkit.IssueRoleHolderSetRecord) bool {
	if a.WorksStep != b.WorksStep {
		return a.WorksStep
	}
	if !a.RecordedAt.Equal(b.RecordedAt) {
		return a.RecordedAt.After(b.RecordedAt)
	}
	return a.Session > b.Session
}

func foldRoleHolders(records []legionkit.IssueRoleHolderSetRecord) []model.IssueRoleHolderRecord {
	winner := make(map[string]int, len(records))
	for index, holder := range records {
		if best, named := winner[holder.Role]; !named || foldWins(holder, records[best]) {
			winner[holder.Role] = index
		}
	}
	fold := make([]model.IssueRoleHolderRecord, 0, len(winner))
	for _, index := range winner {
		fold = append(fold, model.IssueRoleHolderRecord{Role: records[index].Role, Session: records[index].Session, RecordedAt: records[index].RecordedAt})
	}
	slices.SortFunc(fold, func(a, b model.IssueRoleHolderRecord) int {
		return legionkit.CompareRoleHolderOrder(a.Role, a.Session, b.Role, b.Session)
	})
	return fold
}

func putIssueRoleHoldersFrom[A any](
	s *core.Server, w http.ResponseWriter, r *http.Request,
	input legionkit.IssueRoleHolderSetInput,
	expectedRevision *int64,
	shape roleHolderShape[A],
) {
	writer, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if input.Holders == nil {
		core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
			"holders is required: the session of each role of %s, or [] when no session holds a role.", key))
		return
	}
	entries := *input.Holders
	for index, holder := range entries {
		if !legionclaim.IsRole(holder.Role) {
			core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"%s is no role of an issue. A role is a name of %s other than controller: one of %s, or a role the issue's plan defines.",
				holder.Role, legionclaim.RolePattern, strings.Join(legionclaim.Roles, ", ")))
			return
		}
		if shape.oneSessionPerRole && slices.ContainsFunc(entries[:index], func(e legionkit.IssueRoleHolderSetEntry) bool { return e.Role == holder.Role }) {
			core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"%s is named twice. Name each role once.", holder.Role))
			return
		}
		if holder.Claim != "" {
			if _, claimed, _, ok := legionclaim.CutClaimToken(holder.Claim); !ok || claimed != key {
				core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
					"%s is no claim of %s. A claim is the Legion claim token of an agent of the issue.", holder.Claim, key))
				return
			}
			if slices.ContainsFunc(entries[:index], func(e legionkit.IssueRoleHolderSetEntry) bool { return e.Claim == holder.Claim }) {
				core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
					"claim %s is named twice. A claim holds one role of an issue.", holder.Claim))
				return
			}
		} else if holder.WorksStep {
			core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"the session of %s sets works_step with no claim. works_step says whether a holder's claim works the role's step, so it names a claim.", holder.Role))
			return
		}
		if holder.TeamRun != "" {
			run, err := core.RunReportUUID("team_run", holder.TeamRun)
			if err != nil || holder.Role != "architect" {
				core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
					"the session of %s sets team_run to %q. team_run is the UUID of the run of the issue's team, and only an architect names it.", holder.Role, holder.TeamRun))
				return
			}
			entries[index].TeamRun = run
		}
		if strings.TrimSpace(holder.Session) == "" {
			core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"the session of %s is empty.", holder.Role))
			return
		}
		if !text.IsSessionID(holder.Session) || len(holder.Session) > maxRoleHolderSessionBytes {
			core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"the session of %s is not a session id. A session id is at most %d bytes, and it holds no whitespace, no control character and none of / ? # < > \" ' ` [ ] |.",
				holder.Role, maxRoleHolderSessionBytes))
			return
		}
		if slices.ContainsFunc(entries[:index], func(e legionkit.IssueRoleHolderSetEntry) bool { return e.Session == holder.Session }) {
			core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"session %s is named twice. A session holds one role of an issue.", holder.Session))
			return
		}
	}
	if expectedRevision != nil && *expectedRevision < 0 {
		core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
			"expected_revision %d is no revision: a revision is a whole number from 0, as a read of the role holders of %s answers it.",
			*expectedRevision, key))
		return
	}
	if expectedRevision == nil {
		same, stored, err := roleHolderSetUnchanged(r.Context(), s, key, input, writer.Actor.Proven, shape)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if same {
			if !writer.Actor.Proven {
				var project string
				var provenSessions bool
				if err := s.Deps.Store.Pool.QueryRow(r.Context(), `
					select i.project_key, p.proven_sessions
					from issues i join projects p on p.key = i.project_key where i.key = $1
				`, key).Scan(&project, &provenSessions); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				if provenSessions {
					writeRoleHoldersNotProven(w, r, project, key)
					return
				}
			}
			routing.WriteJSON(w, http.StatusOK, stored)
			return
		}
	}

	var issue, project string
	var provenSessions bool
	var now time.Time
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_catalog.set_config('legion.role_holder_revision', 'on', true)`); err != nil {
			return err
		}
		return lockFoundIssueAndRead(ctx, tx, key, `
			select i.key, i.project_key, p.proven_sessions, clock_timestamp() from issues i join projects p on p.key = i.project_key where i.key = $1
		`, &issue, &project, &provenSessions, &now)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeRoleHoldersIssueNotFound(w, r, key)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if provenSessions && !writer.Actor.Proven {
		writeRoleHoldersNotProven(w, r, project, key)
		return
	}
	before, revision, _, err := legionkit.ReadIssueRoleHolderSetRevised(r.Context(), tx, issue)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if expectedRevision != nil && *expectedRevision != revision {
		core.WriteError(w, r, apicode.RoleHoldersChanged, fmt.Sprintf(
			"the role holders of %s are at revision %d, not at expected_revision %d, and nothing was stored. Read the set again, and send the set that replaces it with the revision that read answers.",
			issue, revision, *expectedRevision))
		return
	}
	records := roleHoldersToStore(entries, before.Holders, now)
	previous, fold := foldRoleHolders(before.Holders), foldRoleHolders(records)
	foldChanged := !sameRoleHolders(previous, fold)

	if _, err := tx.Exec(r.Context(), `
		with revised as (
			insert into issue_role_holder_revisions as r (issue_key, revision, xid)
			select $1::text, 1, pg_current_xact_id() where $2::boolean
			on conflict (issue_key) do update set revision = r.revision + 1, xid = excluded.xid
				where r.xid <> excluded.xid
		)
		delete from issue_role_session_holders where issue_key = $1
	`, issue, foldChanged); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(entries) > 0 {
		roles := make([]string, len(records))
		sessions := make([]string, len(records))
		claims := make([]string, len(records))
		works := make([]bool, len(records))
		ats := make([]time.Time, len(records))
		runs := make([]string, len(records))
		for index, record := range records {
			roles[index], sessions[index], claims[index] = record.Role, record.Session, record.Claim
			works[index], ats[index], runs[index] = record.WorksStep, record.RecordedAt, record.TeamRun
		}
		if _, err := tx.Exec(r.Context(), `
			insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at, daemon_proven, team_run)
			select $1::text, u.role, u.session, u.claim, u.works_step, u.recorded_at, $7::boolean, nullif(u.team_run, '')::uuid
			from unnest($2::text[], $3::text[], $4::text[], $5::boolean[], $6::timestamptz[], $8::text[])
				as u(role, session, claim, works_step, recorded_at, team_run)
		`, issue, roles, sessions, claims, works, ats, writer.Actor.Proven, runs); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var changed []model.Event
	if foldChanged {
		revision++
		event, err := s.AppendEvent(r.Context(), tx, model.IssueRoleHoldersChanged.New(
			core.IssueOwner(issue).Event(writer.Actor), writer.Actor,
			model.IssueRoleHoldersChangedEventPayload{Key: issue, Holders: fold, PreviousHolders: previous},
		))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		changed = append(changed, event)
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), changed...)
	routing.WriteJSON(w, http.StatusOK, shape.answer(legionkit.IssueRoleHolderSet{Issue: issue, Holders: records}, revision))
}

func roleHoldersToStore(entries []legionkit.IssueRoleHolderSetEntry, before []legionkit.IssueRoleHolderSetRecord, now time.Time) []legionkit.IssueRoleHolderSetRecord {
	kept := make(map[roleSession]time.Time, len(before))
	for _, holder := range before {
		kept[roleSession{holder.Role, holder.Session}] = holder.RecordedAt
	}
	records := make([]legionkit.IssueRoleHolderSetRecord, len(entries))
	for index, holder := range entries {
		at, ok := kept[roleSession{holder.Role, holder.Session}]
		if !ok {
			at = now
		}
		records[index] = legionkit.IssueRoleHolderSetRecord{Role: holder.Role, Session: holder.Session, Claim: holder.Claim, WorksStep: holder.WorksStep, TeamRun: holder.TeamRun, RecordedAt: at}
	}
	slices.SortFunc(records, func(a, b legionkit.IssueRoleHolderSetRecord) int {
		return legionkit.CompareRoleHolderOrder(a.Role, a.Session, b.Role, b.Session)
	})
	return records
}

func (s *Server) getIssueRoleHolders(w http.ResponseWriter, r *http.Request) {
	getRoleHolders(s, w, r, v1RoleHolderShape)
}

func (s *Server) getIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	getRoleHolders(s, w, r, sessionRoleHolderShape)
}

func getRoleHolders[A any](s *Server, w http.ResponseWriter, r *http.Request, shape roleHolderShape[A]) {
	ctx, pool, key := r.Context(), s.Deps.Store.Pool, r.PathValue("key")
	set, revision, found, err := legionkit.ReadIssueRoleHolderSetRevised(ctx, pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !found {
		writeRoleHoldersIssueNotFound(w, r, key)
		return
	}
	if set.Holders, err = s.seenRoleHolders(ctx, pool, set.Holders); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, shape.answer(set, revision))
}

func (s *Server) seenRoleHolders(ctx context.Context, q core.Queryer, holders []legionkit.IssueRoleHolderSetRecord) ([]legionkit.IssueRoleHolderSetRecord, error) {
	sessions := make([]string, len(holders))
	for index, holder := range holders {
		sessions[index] = holder.Session
	}
	hidden, err := s.SessionHidden(ctx, q, sessions)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(holders, func(holder legionkit.IssueRoleHolderSetRecord) bool { return hidden(holder.Session) }), nil
}
