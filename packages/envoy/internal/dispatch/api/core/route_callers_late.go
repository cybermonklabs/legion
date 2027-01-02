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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) gateDaemonWriter(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, path := route.Caller, CallerKindFactsOf(route.Caller.Kind).Path
	personWrites := rule.Kind == routing.CallerStepWriter
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if personWrites && caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		supplied, ok := s.bodyActor(w, r, route)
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

func (s *Server) gatePathSession(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if ActsForAnySession(caller, human) {
			next(w, r)
			return
		}
		supplied, ok := s.bodyActor(w, r, route)
		if !ok {
			return
		}
		if WritesAnotherSession(rule, caller, r, func() (model.Actor, error) {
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
	rule, sessionPath := route.Caller, CallerKindFactsOf(route.Caller.Kind).Path
	issue := routing.PatternNames(route.Pattern, "key")
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if human || caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		if issue {
			key := r.PathValue("key")
			project, ok := s.RequireSeenIssue(w, r, key)
			if !ok {
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), SeenIssueKey{}, SeenIssueRow{Key: key, Project: project}))
		}
		supplied, ok := s.bodyActor(w, r, route)
		if !ok {
			return
		}
		proven := CredentialProvesSession(caller)
		session, _, err := s.ResolveBearerSession(r, caller, supplied)
		if proven && err == nil && session.ID == r.PathValue(sessionPath) {
			next(w, r)
			return
		}
		if !issue {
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
	rule := route.Caller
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
			if !rule.Refusal.IsZero() {
				err = Errorf(apicode.InvalidInput, "%v", err)
			}
			s.WriteHandlerError(w, r, err)
			return
		}
		acting := addressed
		switch {
		case CredentialProvesSession(caller):
			acting = caller.ID
		case reads:
			acting = cmp.Or(RequestSession(r), addressed)
		default:
			supplied, ok := s.bodyActor(w, r, route)
			if !ok {
				return
			}
			if supplied != nil && supplied.Kind == "session" && strings.TrimSpace(supplied.ID) != "" {
				acting = supplied.ID
			}
		}
		if acting != addressed {
			s.RefuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func WritesAnotherSession(rule routing.Caller, caller model.Actor, path PathValues, named func() (model.Actor, error)) bool {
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
	if !ClosesAsItsPerson(human, caller) {
		return s.RequestWriter(r, nil)
	}
	person, err := s.ActingPersonFrom(r, caller)
	if err != nil {
		return IssueWriter{}, err
	}
	return s.IssueWriterAs(r, caller, person.Recorded())
}

func (s *Server) gateIssueCloser(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	keyPath := CallerKindFactsOf(route.Caller.Kind).Path
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		admission, err := s.AdmitIssueCloser(r.Context(), caller, r.PathValue(keyPath), V2Body[IssueCloseInput](r), func() (IssueWriter, error) {
			return s.issueCloseWriter(r, caller, human)
		})
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), AdmittedIssueCloseKey{}, admission)))
	}
}

// AdmitIssueCloser holds caller to the rule of an issue's closer, for the close input of the issue key. writerOf is
// asked for the writer that caller closes as, once the rule lets such a caller close at all.
func (s *Server) AdmitIssueCloser(ctx context.Context, caller model.Actor, key string, input IssueCloseInput, writerOf func() (IssueWriter, error)) (AdmittedIssueClose, error) {
	rule := routing.Caller{Kind: routing.CallerIssueCloser}
	refusal := func() error { return Errorf(CallerRuleRefusalCode(rule), "%s", CallerKindFactsOf(rule.Kind).Message) }
	person := caller.Credential.IsPerson()
	if !person && !CredentialProvesSession(caller) {
		return AdmittedIssueClose{}, refusal()
	}
	writer, err := writerOf()
	if err != nil {
		return AdmittedIssueClose{}, err
	}
	if !issueCloserAdmits(person, writer, LegionProjectOf(key), input.Reason) {
		return AdmittedIssueClose{}, refusal()
	}
	admission := AdmittedIssueClose{Writer: writer}
	if input.Reason != nil {
		request, err := s.PrepareIssueClose(ctx, key, input, writer)
		if err != nil {
			return AdmittedIssueClose{}, err
		}
		admission.Request, admission.Prepared = *request, true
	}
	return admission, nil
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
				if err := RefuseIssueCreateWithoutScope(true, writer, key, false, false, false); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
			}
		}
		switch covers := writer.CallerProject; {
		case !covers.Allows(key):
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

// executesOutsideTask reports whether a caller that is not the path issue's own daemon is the proven
// daemon of the project that executes the task work the request names (OutsideTeam). Every other
// caller, including a proven session that is no daemon, stays refused before anything is read.
func (s *Server) executesOutsideTask(r *http.Request, route ApiRoute, writer IssueWriter) (bool, error) {
	ctx, issue, project := r.Context(), r.PathValue("key"), writer.CallerProject.Key()
	if project == "" || !writer.ProvesProjectDaemon(project) || access.HidesIssue(ctx, issue) {
		return false, nil
	}
	defer AuthTimeOf(ctx).Span()()
	switch route.OutsideTeam {
	case routing.OutsideTeamOfTake:
		decoded, read := DecodedV2(r)
		if !read || !decoded.BodyRead {
			return false, nil
		}
		take, ok := decoded.Body.(report.TaskTake)
		return ok && take.TeamIssue != "" && take.TeamIssue != issue && LegionProjectOf(take.TeamIssue) == project, nil
	case routing.OutsideTeamOfRun:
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
	case routing.OutsideTeamWithAttempt:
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

// bodyActor is the actor that the body names, read as the handler of route gets it: with the server's
// decoder, or as Huma reads a body, which takes a member by its exact name alone.
func (s *Server) bodyActor(w http.ResponseWriter, r *http.Request, route ApiRoute) (supplied *model.Actor, ok bool) {
	var body struct {
		Actor *model.Actor `json:"actor"`
	}
	if decoded, read := DecodedV2(r); read && decoded.BodyRead {
		if len(decoded.Raw) > 0 {
			readJSON, refusalOf := json.Unmarshal, InvalidJSONBody
			if route.HumaReads {
				readJSON, refusalOf = routing.ReadJSON, routing.RefuseBody
			}
			if err := readJSON(decoded.Raw, &body); err != nil {
				s.WriteHandlerError(w, r, refusalOf(err))
				return nil, false
			}
		}
		return body.Actor, true
	}
	if route.Shape.OptionalRequest && r.ContentLength == 0 {
		return nil, true
	}
	if refusal := JsonContentTypeRefusal(r); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return nil, false
	}
	limit := route.BodyLimit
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
