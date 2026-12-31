package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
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
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	keyedBodyInMemory = 1 << 20

	keyedClaimTries   = 4
	keyedLeaseRenewal = 20 * time.Second
)

const requestKeyAgentToken = "agent-token"

var maskedBoundary = []byte("\x00boundary\x00")

func issueAdmissionReplay(s *server) core.KeyedReplay {
	return core.ReplayRecovered(s.Server, s.replayIssueAdmission)
}
func agentMessageReplay(s *server) core.KeyedReplay {
	return core.ReplayRecovered(s.Server, s.replayAgentMessage)
}
func broadcastReplay(s *server) core.KeyedReplay {
	return core.ReplayRecovered(s.Server, s.replayBroadcast)
}
func issueMessageReplay(s *server) core.KeyedReplay {
	return core.ReplayRecovered(s.Server, s.replayIssueMessage)
}

func statusChangeReplay(s *server) core.KeyedReplay {
	return core.ReplayRecovered(s.Server, s.replayStatusChange)
}

func (s *server) statusChangeKeyedRoute() core.KeyedRoute {
	return v1Route(s, core.PackageRegistries().Declaration(routePostV1IssuesKeyStatusChange)).Keyed()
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

type dropKeyedAnswerKey struct{}

func dropKeyedAnswer(ctx context.Context) {
	if drop, ok := ctx.Value(dropKeyedAnswerKey{}).(*atomic.Bool); ok {
		drop.Store(true)
	}
}

type outsideWriteMayStandKey struct{}

func outsideWriteMayStand(ctx context.Context) {
	if stands, ok := ctx.Value(outsideWriteMayStandKey{}).(*atomic.Bool); ok {
		stands.Store(true)
	}
}

const pointOutside = "outside"

func (s *server) beforeOutsideWrite(ctx context.Context) error {
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	if !keyed || claim.Generation == "" {
		return nil
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		update request_keys set recovery = coalesce(recovery, jsonb_build_object('`+pointOutside+`', attempt))
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
	`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
	if err != nil {
		return fmt.Errorf("store the recovery point of a write outside the database: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return core.ErrRequestKeyTakenOver
	}
	return tx.Commit(ctx)
}

func (s *server) keyedWrites(mounted core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	method, pattern := mounted.Method, mounted.Pattern
	wildcards := core.PatternWildcards(pattern)
	keepsAnswer := !mounted.AnswerHoldsSecret
	run := s.slowed(handler)
	base := mounted.Keyed()
	base.SeesKept = s.seesKept(mounted)
	if missing := mounted.HidesRow; missing != nil {
		base.ReadsRow = func(w http.ResponseWriter, r *http.Request) bool {
			return s.RequireCallerReads(&core.ReplayedRefusal{ResponseWriter: w}, r, missing(r.PathValue("id")), mounted.ProjectOf)
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		prepared := preparedKeyedRequestOf(r)
		var key core.ParsedRequestKey
		present, err := prepared != nil, error(nil)
		if prepared != nil {
			key = prepared.key
		} else {
			key, present, err = core.RequestKeyHeader(r)
		}
		if present && mounted.AuthorizeRequestKey != nil && !mounted.AuthorizeRequestKey(w, r) {
			return
		}
		route := base
		if mounted.KeyedFor != nil {
			if selected, ok := mounted.KeyedFor(r); ok {
				route = selected
				route.SeesKept = base.SeesKept
			}
		}
		if prepared == nil {
			invocation, invocationErr := parseInvocation(r)
			if invocationErr != nil {
				s.RefuseKeyed(w, r, route, invocationErr, nil)
				return
			}
			r = withInvocation(r, invocation)
		}
		if route.Unkeyed && invocationOf(r) != nil {
			route = base
		}
		if !present {
			if mounted.RequiresRequestKey {
				s.RefuseKeyed(w, r, route, core.Errorf(apicode.KeyInvalid, "%s is required", contracts.IdempotencyKeyHeader), nil)
				return
			}
			slog.Debug("dispatch: a write without an Idempotency-Key runs unkeyed", "method", method, "route", pattern)
			handler(w, r)
			return
		}
		if err != nil {
			s.RefuseKeyed(w, r, route, err, nil)
			return
		}
		if route.Unkeyed {
			if _, refused := r.Context().Value(goingRunRefusedKey{}).(goingRunRefused); refused {
				writeGoingRequestNotFound(w, r)
				return
			}
			handler(w, r)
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
		login := prepared.login
		replayDurable := route.ReplayBeforeClaim != nil && !prepared.runRefused && prepared.inspectErr == nil &&
			prepared.err == nil && prepared.digest != "" && prepared.size <= mounted.BodyLimit.Bytes
		if replayDurable && prepared.storageKey != "" && route.ReplayBeforeClaim(w, r, login, prepared.storageKey, prepared.digest) {
			return
		}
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
			key.Echo(w)
			s.RefuseKeyed(w, r, route, prepared.err, nil)
			return
		case prepared.err != nil:
			s.RefuseKeyed(w, r, route, core.UnreadableBody(r, prepared.err), nil)
			return
		case prepared.size > mounted.BodyLimit.Bytes:
			s.RefuseKeyed(w, r, route, core.BodyLimitRefusal(mounted.BodyLimit), nil)
			return
		}
		if err := core.CheckCommentAfterBody(r); err != nil {
			s.RefuseKeyed(w, r, route, err, nil)
			return
		}
		if err := prepared.restoreBody(r); err != nil {
			key.Echo(w)
			s.RefuseKeyed(w, r, route, err, nil)
			return
		}

		key.Echo(w)
		claim, answered := s.claimRequestKey(w, r, login, key.Logical, prepared.digest, route)
		if answered {
			return
		}
		if replayDurable && route.ReplayBeforeClaim(w, r, login, claim.Key, prepared.digest) {
			s.releaseRequestKey(r.Context(), claim)
			return
		}
		s.Detached.Begin(1)
		defer s.Detached.Done()
		detached, stop := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), s.keyedRunLimit())
		defer stop()
		stopRenewing := s.renewRequestKeyLease(detached, claim)
		answer := &core.KeyedAnswer{W: w, Request: r}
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
		var dropsAnswer, readChecked, outsideMayStand atomic.Bool
		runs := context.WithValue(detached, core.RequestKeyClaimKey{}, claim)
		runs = context.WithValue(runs, dropKeyedAnswerKey{}, &dropsAnswer)
		runs = context.WithValue(runs, core.ReadCheckPassedKey{}, &readChecked)
		runs = context.WithValue(runs, outsideWriteMayStandKey{}, &outsideMayStand)
		runs = store.WithBeforeCommit(runs, markRequestKeyCommitted(claim, &running, func() string { return accesslog.ActingSession(r.Context()) }))
		if prepared.inspectErr != nil {
			s.WriteHandlerError(answer, r.WithContext(runs), prepared.inspectErr)
		} else {
			run(answer, r.WithContext(runs))
		}
		stopRenewing()
		running.Store(false)
		refusal, named := s.invocationRefusal(r, answer)
		keepsSteps := len(refusal) <= core.KeyedAnswerKept
		if named && keepsSteps {
			answer.ReplaceBody(refusal)
		}
		s.settleRequestKey(detached, r, claim, answer, keepsAnswer && !dropsAnswer.Load(),
			route.ReadsRow != nil && !readChecked.Load(), outsideMayStand.Load())
		if named && !keepsSteps {
			answer.ReplaceBody(refusal)
		}
		if dropsAnswer.Load() {
			w.Header().Del(contracts.IdempotencyKeyHeader)
			answer.Header().Del(contracts.IdempotencyKeyHeader)
		}
		settled = true
		answer.Deliver()
	}
}

func (s *server) keyLease() time.Duration {
	if s.RequestKeyLease > 0 {
		return s.RequestKeyLease
	}
	return contracts.IdempotencyLease
}

func (s *server) keyedRunLimit() time.Duration {
	if s.RequestKeyRunLimit > 0 {
		return s.RequestKeyRunLimit
	}
	return contracts.IdempotencyRunLimit
}

func (s *server) renewRequestKeyLease(run context.Context, claim core.RequestKeyClaim) (stop func()) {
	every := keyedLeaseRenewal
	if s.RequestKeyRenewal > 0 {
		every = s.RequestKeyRenewal
	}
	stopped, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		ticker := clock.NewTicker(s.Clock(), every, false)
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

func (s *server) renewRequestKey(claim core.RequestKeyClaim) bool {
	ctx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(context.Background()), core.KeyedBookkeeping)
	defer cancel()
	tag, err := s.Deps.Store.Pool.Exec(ctx, `
		update request_keys set leased_at = now()
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4
		  and status is null and leased_at is not null
	`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
	if err != nil {
		slog.Warn("dispatch: renew a keyed request's lease", "error", err)
		return true
	}
	return tag.RowsAffected() == 1
}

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
		return core.ServiceLoginPrefix + *actor.Service
	default:
		return requestKeyAgentToken
	}
}

func writeRequestFields(digest hash.Hash, r *http.Request, method, pattern string, wildcards []string) {
	field := func(value string) {
		var length [binary.MaxVarintLen64]byte
		digest.Write(length[:binary.PutUvarint(length[:], uint64(len(value)))])
		io.WriteString(digest, value)
	}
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

type keyedSpillError struct{ err error }

func (e *keyedSpillError) Error() string {
	return "spool a keyed request's body to a temporary file: " + e.err.Error()
}

func (e *keyedSpillError) Unwrap() error { return e.err }

type preparedKeyedRequestKey struct{}

type preparedKeyedRequest struct {
	requestURL   *url.URL
	login        string
	key          core.ParsedRequestKey
	storageKey   string
	runRefused   bool
	inFlight     bool
	bodiless     bool
	body         *core.KeyedBody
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
	prepared.body.Close()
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
	w http.ResponseWriter, r *http.Request, mounted *core.ApiRoute, wildcards []string, route core.KeyedRoute, inspect keyedRequestInspector,
) (*http.Request, *preparedKeyedRequest, bool) {
	key, present, err := core.RequestKeyHeader(r)
	switch {
	case !present:
		if inspect != nil {
			if _, refusal := inspect(r, false); refusal != nil {
				s.WriteHandlerError(w, r, refusal)
				return r, nil, false
			}
		}
		return r, nil, true
	case err != nil:
		s.RefuseKeyed(w, r, route, err, nil)
		return r, nil, false
	}
	return s.prepareKeyedBody(w, r, mounted, wildcards, route, key, inspect)
}

func (s *server) prepareKeyedBody(
	w http.ResponseWriter, r *http.Request, mounted *core.ApiRoute, wildcards []string, route core.KeyedRoute, key core.ParsedRequestKey, inspect keyedRequestInspector,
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
		prepared.login, prepared.storageKey, prepared.runRefused = refused.login, refused.key, true
	} else {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return r, prepared, false
		}
		if r.ContentLength > mounted.BodyLimit.Bytes {
			s.RefuseKeyed(w, r, route, core.BodyLimitRefusal(mounted.BodyLimit), nil)
			return r, prepared, false
		}
		prepared.login = requestKeyLogin(caller, human)
		storageKey, found, err := s.resolveInvocationKey(r.Context(), prepared.login, invocationOf(r), key.Logical)
		if err == nil && found {
			prepared.storageKey = storageKey
			prepared.inFlight, err = s.requestKeyInFlight(r.Context(), prepared.login, storageKey)
		}
		if err != nil {
			key.Echo(w)
			s.RefuseKeyed(w, r, route, err, nil)
			return r, prepared, false
		}
	}
	if prepared.bodiless {
		r.Body = http.NoBody
	}
	if !prepared.runRefused {
		at := core.ReceivingKey{Login: prepared.login, Key: key.Logical}
		if invocation := invocationOf(r); invocation != nil {
			at.Invocation = invocation.id
		}
		r.Body, prepared.stopCounting = s.Receiving.Start(at, r.Body, r.ContentLength)
	}
	r = r.WithContext(context.WithValue(r.Context(), preparedKeyedRequestKey{}, prepared))
	if prepared.inFlight {
		if s.RepeatFoundInFlight != nil {
			s.RepeatFoundInFlight()
		}
		if expectsContinue(r) && route.ReplayBeforeClaim == nil {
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
		prepared.digest, prepared.size = hex.EncodeToString(digest.Sum(nil)), prepared.body.Size
	}
	if inspect == nil || prepared.err != nil || prepared.size > mounted.BodyLimit.Bytes {
		return r, prepared, true
	}
	if prepared.body != nil {
		if err := prepared.restoreBody(r); err != nil {
			s.WriteHandlerError(w, r, err)
			return r, prepared, false
		}
		established, refusal = inspect(r, false)
	}
	if refusal == nil {
		return r, prepared, true
	}
	if established {
		s.WriteHandlerError(w, r, refusal)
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
	body, err := prepared.body.Reader()
	if err != nil {
		return fmt.Errorf("reread a keyed request's body: %w", err)
	}
	r.Body = fixedTextFor(core.RequestRefusalForm(r), io.NopCloser(body))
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
	w http.ResponseWriter, r *http.Request, mounted *core.ApiRoute, wildcards []string, prepared *preparedKeyedRequest, inspect keyedRequestInspector,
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

func readKeyedBody(body io.Reader, digest io.Writer, contentType string, limit int64) (*core.KeyedBody, error) {
	read := &core.KeyedBody{}
	target, flush := bodyDigest(digest, contentType)
	source := io.TeeReader(io.LimitReader(body, limit+1), target)
	inMemory := int64(keyedBodyInMemory)
	if limit <= inMemory {
		inMemory = limit + 1
	}
	var head bytes.Buffer
	n, err := io.CopyN(&head, source, inMemory)
	read.Head, read.Size = head.Bytes(), n
	switch {
	case err != nil && !errors.Is(err, io.EOF):
		return read, err
	case err == nil && n <= limit:
		spill, err := os.CreateTemp("", "dispatch-keyed-body-*")
		if err != nil {
			return read, &keyedSpillError{err: err}
		}
		read.Spill = spill
		rest, err := io.Copy(spillWriter{file: spill}, source)
		read.Size += rest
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

const storedFilePickerUpload = core.StoredSuccessorValue + "file-picker upload"

func takeFilePickerUpload(headers http.Header) core.FilePickerUpload {
	values, ok := headers[storedFilePickerUpload]
	if !ok {
		return core.FilePickerUpload{}
	}
	delete(headers, storedFilePickerUpload)
	if len(values) != 2 || values[0] == "" {
		return core.FilePickerUpload{}
	}
	version, err := strconv.Atoi(values[1])
	if err != nil || version <= 0 {
		return core.FilePickerUpload{}
	}
	return core.FilePickerUpload{ArtifactID: values[0], Version: version}
}

const storedOwnRefusal = core.StoredSuccessorValue + "own refusal"

func takeOwnRefusal(headers http.Header) bool {
	_, marked := headers[storedOwnRefusal]
	delete(headers, storedOwnRefusal)
	return marked
}

const storedWriter = core.StoredSuccessorValue + "writer"

func keyWriter(credential *model.Credential) string {
	switch {
	case credential == nil:
		return ""
	case credential.Session != "":
		return "session " + credential.Session
	case credential.TokenID != "":
		return "token " + credential.TokenID
	}
	return ""
}

func takeStoredWriter(headers http.Header) string {
	values := headers[storedWriter]
	delete(headers, storedWriter)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

const storedProblemRepresentation = core.StoredSuccessorValue + "problem representation"

func takeProblemRepresentation(headers http.Header) (*apirefusal.ProblemRepresentation, error) {
	values, marked := headers[storedProblemRepresentation]
	delete(headers, storedProblemRepresentation)
	if !marked {
		return nil, nil
	}
	if len(values) != 2 || !apicode.IsValidCodeShape(values[0]) {
		return nil, errors.New("the kept problem representation is malformed")
	}
	return &apirefusal.ProblemRepresentation{Name: values[0], Title: values[1]}, nil
}

func (s *server) requestKeyInFlight(ctx context.Context, login, key string) (bool, error) {
	var inFlight bool
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select status is null and coalesce(leased_at >= now() - make_interval(secs => $3), false)
		from request_keys
		where login = $1 and idempotency_key = $2 and created_at >= now() - make_interval(secs => $4)
	`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(&inFlight)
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
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select status is not null or coalesce(leased_at >= now() - make_interval(secs => $3), false)
		       or committed_at is not null or recovery is not null
		from request_keys
		where login = $1 and idempotency_key = $2 and created_at >= now() - make_interval(secs => $4)
	`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(&answers)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up an idempotency key: %w", err)
	}
	return answers, nil
}

func (s *server) lookUpRequestKeyAnswers(ctx context.Context, w http.ResponseWriter, r *http.Request, login, storageKey string, key core.ParsedRequestKey) (answers, failed bool) {
	answers, err := s.requestKeyAnswersItself(ctx, login, storageKey)
	if err != nil {
		key.Echo(w)
		s.WriteHandlerError(w, r, err)
		return false, true
	}
	return answers, false
}

func (s *server) claimRequestKey(
	w http.ResponseWriter, r *http.Request, login, key, digest string, route core.KeyedRoute,
) (claim core.RequestKeyClaim, answered bool) {
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
	defer cancel()
	pool := s.Deps.Store.Pool
	invocation := invocationOf(r)
	var lost core.HeldRequestKey
	for range keyedClaimTries {
		claim = core.RequestKeyClaim{Login: login, Key: key, Logical: key}
		var err error
		if invocation != nil {
			var step core.RequestKeyClaim
			var inserted bool
			step, inserted, err = s.claimInvocationStep(ctx, login, invocation, key, digest, r.Method, r.URL.Path)
			if step.Key != "" {
				claim = step
			}
			if err == nil && inserted {
				return claim, false
			}
			if errors.Is(err, pgx.ErrNoRows) {
				lost = core.HeldRequestKey{}
				continue
			}
			if refused := (*apicode.Refused)(nil); errors.As(err, &refused) {
				lost = core.HeldRequestKey{}
			}
		} else {
			err = pool.QueryRow(ctx, `
				insert into request_keys (login, idempotency_key, request_digest, method, path)
				values ($1, $2, $3, $4, $5)
				on conflict do nothing
				returning attempt, created_at
			`, login, key, digest, r.Method, r.URL.Path).Scan(&claim.Attempt, &claim.CreatedAt)
			if err == nil {
				return claim, false
			}
			if errors.Is(err, pgx.ErrNoRows) {
				err = nil
			} else {
				err = fmt.Errorf("claim an idempotency key: %w", err)
			}
		}
		if err != nil {
			if route.ReplayBeforeClaim != nil && (isReportRefusalKey(err) || isReportAcceptanceKey(err)) &&
				route.ReplayBeforeClaim(w, r, login, claim.Key, digest) {
				return claim, true
			}
			s.RefuseKeyed(w, r, route, err, nil)
			lost.NoteChargedSession(r.Context())
			return claim, true
		}
		held, found, err := s.readHeldRequestKey(ctx, login, claim.Key)
		if err != nil {
			s.RefuseKeyed(w, r, route, err, nil)
			lost.NoteChargedSession(r.Context())
			return claim, true
		}
		if !found {
			lost = core.HeldRequestKey{}
			continue
		}
		state := held.State(digest, route)
		if s.answerHeldKey(w, r, key, held, state, route) {
			return claim, true
		}
		if state == core.KeyExpired {
			lost = core.HeldRequestKey{}
			if _, err := pool.Exec(ctx, `
				delete from request_keys
				where login = $1 and idempotency_key = $2 and created_at = $4 and `+requestKeyExpired("$3")+`
			`, login, claim.Key, contracts.IdempotencyKeyTTL.Seconds(), held.CreatedAt); err != nil {
				s.RefuseKeyed(w, r, route, fmt.Errorf("expire an idempotency key: %w", err), nil)
				return claim, true
			}
			continue
		}
		lost = held
		var tag pgconn.CommandTag
		if route.Resumes {
			tag, err = pool.Exec(ctx, `
				update request_keys set attempt = attempt + 1, leased_at = now()
				where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
				  and (recovery is null or not coalesce((recovery->>'`+pointFinished+`')::boolean, false))
			`, login, claim.Key, held.Attempt, held.CreatedAt)
		} else {
			tag, err = pool.Exec(ctx, `
				update request_keys set attempt = attempt + 1, leased_at = now()
				where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4
				  and status is null and (recovery is null or recovery ? '`+pointOutside+`') and committed_at is null
			`, login, claim.Key, held.Attempt, held.CreatedAt)
		}
		if err != nil {
			s.RefuseKeyed(w, r, route, fmt.Errorf("take over an idempotency key: %w", err), nil)
			held.NoteChargedSession(r.Context())
			return claim, true
		}
		if tag.RowsAffected() == 1 {
			claim.Attempt = held.Attempt + 1
			claim.CreatedAt = held.CreatedAt
			return claim, false
		}
	}
	s.writeKeyInFlight(w, r, route, key, lost.Recovery)
	lost.NoteChargedSession(r.Context())
	return claim, true
}

func (s *server) readHeldRequestKey(ctx context.Context, login, key string) (held core.HeldRequestKey, found bool, err error) {
	err = s.Deps.Store.Pool.QueryRow(ctx, `
		select request_digest, method, path, attempt, created_at, status, headers, response,
		       response is not null, `+recoveryPointRead+`, coalesce((recovery->>'`+pointFinished+`')::boolean, false),
		       coalesce(recovery ? '`+pointOutside+`', false), committed_at is not null,
		       leased_at is null or leased_at < now() - make_interval(secs => $3),
		       `+requestKeyExpired("$4")+`, coalesce(charged_session, ''), answered_before_read_check
		from request_keys where login = $1 and idempotency_key = $2
	`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(
		&held.Digest, &held.Method, &held.Path, &held.Attempt, &held.CreatedAt, &held.Status, &held.Headers,
		&held.Response, &held.Kept, &held.Recovery, &held.Finished, &held.Outside, &held.Committed, &held.Lapsed, &held.Expired,
		&held.ChargedSession, &held.AnsweredBeforeReadCheck,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return held, false, nil
	}
	if err != nil {
		return held, false, fmt.Errorf("read an idempotency key: %w", err)
	}
	if held.Outside {
		held.Recovery = nil
	}
	held.Problem, err = takeProblemRepresentation(held.Headers)
	if err != nil {
		return held, false, err
	}
	if held.Problem != nil && (!held.Kept || held.Status == nil) {
		return held, false, errors.New("the kept problem representation has no answer")
	}
	if held.Problem != nil {
		if err := held.Problem.Validate(*held.Status, held.Response); err != nil {
			return held, false, fmt.Errorf("read a kept problem: %w", err)
		}
	}
	held.OwnRefusal = takeOwnRefusal(held.Headers)
	held.Recipients = takeStoredWriteRecipients(held.Headers)
	held.Writer = takeStoredWriter(held.Headers)
	held.LinkValues = takeSuccessorValues(held.Headers)
	held.FilePickerUpload = takeFilePickerUpload(held.Headers)
	filterKeyedHeaders(held.Headers)
	delete(held.Headers, core.TokenExpiresHeader)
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
	headers.Del(contracts.IdempotencyKeyHeader)
}

func (s *server) answerHeldKey(
	w http.ResponseWriter, r *http.Request, key string, held core.HeldRequestKey, state core.KeyState, route core.KeyedRoute,
) bool {
	if prepared := preparedKeyedRequestOf(r); prepared != nil && prepared.inspectErr != nil {
		success := state == core.KeyRecovered || state == core.KeyAnswered && held.Succeeded()
		if success {
			w.Header().Del(contracts.IdempotencyKeyHeader)
			w.Header().Del(contracts.IdempotencyReplayedHeader)
			s.WriteHandlerError(w, r, prepared.inspectErr)
			return true
		}
	}
	tellsOfRow := state == core.KeyRecovered || state == core.KeyCommitted || state == core.KeyAnswered && !held.AnsweredBeforeReadCheck
	if tellsOfRow && route.ReadsRow != nil && !route.ReadsRow(w, r) {
		held.NoteChargedSession(r.Context())
		return true
	}
	wrote := state == core.KeyRecovered || state == core.KeyCommitted || state == core.KeyAnswered && held.Succeeded()
	if wrote && route.SeesKept != nil && !route.SeesKept(w, r, route, held) {
		held.NoteChargedSession(r.Context())
		return true
	}
	switch state {
	case core.KeyReused:
		s.RefuseKeyed(w, r, route, core.Errorf(apicode.KeyReused,
			"%s %q was already used for a different request; this request was not run: a changed request needs a new key",
			contracts.IdempotencyKeyHeader, key), nil)
		return true
	case core.KeyRecovered:
		stored := held.StoredSuccess()
		if stored != nil && !route.Resumes {
			var ended bool
			var err error
			if held, ended, err = s.heldAnswerNow(r, held); err != nil {
				s.RefuseKeyed(w, r, route, err, nil)
				break
			}
			stored = held.StoredSuccess()
			if ended {
				stored = nil
			}
		}
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		route.Replay(recoveryReplayAnswer{ResponseWriter: w}, r, held, stored)
	case core.KeyAnswered:
		s.replayAnswer(w, r, route, held)
	case core.KeyInFlight:
		s.writeKeyInFlight(w, r, route, key, held.Recovery)
	case core.KeyCommitted:
		s.writeKeyCommitted(w, r, route, key, held)
	default:
		return false
	}
	held.NoteChargedSession(r.Context())
	return true
}

type recoveryReplayAnswer struct {
	http.ResponseWriter
}

func (a recoveryReplayAnswer) RecordRefusalCode(code apicode.Code, callStatus int) {
	if code == apicode.RecoveryUnreadable {
		a.Header().Del(contracts.IdempotencyReplayedHeader)
		a.Header().Set("Connection", "close")
	}
	apirefusal.RecordCode(a.ResponseWriter, code, callStatus)
}

// Unwrap is the writer it wraps, for http.ResponseController and the access log's recorder.
func (a recoveryReplayAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (s *server) answerDrainedRepeat(w http.ResponseWriter, r *http.Request, mounted core.ApiRoute, prepared *preparedKeyedRequest, route core.KeyedRoute) {
	if expectsContinue(r) {
		prepared.key.Echo(w)
		s.writeUnjudgedKeyInFlight(w, r, route, prepared.login, prepared.storageKey, prepared.key.Logical)
		return
	}
	s.answerFromKeyAlone(w, r, mounted, prepared, route, func(w http.ResponseWriter, stopped bool, freed json.RawMessage) {
		if stopped {
			s.writeUnjudgedKeyInFlight(w, r, route, prepared.login, prepared.storageKey, prepared.key.Logical)
			return
		}
		s.writeKeyFreed(w, r, route, prepared.key.Logical, freed)
	})
}

func (s *server) answerRefusedRun(w http.ResponseWriter, r *http.Request, mounted core.ApiRoute, prepared *preparedKeyedRequest, route core.KeyedRoute) {
	s.answerFromKeyAlone(w, r, mounted, prepared, route, func(w http.ResponseWriter, _ bool, _ json.RawMessage) {
		writeGoingRequestNotFound(w, r)
	})
}

func (s *server) answerFromKeyAlone(
	w http.ResponseWriter, r *http.Request, mounted core.ApiRoute, prepared *preparedKeyedRequest, route core.KeyedRoute,
	unanswered func(w http.ResponseWriter, stopped bool, freed json.RawMessage),
) {
	key := prepared.key
	switch {
	case prepared.err != nil:
		w.Header().Set("Connection", "close")
		key.Echo(w)
		unanswered(w, true, nil)
		return
	case prepared.size > mounted.BodyLimit.Bytes:
		s.RefuseKeyed(w, r, route, core.BodyLimitRefusal(mounted.BodyLimit), nil)
		return
	}
	if err := core.CheckCommentAfterBody(r); err != nil {
		s.RefuseKeyed(w, r, route, err, nil)
		return
	}
	key.Echo(w)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
	defer cancel()
	held, found, err := s.readHeldRequestKey(ctx, prepared.login, prepared.storageKey)
	if err != nil {
		s.RefuseKeyed(w, r, route, err, nil)
		return
	}
	if found {
		state := held.State(prepared.digest, route)
		if s.answerHeldKey(w, r, key.Logical, held, state, route) {
			return
		}
		if state == core.KeyAbandoned {
			unanswered(w, false, held.Recovery)
			held.NoteChargedSession(r.Context())
			return
		}
	}
	unanswered(w, false, nil)
}

func (s *server) writeKeyFreed(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, key string, recovery json.RawMessage) {
	refusal := core.Errorf(apicode.KeyInFlight,
		"the first request under %s %q ended while this one's body arrived, and this one, whose body was not kept, was not run: ask again under the same key",
		contracts.IdempotencyKeyHeader, key)
	refusal.RetryAfter = 1
	s.RefuseKeyed(w, r, route, refusal, recovery)
}

func (s *server) writeKeyInFlight(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, key string, recovery json.RawMessage) {
	refusal := core.Errorf(apicode.KeyInFlight,
		"the first request under %s %q is still running; this one was not run: ask again under the same key",
		contracts.IdempotencyKeyHeader, key)
	refusal.RetryAfter = 1
	s.RefuseKeyed(w, r, route, refusal, recovery)
}

func (s *server) writeUnjudgedKeyInFlight(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, login, storageKey, key string) {
	var recovery json.RawMessage
	if route.Refuse != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
		defer cancel()
		err := s.Deps.Store.Pool.QueryRow(ctx, `
			select `+recoveryPointRead+` from request_keys where login = $1 and idempotency_key = $2
		`, login, storageKey).Scan(&recovery)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.RefuseKeyed(w, r, route, fmt.Errorf("read the recovery point of an idempotency key: %w", err), nil)
			return
		}
	}
	s.writeKeyInFlight(w, r, route, key, recovery)
}

func (s *server) writeKeyCommitted(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, key string, held core.HeldRequestKey) {
	s.RefuseKeyed(w, r, route, core.Errorf(apicode.KeyCommitted,
		"the write under %s %q (%s %s) landed, but Dispatch lost its answer, so it is not run again and has no answer to replay: read what it wrote",
		contracts.IdempotencyKeyHeader, key, held.Method, held.Path), nil)
}

func (s *server) replayAnswer(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, held core.HeldRequestKey) {
	if route.Reread != nil {
		if id := keyedAnswerPost(held.StoredSuccess()); id != "" {
			w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
			core.RecordStoredSuccessorValues(r, held.LinkValues)
			maps.Copy(w.Header(), held.Headers)
			route.Reread(s.Server, w, r, id, *held.Status, held.Response)
			return
		}
	}
	held, ended, err := s.heldAnswerNow(r, held)
	if err != nil {
		s.RefuseKeyed(w, r, route, err, nil)
		return
	}
	held.NameSteps = s.withOtherInvocationSteps
	if route.Replay != nil && held.Recovery == nil && held.Kept && !held.Succeeded() && !ended {
		route.Replay(w, r, held, nil)
		return
	}
	s.ReplayStoredAnswer(w, r, route, held, ended)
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

func answerEndedByDelete(ctx context.Context, q store.Queryer, held core.HeldRequestKey) (bool, error) {
	holdings := answerHoldingsOf(held.StoredSuccess())
	if len(holdings.ids) == 0 {
		return false, nil
	}
	var ended bool
	if err := q.QueryRow(ctx, answerEndedQuery,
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
	reader := answerReader{decoder: jsontext.NewDecoder(bytes.NewBuffer(stored),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))}
	if reader.value() != nil {
		return holdings
	}
	for _, object := range reader.held {
		if object.id == "" {
			continue
		}
		holdings.ids = append(holdings.ids, object.id)
		for _, number := range object.versions {
			holdings.versionDocuments = append(holdings.versionDocuments, object.id)
			holdings.versionNumbers = append(holdings.versionNumbers, number)
		}
	}
	return holdings
}

type answerReader struct {
	decoder *jsontext.Decoder
	held    []heldObject
}

type heldObject struct {
	id       string
	versions []int64
}

type heldSpan struct{ from, to int }

func (r *answerReader) value() error {
	switch r.decoder.PeekKind() {
	case '[':
		_, err := r.list()
		return err
	case '{':
		_, err := r.object()
		return err
	}
	return r.decoder.SkipValue()
}

func (r *answerReader) scalar(kind jsontext.Kind) (string, error) {
	if r.decoder.PeekKind() != kind {
		return "", r.value()
	}
	token, err := r.decoder.ReadToken()
	if err != nil {
		return "", err
	}
	return token.String(), nil
}

func (r *answerReader) list() ([]int64, error) {
	if r.decoder.PeekKind() != '[' {
		return nil, r.value()
	}
	if _, err := r.decoder.ReadToken(); err != nil {
		return nil, err
	}
	var numbers []int64
	for kind := r.decoder.PeekKind(); kind != ']'; kind = r.decoder.PeekKind() {
		if kind != '{' {
			if err := r.value(); err != nil {
				return nil, err
			}
			continue
		}
		text, err := r.object()
		if err != nil {
			return nil, err
		}
		if number, err := strconv.ParseInt(text, 10, 64); err == nil {
			numbers = append(numbers, number)
		}
	}
	_, err := r.decoder.ReadToken()
	return numbers, err
}

func (r *answerReader) object() (string, error) {
	if _, err := r.decoder.ReadToken(); err != nil {
		return "", err
	}
	var id, messageID, number string
	var versions []int64
	var nested map[string]heldSpan
	carriesBody := false
	for r.decoder.PeekKind() == '"' {
		token, err := r.decoder.ReadToken()
		if err != nil {
			return "", err
		}
		name := token.String()
		if replaced, repeated := nested[name]; repeated {
			clear(r.held[replaced.from:replaced.to])
			delete(nested, name)
		}
		from := len(r.held)
		switch name {
		case "id":
			id, err = r.scalar('"')
		case "message_id":
			messageID, err = r.scalar('"')
		case "number":
			number, err = r.scalar('0')
		case "versions":
			versions, err = r.list()
		default:
			carriesBody = carriesBody || name == "body"
			err = r.value()
		}
		if err != nil {
			return "", err
		}
		if len(r.held) > from {
			if nested == nil {
				nested = map[string]heldSpan{}
			}
			nested[name] = heldSpan{from: from, to: len(r.held)}
		}
	}
	if _, err := r.decoder.ReadToken(); err != nil {
		return "", err
	}
	named, notNamed := uuid.Parse(id)
	if notNamed != nil && carriesBody {
		named, notNamed = uuid.Parse(messageID)
	}
	if notNamed == nil {
		r.held = append(r.held, heldObject{id: named.String(), versions: versions})
	}
	return number, nil
}

func storedStatus(status int) bool {
	return !httpoutage.Is(status) && status != http.StatusUnauthorized
}

func storedAnswer(answer *core.KeyedAnswer) bool {
	status := answer.FinalStatus()
	switch status {
	case http.StatusForbidden:
		return answer.RefusalCode() != apicode.IssueCreateScopeRequired.Name()
	case http.StatusConflict:
		// PARENT_CONTENDED applied nothing and tells the caller to read the issue and retry. Stored,
		// it would answer that retry under the same key with the same refusal for the key's whole
		// retention, and the Legion daemon retries a contended status write under the same key.
		// IDEMPOTENCY_KEY_IN_FLIGHT asks for the same retry.
		switch answer.RefusalCode() {
		case apicode.StaleEpoch.Name(), apicode.ParentContended.Name(), apicode.KeyInFlight.Name():
			return false
		}
	case http.StatusServiceUnavailable:
		return answer.RefusalCode() == contracts.CheckStatesUnsettled
	}
	return storedStatus(status)
}

func (s *server) settleRequestKey(
	ctx context.Context, r *http.Request, claim core.RequestKeyClaim, answer *core.KeyedAnswer,
	keepsAnswer, answeredBeforeReadCheck, outsideMayStand bool,
) {
	if !storedAnswer(answer) || !keepsAnswer {
		s.releaseRequestKey(ctx, claim)
		return
	}
	status := answer.FinalStatus()
	bookkeeping, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), core.KeyedBookkeeping)
	defer cancel()
	headers := maps.Clone(answer.Header())
	filterKeyedHeaders(headers)
	delete(headers, core.TokenExpiresHeader)
	headers = withSuccessorValues(r, headers)
	var response []byte
	if !answer.Passed {
		if headers.Get("Content-Type") == apirefusal.ProblemContentType {
			if canonical, representation, err := apirefusal.SplitProblem(status, answer.Body.Bytes()); err == nil {
				response = canonical
				headers.Set("Content-Type", "application/json")
				headers.Del("Content-Length")
				headers[storedProblemRepresentation] = []string{representation.Name, representation.Title}
			}
		}
		if response == nil {
			response = append([]byte{}, answer.Body.Bytes()...)
		}
	}
	if response != nil {
		if answer.Recipients != nil {
			encoded, err := json.Marshal(answer.Recipients)
			if err != nil {
				slog.Error("dispatch: store a keyed request's recipients", "error", err)
				return
			}
			headers[core.StoredWriteRecipients] = []string{string(encoded)}
		}
		if artifactID, version := accesslog.FilePickerUpload(r.Context()); artifactID != "" && version > 0 {
			headers[storedFilePickerUpload] = []string{artifactID, strconv.Itoa(version)}
		}
		if route, mounted := core.MountedRoute(r.Context()); status/100 != 2 && mounted && s.keepsOwnRefusals(*route) {
			headers[storedOwnRefusal] = []string{}
		}
		if caller, _, admitted := core.AdmittedCallerOf(r); admitted {
			if writer := keyWriter(caller.Credential); writer != "" {
				headers[storedWriter] = []string{writer}
			}
		}
	}
	if _, err := s.Deps.Store.Pool.Exec(bookkeeping, `
		update request_keys set status = $4, headers = $5, response = $6, leased_at = null,
		       charged_session = nullif($7, ''), answered_before_read_check = $8,
		       recovery = case when recovery ? '`+pointOutside+`' and ($4 between 200 and 299
		           or not $10 and recovery->'`+pointOutside+`' = to_jsonb(attempt)) then null else recovery end
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $9 and status is null
	`, claim.Login, claim.Key, claim.Attempt, status, headers, response, accesslog.ActingSession(r.Context()), answeredBeforeReadCheck, claim.CreatedAt, outsideMayStand); err != nil {
		slog.Error("dispatch: store a keyed request's answer", "status", status, "error", err)
	}
}

func (s *server) releaseRequestKey(ctx context.Context, claim core.RequestKeyClaim) {
	bookkeeping, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), core.KeyedBookkeeping)
	defer cancel()
	if _, err := s.Deps.Store.Pool.Exec(bookkeeping, `
		with released as (
			update request_keys set leased_at = null
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
			  and (recovery is not null or committed_at is not null)
		)
		delete from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
		  and recovery is null and committed_at is null
	`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt); err != nil {
		slog.Error("dispatch: release a keyed request's key", "error", err)
	}
}

func markRequestKeyCommitted(claim core.RequestKeyClaim, running *atomic.Bool, chargedSession func() string) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		if !running.Load() {
			return nil
		}
		var wrote, marked bool
		if err := tx.QueryRow(ctx, `
			with wrote as (
				select txid_current_if_assigned() is not null and exists (
					select 1 from pg_locks l join pg_class c on c.oid = l.relation
					where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.mode = 'RowExclusiveLock'
					  and c.relkind in ('r', 'p') and c.oid not in (
					      'request_keys'::regclass, 'request_key_steps'::regclass,
					      'request_invocations'::regclass, 'request_invocation_steps'::regclass)
				) as yes
			), marked as (
				update request_keys set committed_at = coalesce(committed_at, now()), charged_session = nullif($4, '')
				where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $5 and (select yes from wrote)
				returning 1
			)
			select (select yes from wrote), exists (select 1 from marked)
		`, claim.Login, claim.Key, claim.Attempt, chargedSession(), claim.CreatedAt).Scan(&wrote, &marked); err != nil {
			return fmt.Errorf("mark an idempotency key committed: %w", err)
		}
		if wrote && !marked {
			return core.ErrRequestKeyTakenOver
		}
		return nil
	}
}

const recoveryPointRead = `recovery || coalesce((
		select jsonb_build_object(
			'` + pointChanged + `', jsonb_agg(s.entry order by s.id),
			'` + pointMoved + `', coalesce(jsonb_agg(s.moved order by s.id) filter (where s.moved is not null), '[]'))
		from request_key_steps s
		where s.login = request_keys.login and s.idempotency_key = request_keys.idempotency_key
		having count(*) > 0), '{}')`

// requestKeyExpired is the SQL test that a key is past its lifetime and no longer kept. A checked
// admission receipt outlives the lifetime while the issue it admitted stays open and in progress,
// at whatever revision: a later event on the issue, such as the eligibility notice a reopened
// blocker writes (R68), moves its revision but leaves the grant committed, and an exact retry of
// the admission request is no fresh decision, so it gets the stored receipt (R52). A changed
// request under the key is refused as reused while the receipt is kept. Once the issue leaves
// in_progress or closes, the receipt expires with the lifetime, and a repeat is decided afresh.
func requestKeyExpired(lifetime string) string {
	return `request_keys.created_at < now() - make_interval(secs => ` + lifetime + `)
		and not exists (
			select 1 from issues i
			where i.key = request_keys.recovery->>'admission_issue'
			  and i.status = 'in_progress' and i.closed_at is null
		)`
}

func sweepRequestKeys(ctx context.Context, pool *store.Pool) error {
	return deleteSweepBatches(ctx, pool, `
		delete from request_keys where ctid in (
			select ctid from request_keys where `+requestKeyExpired("$1")+` limit $2
		)
	`, contracts.IdempotencyKeyTTL.Seconds(), maintenanceSweepBatch)
}
