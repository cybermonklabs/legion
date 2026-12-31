package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Server) gateDaemonWriter(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional, path := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, CallerKindFactsOf(route.Caller.Kind).Path
	personWrites := rule.Kind == CallerStepWriterForAPI
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if personWrites && caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		actor, _, err := s.ResolveRecordedActor(r, caller, human, supplied)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !s.isIssueDaemon(r, actor, r.PathValue(path)) {
			s.RefuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func ProvesResultsToken(credential *model.Credential) bool {
	return credential != nil && credential.ResultsOnly && credential.CI != nil
}

func (s *Server) gatePathSession(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional := route.Caller, route.BodyLimit, route.Shape.OptionalRequest
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if ActsForAnySession(caller, human) {
			next(w, r)
			return
		}
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		if rule.WritesAnotherSession(caller, r, func() (model.Actor, error) {
			acting, _, err := s.ResolveBearerSession(r, caller, supplied)
			return acting, err
		}) {
			s.RefuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *Server) gateSubscriptionRemover(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional, sessionPath := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, CallerKindFactsOf(route.Caller.Kind).Path
	issue, decoded := PatternNames(route.Pattern, "key"), route.Decoded()
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if human || caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		switch {
		case issue:
			key := r.PathValue("key")
			project, ok := s.RequireSeenIssue(w, r, key)
			if !ok {
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), SeenIssueKey{}, SeenIssueRow{Key: key, Project: project}))
		case !decoded:
			artifact, ok := s.PathDocument(w, r)
			if !ok {
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), seenDocumentKey{}, artifact))
		}
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		proven := CredentialProvesSession(caller)
		session, _, err := s.ResolveBearerSession(r, caller, supplied)
		if proven && err == nil && session.ID == r.PathValue(sessionPath) {
			next(w, r)
			return
		}
		if !issue && decoded {
			if _, ok := s.PathDocument(w, r); !ok {
				return
			}
		}
		switch {
		case !proven:
			refuseUnprovenRemover(w, r, session.ID)
		case caller.ID != r.PathValue(sessionPath):
			s.RefuseCaller(w, r, rule)
		default:
			s.WriteHandlerError(w, r, err)
		}
	}
}

func (s *Server) gateNamedSession(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional := route.Caller, route.BodyLimit, route.Shape.OptionalRequest
	reads := route.Method == http.MethodGet
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if human {
			s.RefuseCaller(w, r, rule)
			return
		}
		addressed, err := RequestSessionID(r)
		if rule.NativeSessionID {
			addressed, err = requestNativeSessionID(r)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		acting := caller
		switch {
		case CredentialProvesSession(caller):
		case reads:
			acting.ID = cmp.Or(RequestSession(r), addressed)
		default:
			supplied, ok := s.bodyActor(w, r, limit, optional)
			if !ok {
				return
			}
			acting, _, err = s.ResolveBearerSession(r, caller, supplied)
		}
		if err == nil && acting.ID != addressed {
			s.RefuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func requestNativeSessionID(r *http.Request) (string, error) {
	session := r.PathValue("session_id")
	if !native.ValidNativeSessionID(session) {
		return "", Errorf(apicode.InvalidSessionID,
			"session_id %q is not a session id Envoy routes: 1 to %d bytes of letters, digits, -, /, _ and =",
			session, native.NativeSessionIDMaxBytes)
	}
	return session, nil
}

func ActsForAnySession(caller model.Actor, human bool) bool {
	return human || caller.Credential.Holds(model.ScopePerson)
}

func (rule CallerRule) WritesAnotherSession(caller model.Actor, path PathValues, named func() (model.Actor, error)) bool {
	acting := caller
	if !CredentialProvesSession(caller) {
		var err error
		if acting, err = named(); err != nil {
			return false
		}
	}
	return acting.ID != strings.TrimSpace(path.PathValue(CallerKindFactsOf(rule.Kind).Path))
}

func (s *Server) gateProjectController(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, CallerKindFactsOf(route.Caller.Kind).Path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, _, err := s.ResolveRequestWriter(r, V2Body[ProjectControllerInput](r).Actor)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		if !writer.Credential.Holds(model.ScopePerson) && !writer.ProvesProjectDaemon(r.PathValue(keyPath)) {
			s.RefuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *Server) issueCloseWriter(r *http.Request, caller model.Actor, human bool) (IssueWriter, error) {
	if human || CredentialProvesSession(caller) {
		return s.RequestWriter(r, nil)
	}
	person, err := s.actingPersonFrom(r, caller)
	if err != nil {
		return IssueWriter{}, err
	}
	return s.issueWriterAs(r, caller, person.Recorded())
}

func (s *Server) gateIssueCloser(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, CallerKindFactsOf(route.Caller.Kind).Path
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		person := caller.Credential.IsPerson()
		if !person && !CredentialProvesSession(caller) {
			s.RefuseCaller(w, r, rule)
			return
		}
		writer, err := s.issueCloseWriter(r, caller, human)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		key := r.PathValue(keyPath)
		project := LegionProjectOf(key)
		input := V2Body[IssueCloseInput](r)
		if !person && !writer.ProvesProjectDaemon(project) &&
			(input.Reason == nil || !provesManagingCloseSession(writer, project)) {
			s.RefuseCaller(w, r, rule)
			return
		}
		admission := AdmittedIssueClose{Writer: writer}
		if input.Reason != nil {
			admission.Request = s.PrepareIssueClose(w, r, key, input, writer)
			if admission.Request == nil {
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), AdmittedIssueCloseKey{}, admission)))
	}
}

func (s *Server) gateProjectDaemon(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, CallerKindFactsOf(route.Caller.Kind).Path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, _, err := s.ResolveRequestWriter(r, nil)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		key := r.PathValue(keyPath)
		provenDaemon := writer.ProvesProjectDaemon(key)
		if s.Deps.IssueCreateScope && !provenDaemon {
			decoded, ok := DecodedV2(r)
			if !ok || !decoded.BodyRead {
				s.WriteHandlerError(w, r, fmt.Errorf("project-daemon caller gate reached without a decoded body"))
				return
			}
			if input, ok := decoded.Body.(LegionOutageInput); ok && input.Action == "join" {
				if err := refuseIssueCreateWithoutScope(true, writer, key, false, false, false); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
			}
		}
		switch covers := writer.CallerProject; {
		case covers != "" && covers != key:
			s.WriteHandlerError(w, r, OutsideProjectScopeError(covers))
			return
		case !provenDaemon:
			s.RefuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *Server) gateRunReport(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, CallerKindFactsOf(route.Caller.Kind).Path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, _, err := s.ResolveRequestWriter(r, nil)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		if !writer.provesReportSession() {
			s.WriteHandlerError(w, r, ErrReportSession)
			return
		}
		if keyPath != "" && !writer.ProvesProjectDaemon(LegionProjectOf(r.PathValue(keyPath))) {
			executes, err := s.executesOutsideTask(r, route, writer)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if !executes {
				s.RefuseCaller(w, r, rule)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) gateResultSupersession(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	id := CallerKindFactsOf(route.Caller.Kind).Path
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok || !s.RequireResultV2(w, r, r.PathValue(id)) {
			return
		}
		if !human && (!CredentialProvesSession(caller) || !caller.Proven) {
			echoSupersessionRefusalKey(w, r)
			s.RefuseCaller(w, r, route.Caller)
			return
		}
		if !human && V2Body[CheckResultSupersessionInput](r).AttestLegacyBranches {
			echoSupersessionRefusalKey(w, r)
			WriteError(w, r, apicode.ResultSupersessionForbidden, "only a signed-in person can attest to missing historical run branches")
			return
		}
		next(w, r)
	}
}

func echoSupersessionRefusalKey(w http.ResponseWriter, r *http.Request) {
	if key, present, err := RequestKeyHeader(r); present && err == nil {
		key.Echo(w)
	}
}

// OutsideTeam is where a request names the team of another project that it acts for. A route that
// states one admits that project's proven daemon beside the daemon of the path's issue: a team of
// another project takes a task by naming a team issue of its own project, then confirms, retires
// and releases the attempt recorded with its project. The native handler still decides the team's
// authority in its own transaction.
type OutsideTeam int

const (
	OutsideTeamNone OutsideTeam = iota
	OutsideTeamOfTake
	OutsideTeamOfRun
	OutsideTeamWithAttempt
)

// executesOutsideTask reports whether a caller that is not the path issue's own daemon is the proven
// daemon of the project that executes the task work the request names (OutsideTeam). Every other
// caller, including a proven session that is no daemon, stays refused before anything is read.
func (s *Server) executesOutsideTask(r *http.Request, route ApiRoute, writer IssueWriter) (bool, error) {
	ctx, issue, project := r.Context(), r.PathValue("key"), writer.CallerProject
	if project == "" || !writer.ProvesProjectDaemon(project) || access.HidesIssue(ctx, issue) {
		return false, nil
	}
	defer AuthTimeOf(ctx).Span()()
	switch route.OutsideTeam {
	case OutsideTeamOfTake:
		decoded, read := DecodedV2(r)
		if !read || !decoded.BodyRead {
			return false, nil
		}
		take, ok := decoded.Body.(report.TaskTake)
		return ok && take.TeamIssue != "" && take.TeamIssue != issue && LegionProjectOf(take.TeamIssue) == project, nil
	case OutsideTeamOfRun:
		target, err := RunReportTargetOf(r)
		if err != nil {
			return false, nil
		}
		pool, err := s.ReadyPool()
		if err != nil {
			return false, err
		}
		executing, _, err := TaskRunAuthority(ctx, pool, target.Issue, target.Run)
		return err == nil && executing == project, err
	case OutsideTeamWithAttempt:
		pool, err := s.ReadyPool()
		if err != nil {
			return false, err
		}
		var held bool
		err = pool.QueryRow(ctx, `select exists (select 1 from workflow_task_attempts
			where issue_key = $1 and team_project = $2)`, issue, project).Scan(&held)
		return held, err
	}
	return false, nil
}

func (s *Server) bodyActor(w http.ResponseWriter, r *http.Request, limit RouteBodyLimit, optional bool) (supplied *model.Actor, ok bool) {
	var body struct {
		Actor *model.Actor `json:"actor"`
	}
	if decoded, read := DecodedV2(r); read && decoded.BodyRead {
		if len(decoded.Raw) > 0 {
			if err := json.Unmarshal(decoded.Raw, &body); err != nil {
				s.WriteHandlerError(w, r, InvalidJSONBody(err))
				return nil, false
			}
		}
		return body.Actor, true
	}
	if optional && r.ContentLength == 0 {
		return nil, true
	}
	if refusal := JsonContentTypeRefusal(r); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return nil, false
	}
	data, err := ReadBounded(r, limit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	if _, err := ReadJSONBody(r, &body, limit.Bytes, BodyLimitRefusal(limit)); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return body.Actor, true
}
