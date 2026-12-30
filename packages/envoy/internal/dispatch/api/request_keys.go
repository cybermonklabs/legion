package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/hopheader"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	keyedAnswerKept   = 1 << 20
	keyedBodyInMemory = 1 << 20
	keyedBodyMax      = maxArtifactBlobSize + 1<<20
	keyedBookkeeping  = 10 * time.Second
	keyedClaimTries   = 4
	keyedLeaseRenewal = 20 * time.Second
)

const requestKeyAgentToken = "agent-token"

var requestKeyPattern = regexp.MustCompile(contracts.IdempotencyKeyPattern)

var maskedBoundary = []byte("\x00boundary\x00")

var errRequestKeyTakenOver = errorf(apicode.KeyInFlight,
	"another attempt under this %s took the request over; this attempt was not run: ask again under the same key",
	contracts.IdempotencyKeyHeader)

type keyedReplay func(w http.ResponseWriter, r *http.Request, held heldRequestKey, stored []byte)

type keyedRoute struct {
	replay                keyedReplay
	resumes               bool
	refuse                func(w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage)
	reread                keyedReread
	authorizeStoredAnswer func(http.ResponseWriter, *http.Request, int, []byte) bool
}

func (s *server) keyedReplays() map[string]keyedRoute {
	upload := replayKeptOrRecovered(s, s.replayUpload(s.replayedUploadV1))
	return map[string]keyedRoute{
		http.MethodPost + " /api/v1/issues":                        {authorizeStoredAnswer: s.authorizeStoredIssueCreate},
		http.MethodPost + " /api/v1/agents/{session_id}/messages":  {replay: replayRecovered(s, s.replayAgentMessage)},
		http.MethodPost + " /api/v1/broadcasts":                    {replay: replayRecovered(s, s.replayBroadcast)},
		http.MethodPost + " /api/v1/issues/{key}/messages":         {replay: replayRecovered(s, s.replayIssueMessage)},
		http.MethodPost + " /api/v1/issues/{key}/comments":         {replay: replayRecovered(s, s.replayComment)},
		http.MethodPost + " /api/v1/artifacts/{id}/comments":       {replay: replayRecovered(s, s.replayComment)},
		http.MethodPost + " /api/v1/agents/{session_id}/artifacts": {replay: upload},
		issueUploadRoute: {replay: upload},
		http.MethodPost + " /api/v1/projects/{key}/artifacts": {replay: upload},
		statusChangeRoute: s.statusChangeKeyedRoute(),

		http.MethodPost + " /api/v1/deploys":                                         {authorizeStoredAnswer: s.authorizeStoredDeploy},
		http.MethodPost + " /api/v1/issues/{key}/lenses":                             {authorizeStoredAnswer: s.authorizeStoredLensInvocation},
		http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/findings":                {authorizeStoredAnswer: s.authorizeStoredLensFinding},
		http.MethodPost + " /api/v1/issues/{key}/risks":                              {authorizeStoredAnswer: s.authorizeStoredRiskWrite},
		http.MethodPost + " /api/v1/issues/{key}/constraints":                        {authorizeStoredAnswer: s.authorizeStoredConstraintWrite},
		http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/pointers":                {authorizeStoredAnswer: s.authorizeStoredPointerWrite},
		http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/state":                   {authorizeStoredAnswer: s.authorizeStoredNodeStateWrite},
		http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/settle":                  {authorizeStoredAnswer: s.authorizeStoredNodeStateWrite},
		http.MethodPost + " /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": {authorizeStoredAnswer: s.authorizeStoredPremortemConvert},
	}
}

func (s *server) statusChangeKeyedRoute() keyedRoute {
	return keyedRoute{replay: replayRecovered(s, s.replayStatusChange), resumes: true, refuse: s.refuseStatusChangeKey}
}

// refuseKeyed answers err, a refusal the keyed layer decides itself, as route answers one
func (s *server) refuseKeyed(w http.ResponseWriter, r *http.Request, route keyedRoute, err error, recovery json.RawMessage) {
	if route.refuse != nil {
		route.refuse(w, r, err, recovery)
		return
	}
	s.writeHandlerError(w, r, err)
}

type keyedReread func(s *server, w http.ResponseWriter, r *http.Request, id string, status int, stored []byte)

var keyedRereads = map[string]keyedReread{
	http.MethodPatch + " /api/v1/comments/{id}":        (*server).rereadComment,
	http.MethodPost + " /api/v1/comments/{id}/resolve": (*server).rereadComment,
	http.MethodPost + " /api/v1/comments/{id}/reopen":  (*server).rereadComment,
	http.MethodPost + " /api/v1/comments/{id}/accept":  (*server).rereadComment,
	http.MethodPost + " /api/v1/comments/{id}/reject":  (*server).rereadComment,
	http.MethodPost + " /api/v1/comments/{id}/reply":   (*server).rereadCommentReply,
	http.MethodPatch + " /api/v1/messages/{id}":        (*server).rereadMessage,
	http.MethodPost + " /api/v1/messages/{id}/reply":   (*server).rereadMessageReply,
}

func keyedAnswerPost(stored []byte) string {
	var post struct {
		ID   string          `json:"id"`
		Body json.RawMessage `json:"body"`
	}
	if len(stored) == 0 || json.Unmarshal(stored, &post) != nil || post.Body == nil {
		return ""
	}
	return post.ID
}

var replayKeptMembers = []string{"advice", "ask_waiting_on", "lost", "duplicate", "people", "notice"}

func (s *server) writeRefreshed(w http.ResponseWriter, r *http.Request, status int, stored []byte, fresh any) {
	encoded, err := json.Marshal(fresh)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("encode a replayed resource: %w", err))
		return
	}
	var current map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &current); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read a replayed resource: %w", err))
		return
	}
	var answer map[string]json.RawMessage
	if r != nil && s.deps.Store != nil && len(stored) != 0 {
		projected, _, err := s.projectKeyedAnswer(r.Context(), stored)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		stored = projected
	}
	if len(stored) > 0 && json.Unmarshal(stored, &answer) == nil {
		for _, name := range replayKeptMembers {
			if value, kept := answer[name]; kept {
				if _, fresher := current[name]; !fresher {
					current[name] = value
				}
			}
		}
	}
	if r != nil && s.deps.Store != nil {
		var previous struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		var recipients *model.WriteRecipients
		if json.Unmarshal(stored, &previous) == nil && previous.Recipients != nil {
			recipients = s.replayedWriteRecipients(r.Context(), s.visibleReplayRecipients(r.Context(), previous.Recipients))
		} else {
			recipients = s.recoveredPostRecipients(r.Context(), fresh, current)
		}
		if recipients != nil {
			current["write_recipients"], _ = json.Marshal(recipients)
		}
	}
	WriteJSON(w, status, current)
}

func keyedMethod(route apiRoute) bool {
	if route.NoRequestKey {
		return false
	}
	switch route.Method {
	case http.MethodPost, http.MethodPatch:
		return true
	case http.MethodPut, http.MethodDelete:
		return route.v2Bound()
	}
	return false
}

var answerHoldsSecret = map[string]bool{
	http.MethodPost + " /api/v1/me/agent-tokens": true,
}

type requestKeyClaim struct {
	login            string
	key              string
	attempt          int
	digest           string
	agentMarkID      string
	agentMarkRefusal **agentMarkRecovery
}

type requestKeyClaimKey struct{}

type keepKeyedFailureKey struct{}

func keepKeyedFailure(ctx context.Context) {
	if keep, ok := ctx.Value(keepKeyedFailureKey{}).(*atomic.Bool); ok {
		keep.Store(true)
	}
}

type resolvedCallerKey struct{}

type resolvedCaller struct {
	actor model.Actor
	human bool
	err   error
}

func resolvedActor(ctx context.Context) (model.Actor, bool) {
	caller, found := ctx.Value(resolvedCallerKey{}).(resolvedCaller)
	return caller.actor, found && caller.err == nil
}

func resolvedCredential(ctx context.Context) *model.Credential {
	actor, ok := resolvedActor(ctx)
	if !ok {
		return nil
	}
	return actor.Credential
}

func readOnlyCredential(ctx context.Context) *model.Credential {
	if credential := resolvedCredential(ctx); credential != nil && credential.ReadOnly {
		return credential
	}
	return nil
}

func (s *server) keyedWrites(mounted apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	method, pattern := mounted.Method, mounted.Pattern
	wildcards := patternWildcards(pattern)
	keepsAnswer := !mounted.AnswerHoldsSecret
	run := handler
	if s.deps.TestHooksEnabled {
		run = s.slowedByTestHook(handler)
	}
	base := keyedRoute{
		replay: mounted.Replay, reread: mounted.Reread, resumes: mounted.Resumes, refuse: mounted.RefuseKey,
		authorizeStoredAnswer: mounted.AuthorizeStoredAnswer,
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if hidesPathTarget(r) {
			handler(w, r)
			return
		}
		prepared := preparedKeyedRequestOf(r)
		key, present, err := "", prepared != nil, error(nil)
		if prepared != nil {
			key = prepared.key
		} else {
			key, present, err = requestKeyHeader(r)
		}
		if present && mounted.AuthorizeRequestKey != nil && !mounted.AuthorizeRequestKey(w, r) {
			return
		}
		if removed, replay := r.Context().Value(removedArtifactReplayKey{}).(removedArtifactReplay); replay {
			s.answerRemovedArtifactReplay(w, r, removed)
			return
		}
		route := base
		if mounted.KeyedFor != nil {
			if selected, ok := mounted.KeyedFor(r); ok {
				route = selected
			}
		}
		if !present {
			slog.Debug("dispatch: a write without an Idempotency-Key runs unkeyed", "method", method, "route", pattern)
			handler(w, r)
			return
		}
		if !s.keyedPathVisible(w, r, handler) {
			return
		}
		if err != nil {
			s.refuseKeyed(w, r, route, err, nil)
			return
		}
		if prepared == nil {
			var ready bool
			r, prepared, ready = s.prepareKeyedBody(w, r, &mounted, wildcards, route, key, nil)
			defer prepared.close()
			if !ready {
				return
			}
		}
		if caller, _, admitted := admittedCallerOf(r); admitted {
			r = requestWithViewer(r, caller)
		}
		login := prepared.login
		var spill *keyedSpillError
		switch {
		case prepared.runRefused:
			s.answerRefusedRun(w, r, mounted, prepared, route)
			return
		case prepared.inFlight:
			s.answerDrainedRepeat(w, r, mounted, prepared, route)
			return
		case errors.As(prepared.err, &spill):
			prepared.stopCounting()
			w.Header().Set(contracts.IdempotencyKeyHeader, key)
			s.refuseKeyed(w, r, route, prepared.err, nil)
			return
		case prepared.err != nil:
			s.refuseKeyed(w, r, route, errorf(apicode.RequestBodyUnreadable, "could not read the request body: %v", prepared.err), nil)
			return
		case prepared.size > mounted.BodyLimit.Bytes:
			s.refuseKeyed(w, r, route, mounted.BodyLimit.TooLarge, nil)
			return
		}
		if err := prepared.restoreBody(r); err != nil {
			w.Header().Set(contracts.IdempotencyKeyHeader, key)
			s.refuseKeyed(w, r, route, err, nil)
			return
		}

		w.Header().Set(contracts.IdempotencyKeyHeader, key)
		claim, answered := s.claimRequestKey(w, r, login, key, prepared.digest, route)
		if answered {
			return
		}
		s.detached.Begin(1)
		defer s.detached.Done()
		detached, stop := s.clock().WithTimeout(context.WithoutCancel(r.Context()), s.keyedRunLimit())
		defer stop()
		stopRenewing := s.renewRequestKeyLease(detached, claim)
		answer := &keyedAnswer{w: w, request: r}
		var running atomic.Bool
		running.Store(true)
		settled := false
		defer func() {
			stopRenewing()
			running.Store(false)
			if !settled {
				s.releaseRequestKey(detached, claim)
			}
		}()
		var keepsFailure atomic.Bool
		runs := context.WithValue(detached, requestKeyClaimKey{}, claim)
		runs = context.WithValue(runs, keepKeyedFailureKey{}, &keepsFailure)
		runs = withRefusalItems(runs, &answer.items)
		runs = store.WithBeforeCommit(runs, markRequestKeyCommitted(claim, &running))
		if prepared.inspectErr != nil {
			s.writeHandlerError(answer, r.WithContext(runs), prepared.inspectErr)
		} else {
			run(answer, r.WithContext(runs))
		}
		stopRenewing()
		running.Store(false)
		s.settleRequestKey(detached, r, claim, answer, keepsAnswer, keepsFailure.Load())
		settled = true
		answer.deliver()
	}
}

func routeBody(method, pattern string) (limit int64, tooLarge *apiError) {
	switch route := method + " " + pattern; {
	case keyedUploads[route]:
		return keyedBodyMax, errUploadTooLarge
	case route == handoffWriteRoute:
		return handoffRequestLimit, errHandoffTooLarge
	case route == markdownRoundTripRoute:
		return markdownRoundTripLimit, errMarkdownRoundTripTooLarge
	case route == fileRoundTripRoute:
		return fileRoundTripLimit, errFileRoundTripTooLarge
	default:
		return maxJSONRequestBytes, errJSONTooLarge
	}
}

var keyedUploads = map[string]bool{
	issueUploadRoute: true,
	http.MethodPost + " /api/v1/projects/{key}/artifacts":      true,
	http.MethodPost + " /api/v1/agents/{session_id}/artifacts": true,
}

func (s *server) keyLease() time.Duration {
	if s.requestKeyLease > 0 {
		return s.requestKeyLease
	}
	return contracts.IdempotencyLease
}

func (s *server) keyedRunLimit() time.Duration {
	if s.requestKeyRunLimit > 0 {
		return s.requestKeyRunLimit
	}
	return contracts.IdempotencyRunLimit
}

func (s *server) renewRequestKeyLease(run context.Context, claim requestKeyClaim) (stop func()) {
	every := keyedLeaseRenewal
	if s.requestKeyRenewal > 0 {
		every = s.requestKeyRenewal
	}
	stopped, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		ticker := clock.NewTicker(s.clock(), every, false)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-run.Done():
				return
			case <-ticker.C():
				ticker.Took()
				if !s.renewRequestKey(claim) {
					return
				}
				ticker.Next()
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stopped)
		<-finished
	})
}

func (s *server) renewRequestKey(claim requestKeyClaim) bool {
	ctx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(store.WithSystemWork(context.Background())), keyedBookkeeping)
	defer cancel()
	tag, err := s.deps.Store.Pool.Exec(ctx, `
		update request_keys set leased_at = now()
		where login = $1 and idempotency_key = $2 and attempt = $3 and status is null and leased_at is not null
	`, claim.login, claim.key, claim.attempt)
	if err != nil {
		slog.Warn("dispatch: renew a keyed request's lease", "error", err)
		return true
	}
	return tag.RowsAffected() == 1
}

func requestKeyHeader(r *http.Request) (key string, present bool, err error) {
	values := r.Header.Values(contracts.IdempotencyKeyHeader)
	if len(values) == 0 {
		return "", false, nil
	}
	invalid := errorf(apicode.KeyInvalid,
		"%s must be sent once, as 1 to %d letters, digits, '.', '_', ':' or '-', bare or in double quotes",
		contracts.IdempotencyKeyHeader, contracts.IdempotencyKeyMax)
	if len(values) != 1 {
		return "", true, invalid
	}
	key = strings.TrimSpace(values[0])
	if len(key) >= 2 && key[0] == '"' && key[len(key)-1] == '"' {
		key = key[1 : len(key)-1]
	}
	if !requestKeyPattern.MatchString(key) {
		return "", true, invalid
	}
	return key, true, nil
}

const serviceLoginPrefix = "service:"

func requestKeyLogin(actor model.Actor, human bool) string {
	switch {
	case human:
		return model.CanonicalLogin(actor.ID)
	case actor.Credential != nil && actor.Credential.Delegated:
		return "delegation:" + strconv.Quote(actor.Credential.Session) + ":" + strconv.Quote(actor.Credential.ActingSession)
	case actor.Credential != nil && actor.Credential.ResultsOnly && actor.Credential.CI != nil:
		return "ci-run:" + actor.Credential.CI.Repository + "#" + strconv.FormatInt(actor.Credential.CI.CheckRun, 10)
	case actor.Owner != nil:
		return model.CanonicalLogin(*actor.Owner)
	case actor.Service != nil:
		return serviceLoginPrefix + *actor.Service
	default:
		return requestKeyAgentToken
	}
}

func patternWildcards(pattern string) []string {
	var names []string
	for segment := range strings.SplitSeq(pattern, "/") {
		if len(segment) < 3 || segment[0] != '{' || segment[len(segment)-1] != '}' {
			continue
		}
		if name := strings.TrimSuffix(segment[1:len(segment)-1], "..."); name != "$" {
			names = append(names, name)
		}
	}
	return names
}

func writeRequestFields(digest hash.Hash, r *http.Request, method, pattern string, wildcards []string) {
	field := func(value string) {
		var length [binary.MaxVarintLen64]byte
		digest.Write(length[:binary.PutUvarint(length[:], uint64(len(value)))])
		io.WriteString(digest, value)
	}
	// A run change must not replay a write attributed to another run.
	if runs := r.Header.Values(contracts.GoingRunHeader); len(runs) > 0 {
		run, ok := goingRunNamed(runs)
		if !ok {
			run = strings.Join(runs, ", ")
		}
		field(run)
	}
	field(method)
	field(pattern)
	for _, name := range wildcards {
		field(r.PathValue(name))
	}
	field(r.URL.Query().Encode())
	contentType := strings.TrimSpace(r.Header.Get("Content-Type"))
	if mediaType, parameters, err := mime.ParseMediaType(contentType); err == nil {
		delete(parameters, "boundary")
		contentType = mime.FormatMediaType(mediaType, parameters)
	}
	field(contentType)
}

type keyedBody struct {
	head  []byte
	spill *os.File
	size  int64
}

type keyedSpillError struct{ err error }

func (e *keyedSpillError) Error() string {
	return "spool a keyed request's body to a temporary file: " + e.err.Error()
}

func (e *keyedSpillError) Unwrap() error { return e.err }

type preparedKeyedRequestKey struct{}

type preparedKeyedRequest struct {
	requestURL   *url.URL
	login, key   string
	runRefused   bool
	inFlight     bool
	bodiless     bool
	body         *keyedBody
	digest       string
	size         int64
	err          error
	inspectErr   error
	stopCounting func()
}

func (prepared *preparedKeyedRequest) close() {
	if prepared == nil {
		return
	}
	prepared.body.close()
	prepared.stopCounting()
}

func preparedKeyedRequestOf(r *http.Request) *preparedKeyedRequest {
	prepared, _ := r.Context().Value(preparedKeyedRequestKey{}).(*preparedKeyedRequest)
	if prepared == nil || prepared.requestURL != r.URL {
		return nil
	}
	return prepared
}

type keyedRequestInspector func(r *http.Request, discarded bool) (established bool, refusal error)

func (s *server) prepareKeyedRequest(
	w http.ResponseWriter, r *http.Request, mounted *apiRoute, wildcards []string, route keyedRoute, inspect keyedRequestInspector,
) (*http.Request, *preparedKeyedRequest, bool) {
	key, present, err := requestKeyHeader(r)
	switch {
	case !present:
		if inspect != nil {
			if _, refusal := inspect(r, false); refusal != nil {
				s.writeHandlerError(w, r, refusal)
				return r, nil, false
			}
		}
		return r, nil, true
	case err != nil:
		s.refuseKeyed(w, r, route, err, nil)
		return r, nil, false
	}
	return s.prepareKeyedBody(w, r, mounted, wildcards, route, key, inspect)
}

func (s *server) prepareKeyedBody(
	w http.ResponseWriter, r *http.Request, mounted *apiRoute, wildcards []string, route keyedRoute, key string, inspect keyedRequestInspector,
) (inspected *http.Request, prepared *preparedKeyedRequest, ready bool) {
	prepared = &preparedKeyedRequest{
		requestURL: r.URL, key: key, bodiless: r.Body == nil || r.Body == http.NoBody, stopCounting: func() {},
	}
	defer func() {
		if !ready {
			prepared.close()
			prepared = nil
		}
	}()
	if refused, ok := r.Context().Value(goingRunRefusedKey{}).(goingRunRefused); ok {
		prepared.login, prepared.key, prepared.runRefused = refused.login, refused.key, true
	} else {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return r, prepared, false
		}
		if r.ContentLength > mounted.BodyLimit.Bytes {
			s.refuseKeyed(w, r, route, mounted.BodyLimit.TooLarge, nil)
			return r, prepared, false
		}
		prepared.login = requestKeyLogin(caller, human)
		var err error
		prepared.inFlight, err = s.requestKeyInFlight(r.Context(), prepared.login, key)
		if err != nil {
			w.Header().Set(contracts.IdempotencyKeyHeader, key)
			s.refuseKeyed(w, r, route, err, nil)
			return r, prepared, false
		}
	}
	if prepared.bodiless {
		r.Body = http.NoBody
	}
	if !prepared.runRefused {
		r.Body, prepared.stopCounting = s.receiving.start(prepared.login, key, r.Body, r.ContentLength)
	}
	r = r.WithContext(context.WithValue(r.Context(), preparedKeyedRequestKey{}, prepared))
	if prepared.inFlight {
		if s.repeatFoundInFlight != nil {
			s.repeatFoundInFlight()
		}
		if expectsContinue(r) {
			return r, prepared, true
		}
	}
	established, refusal := true, error(nil)
	if prepared.inFlight || prepared.runRefused {
		established, refusal = s.discardKeyedRequest(w, r, mounted, wildcards, prepared, inspect)
	} else {
		digest := sha256.New()
		writeRequestFields(digest, r, mounted.Method, mounted.Pattern, wildcards)
		prepared.body, prepared.err = readKeyedBody(r.Body, digest, r.Header.Get("Content-Type"), mounted.BodyLimit.Bytes)
		prepared.digest, prepared.size = hex.EncodeToString(digest.Sum(nil)), prepared.body.size
	}
	if inspect == nil || prepared.err != nil || prepared.size > mounted.BodyLimit.Bytes {
		return r, prepared, true
	}
	if prepared.body != nil {
		if err := prepared.restoreBody(r); err != nil {
			s.writeHandlerError(w, r, err)
			return r, prepared, false
		}
		established, refusal = inspect(r, false)
	}
	if refusal == nil {
		return r, prepared, true
	}
	if established {
		s.writeHandlerError(w, r, refusal)
		return r, prepared, false
	}
	prepared.inspectErr = refusal
	return r, prepared, true
}

func (prepared *preparedKeyedRequest) restoreBody(r *http.Request) error {
	if prepared.bodiless {
		r.Body = http.NoBody
		return nil
	}
	body, err := prepared.body.reader()
	if err != nil {
		return fmt.Errorf("reread a keyed request's body: %w", err)
	}
	r.Body = io.NopCloser(body)
	return nil
}

type keyedDigestReader struct {
	io.Reader
	size int64
	err  error
}

func (read *keyedDigestReader) Read(p []byte) (int, error) {
	n, err := read.Reader.Read(p)
	read.size += int64(n)
	if err != nil && err != io.EOF {
		read.err = err
	}
	return n, err
}

func (s *server) discardKeyedRequest(
	w http.ResponseWriter, r *http.Request, mounted *apiRoute, wildcards []string, prepared *preparedKeyedRequest, inspect keyedRequestInspector,
) (established bool, refusal error) {
	digest := sha256.New()
	writeRequestFields(digest, r, mounted.Method, mounted.Pattern, wildcards)
	target, flush := bodyDigest(digest, r.Header.Get("Content-Type"))
	read := &keyedDigestReader{Reader: io.TeeReader(io.LimitReader(r.Body, mounted.BodyLimit.Bytes+1), target)}
	r.Body = io.NopCloser(read)
	lift := s.readFor(w)
	established = true
	if inspect != nil {
		established, refusal = inspect(r, true)
	}
	_, _ = io.Copy(io.Discard, read)
	if read.err == nil && read.size <= mounted.BodyLimit.Bytes {
		lift()
	}
	flush()
	r.Body = http.NoBody
	prepared.digest, prepared.size, prepared.err = hex.EncodeToString(digest.Sum(nil)), read.size, read.err
	return established, refusal
}

type spillWriter struct{ file *os.File }

func (w spillWriter) Write(p []byte) (int, error) {
	n, err := w.file.Write(p)
	if err != nil {
		return n, &keyedSpillError{err: err}
	}
	return n, nil
}

func readKeyedBody(body io.Reader, digest io.Writer, contentType string, limit int64) (*keyedBody, error) {
	read := &keyedBody{}
	target, flush := bodyDigest(digest, contentType)
	source := io.TeeReader(io.LimitReader(body, limit+1), target)
	inMemory := int64(keyedBodyInMemory)
	if limit <= inMemory {
		inMemory = limit + 1
	}
	var head bytes.Buffer
	n, err := io.CopyN(&head, source, inMemory)
	read.head, read.size = head.Bytes(), n
	switch {
	case err != nil && !errors.Is(err, io.EOF):
		return read, err
	case err == nil && n <= limit:
		spill, err := os.CreateTemp("", "dispatch-keyed-body-*")
		if err != nil {
			return read, &keyedSpillError{err: err}
		}
		read.spill = spill
		rest, err := io.Copy(spillWriter{file: spill}, source)
		read.size += rest
		if err != nil {
			return read, err
		}
	}
	flush()
	return read, nil
}

func bodyDigest(digest io.Writer, contentType string) (target io.Writer, flush func()) {
	if mediaType, parameters, err := mime.ParseMediaType(contentType); err == nil &&
		strings.HasPrefix(mediaType, "multipart/") && parameters["boundary"] != "" {
		mask := &boundaryMask{w: digest, boundary: []byte(parameters["boundary"])}
		return mask, mask.flush
	}
	return digest, func() {}
}

func (b *keyedBody) reader() (io.Reader, error) {
	if b.spill == nil {
		return bytes.NewReader(b.head), nil
	}
	if _, err := b.spill.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.MultiReader(bytes.NewReader(b.head), b.spill), nil
}

func (b *keyedBody) close() {
	if b == nil || b.spill == nil {
		return
	}
	name := b.spill.Name()
	_ = b.spill.Close()
	_ = os.Remove(name)
}

type boundaryMask struct {
	w        io.Writer
	boundary []byte
	pending  []byte
}

func (m *boundaryMask) Write(p []byte) (int, error) {
	m.pending = append(m.pending, p...)
	for {
		at := bytes.Index(m.pending, m.boundary)
		if at < 0 {
			break
		}
		m.w.Write(m.pending[:at])
		m.w.Write(maskedBoundary)
		m.pending = m.pending[at+len(m.boundary):]
	}
	if keep := len(m.boundary) - 1; len(m.pending) > keep {
		m.w.Write(m.pending[:len(m.pending)-keep])
		m.pending = append(m.pending[:0], m.pending[len(m.pending)-keep:]...)
	}
	return len(p), nil
}

func (m *boundaryMask) flush() {
	m.w.Write(m.pending)
	m.pending = nil
}

type filePickerUpload struct {
	artifactID string
	version    int
}

const storedFilePickerUpload = storedSuccessorValue + "file-picker upload"

func takeFilePickerUpload(headers http.Header) filePickerUpload {
	values, ok := headers[storedFilePickerUpload]
	if !ok {
		return filePickerUpload{}
	}
	delete(headers, storedFilePickerUpload)
	if len(values) != 2 || values[0] == "" {
		return filePickerUpload{}
	}
	version, err := strconv.Atoi(values[1])
	if err != nil || version <= 0 {
		return filePickerUpload{}
	}
	return filePickerUpload{artifactID: values[0], version: version}
}

type heldRequestKey struct {
	login            string
	key              string
	digest           string
	method           string
	path             string
	sourceRelation   string
	sourceID         string
	authorized       bool
	attempt          int
	status           *int
	headers          http.Header
	linkValues       map[string][]string
	filePickerUpload filePickerUpload
	recipients       *model.WriteRecipients
	refusalItems     []refusalItem
	response         []byte
	kept             bool
	recovery         json.RawMessage
	finished         bool
	committed        bool
	lapsed           bool
	expired          bool
}

type keyState int

const (
	keyExpired keyState = iota
	keyReused
	keyRecovered
	keyAnswered
	keyInFlight
	keyCommitted
	keyAbandoned
)

func (held heldRequestKey) state(digest string, route keyedRoute) keyState {
	switch {
	case held.expired:
		return keyExpired
	case held.digest != digest:
		return keyReused
	case route.resumes:
		return held.resumedState()
	case held.recovery != nil && route.replay != nil && (held.status != nil || held.lapsed):
		return keyRecovered
	case held.status != nil:
		return keyAnswered
	case !held.lapsed:
		return keyInFlight
	case held.committed || held.recovery != nil:
		return keyCommitted
	default:
		return keyAbandoned
	}
}

func (held heldRequestKey) resumedState() keyState {
	switch {
	case held.status != nil && held.recovery != nil && *held.status >= 200 && *held.status <= 299:
		return keyRecovered
	case held.status != nil:
		return keyAnswered
	case !held.lapsed:
		return keyInFlight
	case held.finished:
		return keyRecovered
	default:
		return keyAbandoned
	}
}

func (held heldRequestKey) storedSuccess() []byte {
	if held.status == nil || *held.status < 200 || *held.status > 299 || !held.kept {
		return nil
	}
	return held.response
}

func (s *server) requestKeyInFlight(ctx context.Context, login, key string) (bool, error) {
	var inFlight bool
	err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select status is null and coalesce(leased_at >= now() - make_interval(secs => $3), false)
			from request_keys
			where login = $1 and idempotency_key = $2 and created_at >= now() - make_interval(secs => $4)
		`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(&inFlight)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up an idempotency key: %w", err)
	}
	return inFlight, nil
}

func (s *server) requestKeyAnswersItself(ctx context.Context, login, key string) (bool, error) {
	var answers bool
	err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select status is not null or coalesce(leased_at >= now() - make_interval(secs => $3), false)
			       or committed_at is not null or recovery is not null
			from request_keys
			where login = $1 and idempotency_key = $2 and created_at >= now() - make_interval(secs => $4)
		`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(&answers)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up an idempotency key: %w", err)
	}
	return answers, nil
}

func (s *server) lookUpRequestKeyAnswers(ctx context.Context, w http.ResponseWriter, r *http.Request, login, key string) (answers, failed bool) {
	answers, err := s.requestKeyAnswersItself(ctx, login, key)
	if err != nil {
		w.Header().Set(contracts.IdempotencyKeyHeader, key)
		s.writeHandlerError(w, r, err)
		return false, true
	}
	return answers, false
}

func (s *server) claimRequestKey(
	w http.ResponseWriter, r *http.Request, login, key, digest string, route keyedRoute,
) (claim requestKeyClaim, answered bool) {
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
	defer cancel()
	pool := s.deps.Store.Pool
	var recovery json.RawMessage
	for range keyedClaimTries {
		claim = requestKeyClaim{login: login, key: key, digest: digest}
		recovery = nil
		relation, source := keyedPathSource(r)
		if ownAgentMarkRoute(r) {
			relation, source = agentMarkRecoverySource, r.PathValue("id")
			// The commit step passes over a mark that wrote nothing, so its repeat runs again. A caller from
			// whom rows can be hidden must not count twice, so theirs is marked in either case.
			if s.callerMissesRows(r) {
				claim.agentMarkID = source
			}
			claim.agentMarkRefusal = new(*agentMarkRecovery)
		}
		err := store.AsOwnerIn(ctx, pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
			return q.QueryRow(ctx, `
				insert into request_keys (login, idempotency_key, request_digest, method, path, source_relation, source_id)
				values ($1, $2, $3, $4, $5, nullif($6, ''), nullif($7, ''))
				on conflict do nothing
				returning attempt
			`, login, key, digest, r.Method, r.URL.Path, relation, source).Scan(&claim.attempt)
		})
		if err == nil {
			return claim, false
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			s.refuseKeyed(w, r, route, fmt.Errorf("claim an idempotency key: %w", err), nil)
			return claim, true
		}
		held, found, err := s.readHeldRequestKey(ctx, login, key)
		if err != nil {
			s.refuseKeyed(w, r, route, err, nil)
			return claim, true
		}
		if !found {
			continue
		}
		state := held.state(digest, route)
		if s.answerHeldKey(w, r, key, held, state, route) {
			return claim, true
		}
		if state == keyExpired {
			if _, err := s.execRequestKey(ctx, `
				delete from request_keys
				where login = $1 and idempotency_key = $2 and created_at < now() - make_interval(secs => $3)
			`, login, key, contracts.IdempotencyKeyTTL.Seconds()); err != nil {
				s.refuseKeyed(w, r, route, fmt.Errorf("expire an idempotency key: %w", err), nil)
				return claim, true
			}
			continue
		}
		recovery = held.recovery
		var tag pgconn.CommandTag
		if route.resumes {
			tag, err = s.execRequestKey(ctx, `
				update request_keys set attempt = attempt + 1, leased_at = now()
				where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
				  and (recovery is null or not coalesce((recovery->>'`+pointFinished+`')::boolean, false))
			`, login, key, held.attempt)
		} else {
			tag, err = s.execRequestKey(ctx, `
				update request_keys set attempt = attempt + 1, leased_at = now(),
					source_relation = case when $4::text = '`+agentMarkRecoverySource+`' then $4 else source_relation end,
					source_id = case when $4::text = '`+agentMarkRecoverySource+`' then $5 else source_id end
				where login = $1 and idempotency_key = $2 and attempt = $3
				  and status is null and recovery is null and committed_at is null
			`, login, key, held.attempt, relation, source)
		}
		if err != nil {
			s.refuseKeyed(w, r, route, fmt.Errorf("take over an idempotency key: %w", err), nil)
			return claim, true
		}
		if tag.RowsAffected() == 1 {
			claim.attempt = held.attempt + 1
			return claim, false
		}
	}
	s.writeKeyInFlight(w, r, route, key, recovery)
	return claim, true
}

func (s *server) readHeldRequestKey(ctx context.Context, login, key string) (held heldRequestKey, found bool, err error) {
	held.login, held.key = login, key
	var relation, source *string
	err = store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select request_digest, method, path, source_relation, source_id, attempt, status, headers, response,
			       response is not null, `+recoveryPointRead+`, coalesce((recovery->>'`+pointFinished+`')::boolean, false),
			       committed_at is not null,
			       leased_at is null or leased_at < now() - make_interval(secs => $3),
			       created_at < now() - make_interval(secs => $4)
			from request_keys where login = $1 and idempotency_key = $2
		`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(
			&held.digest, &held.method, &held.path, &relation, &source, &held.attempt, &held.status, &held.headers,
			&held.response, &held.kept, &held.recovery, &held.finished, &held.committed, &held.lapsed, &held.expired,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return held, false, nil
	}
	if err != nil {
		return held, false, fmt.Errorf("read an idempotency key: %w", err)
	}
	if relation != nil {
		held.sourceRelation = *relation
	}
	if source != nil {
		held.sourceID = *source
	}
	held.recipients = takeStoredWriteRecipients(held.headers)
	held.refusalItems = takeStoredRefusalItems(held.headers)
	held.linkValues = takeSuccessorValues(held.headers)
	held.filePickerUpload = takeFilePickerUpload(held.headers)
	filterKeyedHeaders(held.headers)
	delete(held.headers, tokenExpiresHeader)
	return held, true, nil
}

func filterKeyedHeaders(headers http.Header) {
	for name, values := range headers {
		if canonical := http.CanonicalHeaderKey(name); canonical != name {
			if prior := headers[canonical]; len(prior) != 0 {
				values = append(prior[:len(prior):len(prior)], values...)
			}
			headers[canonical] = values
			delete(headers, name)
		}
	}
	hopheader.Remove(headers)
}

func (s *server) answerHeldKey(
	w http.ResponseWriter, r *http.Request, key string, held heldRequestKey, state keyState, route keyedRoute,
) bool {
	if s.answerAgentMarkControl(w, r, key, held, state, route) {
		return true
	}
	if state == keyReused {
		readable, err := s.keyedAnswerReadable(r, held)
		if err != nil {
			s.refuseKeyed(w, r, route, err, nil)
			return true
		}
		if !readable {
			s.refuseKeyed(w, r, route, errorf(apicode.KeyReused,
				"%s %q was already used with different content; this request was not run: a changed request needs a new key",
				contracts.IdempotencyKeyHeader, key), nil)
			return true
		}
		held.authorized = true
	}
	if state != keyExpired && state != keyAbandoned {
		if !s.authorizeKeyedAnswer(w, r, held) {
			return true
		}
		held.authorized = true
	}
	if prepared := preparedKeyedRequestOf(r); prepared != nil && prepared.inspectErr != nil {
		success := state == keyRecovered || state == keyAnswered && held.status != nil &&
			*held.status >= http.StatusOK && *held.status < http.StatusMultipleChoices
		if success {
			w.Header().Del(contracts.IdempotencyKeyHeader)
			w.Header().Del(contracts.IdempotencyReplayedHeader)
			s.writeHandlerError(w, r, prepared.inspectErr)
			return true
		}
	}
	if state != keyRecovered || !route.resumes {
		// A credential that lists a project wrote there by its list, so its repeat reads that write by the
		// list too. A replay that resumes its write runs as the write does, under the request's own viewer.
		r = r.WithContext(withWriteViewer(r.Context()))
	}
	switch state {
	case keyReused:
		earlier := fmt.Sprintf("%s %s with different content", held.method, held.path)
		if held.path != r.URL.Path && viewerHidesRows(r.Context()) {
			earlier = "another request"
		}
		s.refuseKeyed(w, r, route, errorf(apicode.KeyReused,
			"%s %q was already used for %s; this request was not run: a changed request needs a new key",
			contracts.IdempotencyKeyHeader, key, earlier), nil)
	case keyRecovered:
		stored := held.storedSuccess()
		if stored != nil && !route.resumes {
			ended, err := s.answerEndedByDelete(r.Context(), held)
			if err != nil {
				s.refuseKeyed(w, r, route, err, nil)
				return true
			}
			if ended {
				stored = nil
			}
		}
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		route.replay(w, r, held, stored)
	case keyAnswered:
		s.replayAnswer(w, r, route, held)
	case keyInFlight:
		s.writeKeyInFlight(w, r, route, key, held.recovery)
	case keyCommitted:
		s.writeKeyCommitted(w, r, route, key, held)
	default:
		return false
	}
	return true
}

func (s *server) answerDrainedRepeat(w http.ResponseWriter, r *http.Request, mounted apiRoute, prepared *preparedKeyedRequest, route keyedRoute) {
	if expectsContinue(r) {
		w.Header().Set(contracts.IdempotencyKeyHeader, prepared.key)
		s.writeUnjudgedKeyInFlight(w, r, route, prepared.login, prepared.key)
		return
	}
	s.answerFromKeyAlone(w, r, mounted, prepared, route, func(w http.ResponseWriter, stopped bool, freed json.RawMessage) {
		if stopped {
			s.writeUnjudgedKeyInFlight(w, r, route, prepared.login, prepared.key)
			return
		}
		s.writeKeyFreed(w, r, route, prepared.key, freed)
	})
}

func (s *server) answerRefusedRun(w http.ResponseWriter, r *http.Request, mounted apiRoute, prepared *preparedKeyedRequest, route keyedRoute) {
	s.answerFromKeyAlone(w, r, mounted, prepared, route, func(w http.ResponseWriter, _ bool, _ json.RawMessage) {
		writeGoingRequestNotFound(w, r)
	})
}

func (s *server) answerFromKeyAlone(
	w http.ResponseWriter, r *http.Request, mounted apiRoute, prepared *preparedKeyedRequest, route keyedRoute,
	unanswered func(w http.ResponseWriter, stopped bool, freed json.RawMessage),
) {
	login, key := prepared.login, prepared.key
	switch {
	case prepared.err != nil:
		w.Header().Set("Connection", "close")
		w.Header().Set(contracts.IdempotencyKeyHeader, key)
		unanswered(w, true, nil)
		return
	case prepared.size > mounted.BodyLimit.Bytes:
		s.refuseKeyed(w, r, route, mounted.BodyLimit.TooLarge, nil)
		return
	}
	w.Header().Set(contracts.IdempotencyKeyHeader, key)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
	defer cancel()
	held, found, err := s.readHeldRequestKey(ctx, login, key)
	if err != nil {
		s.refuseKeyed(w, r, route, err, nil)
		return
	}
	var freed json.RawMessage
	if found {
		state := held.state(prepared.digest, route)
		if s.answerHeldKey(w, r, key, held, state, route) {
			return
		}
		if state == keyAbandoned {
			freed = held.recovery
		}
	}
	unanswered(w, false, freed)
}

func (s *server) writeKeyFreed(w http.ResponseWriter, r *http.Request, route keyedRoute, key string, recovery json.RawMessage) {
	refusal := errorf(apicode.KeyInFlight,
		"the first request under %s %q ended while this one's body arrived, and this one, whose body was not kept, was not run: ask again under the same key",
		contracts.IdempotencyKeyHeader, key)
	refusal.retryAfter = 1
	s.refuseKeyed(w, r, route, refusal, recovery)
}

func (s *server) writeKeyInFlight(w http.ResponseWriter, r *http.Request, route keyedRoute, key string, recovery json.RawMessage) {
	refusal := errorf(apicode.KeyInFlight,
		"the first request under %s %q is still running; this one was not run: ask again under the same key",
		contracts.IdempotencyKeyHeader, key)
	refusal.retryAfter = 1
	s.refuseKeyed(w, r, route, refusal, recovery)
}

func (s *server) writeUnjudgedKeyInFlight(w http.ResponseWriter, r *http.Request, route keyedRoute, login, key string) {
	if route.refuse == nil && !viewerHidesRows(r.Context()) {
		s.writeKeyInFlight(w, r, route, key, nil)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
	defer cancel()
	r = r.WithContext(ctx)
	held, found, err := s.readHeldRequestKey(ctx, login, key)
	if err != nil {
		s.refuseKeyed(w, r, route, err, nil)
		return
	}
	if s.answerUndigestedAgentMark(w, r, key, held, found, route) {
		return
	}
	var recovery json.RawMessage
	if found {
		if !s.authorizeKeyedAnswer(w, r, held) {
			return
		}
		recovery = held.recovery
	}
	s.writeKeyInFlight(w, r, route, key, recovery)
}

func (s *server) writeKeyCommitted(w http.ResponseWriter, r *http.Request, route keyedRoute, key string, held heldRequestKey) {
	s.refuseKeyed(w, r, route, errorf(apicode.KeyCommitted,
		"the write under %s %q (%s %s) landed, but Dispatch lost its answer, so it is not run again and has no answer to replay: read what it wrote",
		contracts.IdempotencyKeyHeader, key, held.method, held.path), nil)
}

func (s *server) replayAnswer(w http.ResponseWriter, r *http.Request, route keyedRoute, held heldRequestKey) {
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	hidesRows := resolved && !access.SeesEveryRow(viewer)
	if hidesRows && held.status != nil && *held.status >= 200 && *held.status <= 299 {
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		if s.replayGoingRunState(w, r, held) {
			return
		}
		w.Header().Del(contracts.IdempotencyReplayedHeader)
	}
	if route.reread != nil {
		if id := keyedAnswerPost(held.storedSuccess()); id != "" {
			w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
			if !hidesRows {
				recordStoredSuccessorValues(r, held.linkValues)
				maps.Copy(w.Header(), held.headers)
				route.reread(s, w, r, id, *held.status, held.response)
				return
			}
			fresh := &keyedAnswer{w: w, request: r, rereads: &held}
			route.reread(s, fresh, r, id, *held.status, held.response)
			fresh.deliver()
			return
		}
	}
	ended, err := s.answerEndedByDelete(r.Context(), held)
	if err != nil {
		s.refuseKeyed(w, r, route, err, nil)
		return
	}
	s.replayStoredAnswer(w, r, route, held, ended)
}

func (s *server) replayStoredAnswer(w http.ResponseWriter, r *http.Request, route keyedRoute, held heldRequestKey, ended bool) {
	if !s.authorizeKeyedAnswer(w, r, held) {
		return
	}
	if held.kept && !ended {
		if route.authorizeStoredAnswer != nil && !route.authorizeStoredAnswer(w, r, *held.status, held.response) {
			return
		}
		readable, err := s.readsKeptRefusal(r.Context(), held)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		body, projected, err := projectKeptIssueKeys(r.Context(), s.deps.Store.Pool, *held.status, held.response)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		body, projectedAuxiliary, err := s.projectKeyedAnswer(r.Context(), body)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		projected = projected || projectedAuxiliary
		if !readable {
			if body, err = withholdRefusal(r.Context(), *held.status, body); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		headers := held.headers
		if projected || !readable {
			headers = headers.Clone()
			headers.Del("Content-Length")
		}
		if projected {
			headers.Del("Location")
			headers.Del("Link")
			headers.Del("ETag")
		}
		body = s.refreshKeyedRecipients(r.Context(), body)
		recipients := held.recipients
		if recipients != nil && wantsWriteRecipients(r) {
			recipients = s.replayedWriteRecipients(r.Context(), s.visibleReplayRecipients(r.Context(), recipients))
		}
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		recordStoredSuccessorValues(r, held.linkValues)
		if err := deliverWriteAnswer(w, r, *held.status, headers, body, recipients); err == nil && held.filePickerUpload.artifactID != "" {
			accesslog.NoteFilePickerUpload(r.Context(), held.filePickerUpload.artifactID, held.filePickerUpload.version)
		}
		return
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	cause := fmt.Sprintf("it was larger than the %d bytes a key keeps", keyedAnswerKept)
	if ended {
		cause = "it holds a comment or a message that was deleted, or a document version name a delete replaced"
	}
	if held.committed {
		message := fmt.Sprintf("Dispatch ran this request and answered %d, but that answer is not replayed, since %s: read what the request wrote to see it", *held.status, cause)
		s.refuseAnswerNotKept(w, r, route, held, message)
		return
	}
	message := fmt.Sprintf("Dispatch answered %d to this request, but that answer is not kept, since %s: the request wrote nothing, so it may be sent again under a new %s", *held.status, cause, contracts.IdempotencyKeyHeader)
	s.refuseAnswerNotKept(w, r, route, held, message)
}

func (s *server) refuseAnswerNotKept(w http.ResponseWriter, r *http.Request, route keyedRoute, held heldRequestKey, message string) {
	if route.refuse == nil {
		writeErrorAt(w, r, apicode.AnswerNotKept, *held.status, message)
		return
	}
	err := errorf(apicode.AnswerNotKept, "%s", message)
	err.statusOverride = *held.status
	s.refuseKeyed(w, r, route, err, held.recovery)
}

const answerEndedQuery = `
	select exists (select 1 from comments where id = any($1::uuid[]) and deleted_at is not null)
	    or exists (select 1 from messages where id = any($1::uuid[]) and deleted_at is not null)
	    or exists (
	        select 1 from unnest($2::uuid[], $3::bigint[]) held (artifact_id, number)
	        join artifact_versions v on v.artifact_id = held.artifact_id and v.number = held.number
	        where v.renamed_by_delete is not null
	    )
`

func (s *server) answerEndedByDelete(ctx context.Context, held heldRequestKey) (bool, error) {
	holdings := answerHoldingsOf(held.storedSuccess())
	if len(holdings.ids) == 0 {
		return false, nil
	}
	var ended bool
	if err := s.deps.Store.Pool.QueryRow(ctx, answerEndedQuery,
		holdings.ids, holdings.versionDocuments, holdings.versionNumbers,
	).Scan(&ended); err != nil {
		return false, fmt.Errorf("read whether a delete ended a kept answer: %w", err)
	}
	return ended, nil
}

type answerHoldings struct {
	ids              []string
	versionDocuments []string
	versionNumbers   []int64
}

func answerHoldingsOf(stored []byte) answerHoldings {
	var holdings answerHoldings
	decoder := json.NewDecoder(bytes.NewReader(stored))
	decoder.UseNumber()
	var answer any
	if decoder.Decode(&answer) == nil {
		holdings.hold(answer)
	}
	return holdings
}

func (h *answerHoldings) hold(value any) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			h.hold(item)
		}
	case map[string]any:
		id, named := answerID(value["id"])
		if _, carriesBody := value["body"]; !named && carriesBody {
			id, named = answerID(value["message_id"])
		}
		if named {
			h.ids = append(h.ids, id)
			versions, _ := value["versions"].([]any)
			for _, version := range versions {
				if number, numbered := versionNumber(version); numbered {
					h.versionDocuments = append(h.versionDocuments, id)
					h.versionNumbers = append(h.versionNumbers, number)
				}
			}
		}
		for _, member := range value {
			h.hold(member)
		}
	}
}

func answerID(value any) (string, bool) {
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	id, err := uuid.Parse(text)
	return id.String(), err == nil
}

func versionNumber(version any) (int64, bool) {
	fields, _ := version.(map[string]any)
	number, ok := fields["number"].(json.Number)
	if !ok {
		return 0, false
	}
	value, err := number.Int64()
	return value, err == nil
}

func storedStatus(status int, keepsFailure bool) bool {
	if keepsFailure && status >= http.StatusInternalServerError {
		return true
	}
	return !httpoutage.Is(status) && status != http.StatusUnauthorized
}

func storedAnswer(status int, body []byte, keepsFailure bool) bool {
	switch status {
	case http.StatusForbidden:
		return keptRefusalCode(body) != apicode.IssueCreateScopeRequired.Name()
	case http.StatusServiceUnavailable:
		if !keepsFailure {
			return keptRefusalCode(body) == contracts.CheckStatesUnsettled
		}
	}
	return storedStatus(status, keepsFailure)
}

func keptRefusalCode(body []byte) string {
	var refusal errorBody
	if json.Unmarshal(body, &refusal) != nil {
		return ""
	}
	return refusal.Code
}

func (s *server) settleRequestKey(
	ctx context.Context, r *http.Request, claim requestKeyClaim, answer *keyedAnswer, keepsAnswer, keepsFailure bool,
) {
	status := answer.finalStatus()
	if !storedAnswer(status, answer.body.Bytes(), keepsFailure) || !keepsAnswer {
		s.releaseRequestKey(ctx, claim)
		return
	}
	var response []byte
	if !answer.passed {
		response = append([]byte{}, answer.body.Bytes()...)
	}
	bookkeeping, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), keyedBookkeeping)
	defer cancel()
	headers := maps.Clone(answer.Header())
	filterKeyedHeaders(headers)
	delete(headers, tokenExpiresHeader)
	headers = withSuccessorValues(r, headers)
	if response != nil {
		if answer.recipients != nil {
			encoded, err := json.Marshal(answer.recipients)
			if err != nil {
				slog.Error("dispatch: store a keyed request's recipients", "error", err)
				return
			}
			headers[storedWriteRecipients] = []string{string(encoded)}
		}
		if artifactID, version := accesslog.FilePickerUpload(r.Context()); artifactID != "" && version > 0 {
			headers[storedFilePickerUpload] = []string{artifactID, strconv.Itoa(version)}
		}
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			if err := storeRefusalItems(headers, answer.items.list()); err != nil {
				slog.Error("dispatch: store the items of a keyed refusal", "error", err)
				return
			}
		}
	}
	relation, source := keyedResponseSource(r, status, answer.body.Bytes())
	if claim.agentMarkRefusal != nil && *claim.agentMarkRefusal != nil {
		if err := s.settleAgentMarkInputRefusal(bookkeeping, claim, status, headers, response); err != nil {
			slog.Error("dispatch: store an agent mark's input refusal", "error", err)
		}
		return
	}
	if _, err := s.execRequestKey(bookkeeping, `
		update request_keys
		set status = $4, headers = $5, response = $6, leased_at = null,
		    source_relation = coalesce(nullif($7, ''), source_relation),
		    source_id = coalesce(nullif($8, ''), source_id)
		where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
	`, claim.login, claim.key, claim.attempt, status, headers, response, relation, source); err != nil {
		slog.Error("dispatch: store a keyed request's answer", "status", status, "error", err)
	}
}

// releaseRequestKey runs as the table's owner and names no viewer: a run that its bound cut off may have failed to read
// its own, and the key must be free all the same.
func (s *server) releaseRequestKey(ctx context.Context, claim requestKeyClaim) {
	bookkeeping, cancel := s.clock().WithTimeout(store.WithViewer(context.WithoutCancel(ctx), store.Viewer{}), keyedBookkeeping)
	defer cancel()
	if _, err := s.execRequestKey(bookkeeping, `
		with released as (
			update request_keys set leased_at = null
			where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
			  and (recovery is not null or committed_at is not null)
		)
		delete from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
		  and recovery is null and committed_at is null
	`, claim.login, claim.key, claim.attempt); err != nil {
		slog.Error("dispatch: release a keyed request's key", "error", err)
	}
}

func markRequestKeyCommitted(claim requestKeyClaim, running *atomic.Bool) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		if !running.Load() {
			return nil
		}
		var wrote, marked bool
		err := store.AsOwnerIn(ctx, tx, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
			return q.QueryRow(ctx, `
				with wrote as (
					select txid_current_if_assigned() is not null and exists (
						select 1 from pg_locks l join pg_class c on c.oid = l.relation
						where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.mode = 'RowExclusiveLock'
						  and c.relkind in ('r', 'p') and c.oid not in ('request_keys'::regclass, 'request_key_steps'::regclass)
					) as yes
				), marked as (
					update request_keys set committed_at = coalesce(committed_at, now())
					where login = $1 and idempotency_key = $2 and attempt = $3 and (select yes from wrote)
					returning 1
				)
				select (select yes from wrote), exists (select 1 from marked)
			`, claim.login, claim.key, claim.attempt).Scan(&wrote, &marked)
		})
		if err != nil {
			return fmt.Errorf("mark an idempotency key committed: %w", err)
		}
		if wrote && !marked {
			return errRequestKeyTakenOver
		}
		return nil
	}
}

func outlivingTheClient(r *http.Request) context.Context {
	if _, keyed := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim); keyed {
		return r.Context()
	}
	return context.WithoutCancel(r.Context())
}

type recoveryPoint interface {
	messageRecovery | broadcastRecovery | commentRecovery | statusChangeRecovery | uploadRecovery | definitionRecovery | outageRecovery | agentMarkRecovery | runReportRecovery
}

const recoveryPointRead = `recovery || coalesce((
		select jsonb_build_object(
			'` + pointChanged + `', jsonb_agg(s.entry order by s.id),
			'` + pointMoved + `', coalesce(jsonb_agg(s.moved order by s.id) filter (where s.moved is not null), '[]'))
		from request_key_steps s
		where s.login = request_keys.login and s.idempotency_key = request_keys.idempotency_key
		having count(*) > 0), '{}')`

const requestKeyRecoveryUpdate = `
	update request_keys set recovery = $4
	where login = $1 and idempotency_key = $2 and attempt = $3 and status is null and recovery is null
`

func requestKeyRecoveryArgs[T recoveryPoint](ctx context.Context, point T) (args []any, keyed bool, err error) {
	claim, ok := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !ok {
		return nil, false, nil
	}
	encoded, err := json.Marshal(point)
	if err != nil {
		return nil, false, fmt.Errorf("encode a recovery point: %w", err)
	}
	return []any{claim.login, claim.key, claim.attempt, encoded}, true, nil
}

func bindRequestKeyRecovery[T recoveryPoint](ctx context.Context, tx pgx.Tx, point T) error {
	args, keyed, err := requestKeyRecoveryArgs(ctx, point)
	if err != nil || !keyed {
		return err
	}
	var tag pgconn.CommandTag
	err = store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) error {
		var err error
		tag, err = tx.Exec(ctx, requestKeyRecoveryUpdate, args...)
		return err
	})
	if err != nil {
		return fmt.Errorf("commit a recovery point: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRequestKeyTakenOver
	}
	return nil
}

func queueRequestKeyRecovery[T recoveryPoint](ctx context.Context, b *store.WriteBatch, point T) error {
	args, keyed, err := requestKeyRecoveryArgs(ctx, point)
	if err != nil || !keyed {
		return err
	}
	store.QueueAsOwner(b, store.OwnerMaintainsRequestKeys, func(b *store.WriteBatch) {
		b.Queue("commit a recovery point", requestKeyRecoveryUpdate, args...).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() == 0 {
				return errRequestKeyTakenOver
			}
			return nil
		})
	})
	return nil
}

func replayRecovered[T recoveryPoint](
	s *server, replay func(w http.ResponseWriter, r *http.Request, point T, stored []byte),
) keyedReplay {
	return func(w http.ResponseWriter, r *http.Request, held heldRequestKey, stored []byte) {
		if !s.authorizeKeyedAnswer(w, r, held) {
			return
		}
		var point T
		if err := json.Unmarshal(held.recovery, &point); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read a recovery point: %w", err))
			return
		}
		var previous struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		_ = json.Unmarshal(stored, &previous)
		if previous.Recipients != nil {
			previous.Recipients = s.visibleReplayRecipients(r.Context(), previous.Recipients)
		}
		s.nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
			replay(w, r, point, stored)
		}, previous.Recipients)(w, r)
	}
}

func replayKeptOrRecovered[T recoveryPoint](
	s *server, replay func(w http.ResponseWriter, r *http.Request, point T, stored []byte),
) keyedReplay {
	recover := replayRecovered(s, replay)
	return func(w http.ResponseWriter, r *http.Request, held heldRequestKey, stored []byte) {
		if !s.authorizeKeyedAnswer(w, r, held) {
			return
		}
		if stored != nil {
			s.replayStoredAnswer(w, r, keyedRoute{}, held, false)
			return
		}
		recover(w, r, held, nil)
	}
}

type keyedAnswer struct {
	w          http.ResponseWriter
	request    *http.Request
	header     http.Header
	status     int
	body       bytes.Buffer
	passed     bool
	recipients *model.WriteRecipients
	items      refusalItems
	rereads    *heldRequestKey
}

func (a *keyedAnswer) Header() http.Header {
	if a.header == nil {
		a.header = a.w.Header().Clone()
	}
	return a.header
}

func (a *keyedAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *keyedAnswer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.passed {
		return a.w.Write(p)
	}
	if a.body.Len()+len(p) <= keyedAnswerKept {
		return a.body.Write(p)
	}
	a.passed = true
	a.takeStoredHeaders()
	if a.recipients != nil {
		body := append(a.body.Bytes(), p...)
		err := deliverWriteAnswer(a.w, a.request, a.finalStatus(), a.Header(), body, a.recipients)
		a.body = bytes.Buffer{}
		return len(p), err
	}
	a.writeHeader()
	if _, err := a.w.Write(a.body.Bytes()); err != nil {
		return 0, err
	}
	a.body = bytes.Buffer{}
	return a.w.Write(p)
}

func (a *keyedAnswer) writeHeader() {
	for key, values := range a.header {
		if strings.EqualFold(key, "Vary") {
			mergeWriteVary(a.w.Header(), values)
		} else {
			a.w.Header()[key] = values
		}
	}
	a.w.WriteHeader(a.finalStatus())
}

func (a *keyedAnswer) finalStatus() int {
	if a.status == 0 {
		return http.StatusOK
	}
	return a.status
}

func (a *keyedAnswer) deliver() {
	if a.passed {
		return
	}
	a.takeStoredHeaders()
	_ = deliverWriteAnswer(a.w, a.request, a.finalStatus(), a.Header(), a.body.Bytes(), a.recipients)
}

// takeStoredHeaders gives a reread the headers of the answer that it stands in for. A refusal gets none of
// them, since they can name what the first answer named.
func (a *keyedAnswer) takeStoredHeaders() {
	if a.rereads == nil || a.finalStatus() >= http.StatusBadRequest {
		return
	}
	recordStoredSuccessorValues(a.request, a.rereads.linkValues)
	headers := a.rereads.headers.Clone()
	headers.Del("Content-Length")
	maps.Copy(headers, a.Header())
	a.header = headers
}

func sweepRequestKeys(ctx context.Context, pool *store.Pool) error {
	return deleteSweepBatches(ctx, pool, `
		delete from request_keys where ctid in (
			select ctid from request_keys where created_at < now() - make_interval(secs => $1) limit $2
		)
	`, contracts.IdempotencyKeyTTL.Seconds(), maintenanceSweepBatch)
}
