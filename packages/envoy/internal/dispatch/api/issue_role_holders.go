package api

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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type issueRoleHoldersChange struct {
	Key             string                  `json:"key"`
	Holders         []issueRoleHolderRecord `json:"holders"`
	PreviousHolders []issueRoleHolderRecord `json:"previous_holders"`
}

func sameRoleHolders(a, b []issueRoleHolderRecord) bool {
	return slices.EqualFunc(a, b, func(x, y issueRoleHolderRecord) bool {
		return x.Role == y.Role && x.Session == y.Session
	})
}

type issueRoleHolder struct {
	Role    string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session string `json:"session" required:"true"`
}

type issueRoleHolderRecord struct {
	Role       string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session    string    `json:"session"`
	RecordedAt time.Time `json:"recorded_at"`
}

type issueRoleHolders struct {
	Issue    string                  `json:"issue"`
	Holders  []issueRoleHolderRecord `json:"holders"`
	Revision int64                   `json:"revision" minimum:"0"`
}

type issueRoleHoldersInput struct {
	Holders          *[]issueRoleHolder `json:"holders" required:"true"`
	ExpectedRevision *int64             `json:"expected_revision" minimum:"0"`
	Actor            *model.Actor       `json:"actor"`
}

func (in issueRoleHoldersInput) asSetInput() core.IssueRoleHolderSetInput {
	if in.Holders == nil {
		return core.IssueRoleHolderSetInput{Actor: in.Actor}
	}
	holders := make([]core.IssueRoleHolderSetEntry, len(*in.Holders))
	for index, holder := range *in.Holders {
		holders[index] = core.IssueRoleHolderSetEntry{Role: holder.Role, Session: holder.Session}
	}
	return core.IssueRoleHolderSetInput{Holders: &holders, Actor: in.Actor}
}

type roleSession struct {
	role, session string
}

func legionRoleTokenOf(key, role string) string {
	return legionclaim.RoleToken(strings.ToLower(core.LegionProjectOf(key)), key, role)
}

func provesIssueDaemon(credential *model.Credential, key string) bool {
	return credential != nil && credential.Holds(model.ScopeLegionStatus) && credential.Session == core.LegionDaemonSessionOf(key)
}

func readIssueRoleHolders(ctx context.Context, q store.Queryer, issueKey string) (issueRoleHolders, bool, error) {
	set, revision, found, err := core.ReadIssueRoleHolderSetRevised(ctx, q, issueKey)
	if err != nil {
		return issueRoleHolders{}, false, err
	}
	return issueRoleHolders{Issue: set.Issue, Holders: foldRoleHolders(set.Holders), Revision: revision}, found, nil
}

func readLegacyRoleHolders(ctx context.Context, q core.Queryer, issueKey string) ([]issueRoleHolderRecord, error) {
	rows, err := q.Query(ctx, `
		select role, session, recorded_at
		from issue_role_holders
		where issue_key = $1
		order by array_position($2::text[], role) nulls last, role collate "C", session collate "C"
	`, issueKey, legionclaim.Roles)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[issueRoleHolderRecord])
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

func v1RoleHoldersAnswer(issue string, revision int64, storedV1 []issueRoleHolderRecord, _ []core.IssueRoleHolderSetRecord) issueRoleHolders {
	return issueRoleHolders{Issue: issue, Holders: storedV1, Revision: revision}
}

func sessionRoleHoldersAnswer(issue string, _ int64, _ []issueRoleHolderRecord, storedSession []core.IssueRoleHolderSetRecord) core.IssueRoleHolderSet {
	return core.IssueRoleHolderSet{Issue: issue, Holders: storedSession}
}

type roleHolderShape[A any] struct {
	oneSessionPerRole bool
	answer            func(issue string, revision int64, storedV1 []issueRoleHolderRecord, storedSession []core.IssueRoleHolderSetRecord) A
}

var v1RoleHolderShape = roleHolderShape[issueRoleHolders]{oneSessionPerRole: true, answer: v1RoleHoldersAnswer}

var sessionRoleHolderShape = roleHolderShape[core.IssueRoleHolderSet]{oneSessionPerRole: false, answer: sessionRoleHoldersAnswer}

func (s *server) putIssueRoleHolders(w http.ResponseWriter, r *http.Request) {
	var input issueRoleHoldersInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	putIssueRoleHoldersFrom(s, w, r, input.asSetInput(), input.ExpectedRevision, v1RoleHolderShape, false)
}

func foldWins(a, b core.IssueRoleHolderSetRecord) bool {
	if a.WorksStep != b.WorksStep {
		return a.WorksStep
	}
	if !a.RecordedAt.Equal(b.RecordedAt) {
		return a.RecordedAt.After(b.RecordedAt)
	}
	return a.Session > b.Session
}

func foldRoleHolders(records []core.IssueRoleHolderSetRecord) []issueRoleHolderRecord {
	winner := make(map[string]int, len(records))
	for index, holder := range records {
		if best, named := winner[holder.Role]; !named || foldWins(holder, records[best]) {
			winner[holder.Role] = index
		}
	}
	fold := make([]issueRoleHolderRecord, 0, len(winner))
	for _, index := range winner {
		fold = append(fold, issueRoleHolderRecord{Role: records[index].Role, Session: records[index].Session, RecordedAt: records[index].RecordedAt})
	}
	slices.SortFunc(fold, func(a, b issueRoleHolderRecord) int {
		return core.CompareRoleHolderOrder(a.Role, a.Session, b.Role, b.Session)
	})
	return fold
}

func putIssueRoleHoldersFrom[A any](
	s *server, w http.ResponseWriter, r *http.Request,
	input core.IssueRoleHolderSetInput,
	expectedRevision *int64,
	shape roleHolderShape[A],
	checkUnchanged bool,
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
		if shape.oneSessionPerRole && slices.ContainsFunc(entries[:index], func(e core.IssueRoleHolderSetEntry) bool { return e.Role == holder.Role }) {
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
			if slices.ContainsFunc(entries[:index], func(e core.IssueRoleHolderSetEntry) bool { return e.Claim == holder.Claim }) {
				core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
					"claim %s is named twice. A claim holds one role of an issue.", holder.Claim))
				return
			}
		} else if holder.WorksStep {
			core.WriteError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"the session of %s sets works_step with no claim. works_step says whether a holder's claim works the role's step, so it names a claim.", holder.Role))
			return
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
		if slices.ContainsFunc(entries[:index], func(e core.IssueRoleHolderSetEntry) bool { return e.Session == holder.Session }) {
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
	if checkUnchanged && expectedRevision == nil {
		same, stored, err := roleHolderSetUnchanged(r.Context(), s, key, input, writer.Actor.Proven, shape)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if same {
			if !writer.Actor.Proven {
				var project string
				var provenSessions bool
				if err := s.Deps.Store.Pool.QueryRow(core.WithAdmittedReads(r.Context()), `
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
			core.WriteJSON(w, http.StatusOK, stored)
			return
		}
	}

	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(), `select pg_catalog.set_config('legion.role_holders_by_session', 'on', true), pg_catalog.set_config('legion.role_holder_revision', 'on', true)`); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var issue, project string
	var provenSessions bool
	var now time.Time
	err = lockFoundIssueAndRead(r.Context(), tx, key, `
		select i.key, i.project_key, p.proven_sessions, clock_timestamp() from issues i join projects p on p.key = i.project_key where i.key = $1
	`, &issue, &project, &provenSessions, &now)
	if errors.Is(err, pgx.ErrNoRows) {
		writeRoleHoldersIssueNotFound(w, r, key)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if provenSessions && !writer.Actor.Proven {
		writeRoleHoldersNotProven(w, r, project, key)
		return
	}
	before, revision, _, err := core.ReadIssueRoleHolderSetRevised(r.Context(), tx, issue)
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
	previous := foldRoleHolders(before.Holders)
	storedSession, storedV1 := roleHoldersToStore(entries, before.Holders, now)
	foldRoles := make([]string, len(storedV1))
	foldSessions := make([]string, len(storedV1))
	foldAts := make([]time.Time, len(storedV1))
	for index, record := range storedV1 {
		foldRoles[index], foldSessions[index], foldAts[index] = record.Role, record.Session, record.RecordedAt
	}
	foldChanged := !sameRoleHolders(previous, storedV1)

	if _, err := tx.Exec(r.Context(), `
		with cleared_sessions as (
			delete from issue_role_session_holders where issue_key = $1
		), revised as (
			insert into issue_role_holder_revisions as r (issue_key, revision, xid)
			select $1::text, 1, pg_current_xact_id() where $4::boolean
			on conflict (issue_key) do update set revision = r.revision + 1, xid = excluded.xid
				where r.xid <> excluded.xid
		)
		delete from issue_role_holders h
		where h.issue_key = $1
			and (h.role, h.session) not in (select f.role, f.session from unnest($2::text[], $3::text[]) as f(role, session))
	`, issue, foldRoles, foldSessions, foldChanged); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(entries) > 0 {
		sessRoles := make([]string, len(storedSession))
		sessSessions := make([]string, len(storedSession))
		sessClaims := make([]string, len(storedSession))
		sessWorks := make([]bool, len(storedSession))
		sessAts := make([]time.Time, len(storedSession))
		for index, record := range storedSession {
			sessRoles[index], sessSessions[index], sessClaims[index] = record.Role, record.Session, record.Claim
			sessWorks[index], sessAts[index] = record.WorksStep, record.RecordedAt
		}
		if _, err := tx.Exec(r.Context(), `
			with published as (
				insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at, daemon_proven)
				select $1::text, u.role, u.session, u.claim, u.works_step, u.recorded_at, $10::boolean
				from unnest($2::text[], $3::text[], $4::text[], $5::boolean[], $6::timestamptz[]) as u(role, session, claim, works_step, recorded_at)
			)
			insert into issue_role_holders as h (issue_key, role, session, recorded_at)
			select $1::text, f.role, f.session, f.recorded_at
			from unnest($7::text[], $8::text[], $9::timestamptz[]) as f(role, session, recorded_at)
			on conflict (issue_key, role) do update set recorded_at = excluded.recorded_at
				where h.recorded_at is distinct from excluded.recorded_at
		`, issue, sessRoles, sessSessions, sessClaims, sessWorks, sessAts, foldRoles, foldSessions, foldAts, writer.Actor.Proven); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var changed []model.Event
	if foldChanged {
		revision++
		event, err := s.AppendEvent(r.Context(), tx, core.IssueOwner(issue).Event("issue.role_holders_changed", writer.Actor,
			issueRoleHoldersChange{Key: issue, Holders: storedV1, PreviousHolders: previous}))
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
	core.WriteJSON(w, http.StatusOK, shape.answer(issue, revision, storedV1, storedSession))
}

func roleHoldersToStore(entries []core.IssueRoleHolderSetEntry, before []core.IssueRoleHolderSetRecord, now time.Time) ([]core.IssueRoleHolderSetRecord, []issueRoleHolderRecord) {
	kept := make(map[roleSession]time.Time, len(before))
	for _, holder := range before {
		kept[roleSession{holder.Role, holder.Session}] = holder.RecordedAt
	}
	session := make([]core.IssueRoleHolderSetRecord, len(entries))
	for index, holder := range entries {
		at, ok := kept[roleSession{holder.Role, holder.Session}]
		if !ok {
			at = now
		}
		session[index] = core.IssueRoleHolderSetRecord{Role: holder.Role, Session: holder.Session, Claim: holder.Claim, WorksStep: holder.WorksStep, RecordedAt: at}
	}
	slices.SortFunc(session, func(a, b core.IssueRoleHolderSetRecord) int {
		return core.CompareRoleHolderOrder(a.Role, a.Session, b.Role, b.Session)
	})
	return session, foldRoleHolders(session)
}

func (s *server) getIssueRoleHolders(w http.ResponseWriter, r *http.Request) {
	getRoleHolders(s, w, r, readIssueRoleHolders)
}

func (s *server) getIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	getRoleHolders(s, w, r, core.ReadIssueRoleHolderSet)
}

func getRoleHolders[A any](s *server, w http.ResponseWriter, r *http.Request, read func(ctx context.Context, q store.Queryer, key string) (A, bool, error)) {
	key := r.PathValue("key")
	set, found, err := read(r.Context(), s.Deps.Store.Pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !found {
		writeRoleHoldersIssueNotFound(w, r, key)
		return
	}
	core.WriteJSON(w, http.StatusOK, set)
}
