package requestkit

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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/hopheader"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	KeyedBodyInMemory = 1 << 20

	KeyedClaimTries   = 4
	keyedLeaseRenewal = 20 * time.Second
)

var (
	maskedBoundary = []byte("\x00boundary\x00")
	notDelimiter   = []byte{1}
	ownBoundary    = append(bytes.Clone(maskedBoundary), 2)
)

func KeyedAnswerPost(stored []byte) string {
	var post struct {
		ID   string          `json:"id"`
		Body json.RawMessage `json:"body"`
	}
	if len(stored) == 0 || json.Unmarshal(stored, &post) != nil || post.Body == nil {
		return ""
	}
	return post.ID
}

func (s *Server) KeyLease() time.Duration {
	if s.RequestKeyLease > 0 {
		return s.RequestKeyLease
	}
	return contracts.IdempotencyLease
}

func (s *Server) RenewRequestKeyLease(run context.Context, claim core.RequestKeyClaim) (stop func()) {
	every := keyedLeaseRenewal
	if s.RequestKeyRenewal > 0 {
		every = s.RequestKeyRenewal
	}
	stopped := make(chan struct{})
	var renewing duty.Work
	renewing.Go(func() {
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
				if !s.RenewRequestKey(claim) {
					return
				}
				ticker.Next()
			}
		}
	})
	return sync.OnceFunc(func() {
		close(stopped)
		renewing.Wait()
	})
}

func (s *Server) RenewRequestKey(claim core.RequestKeyClaim) bool {
	ctx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(context.Background()), core.KeyedBookkeeping)
	defer cancel()
	var renewed int64
	err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
			update request_keys set leased_at = now()
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4
			  and status is null and leased_at is not null
		`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
		if err != nil {
			return err
		}
		rows.Close()
		renewed = rows.CommandTag().RowsAffected()
		return rows.Err()
	})
	if err != nil {
		slog.Warn("dispatch: renew a keyed request's lease", "error", err)
		return true
	}
	return renewed == 1
}

const sessionLoginPrefix = "session:"

func writeRequestFields(digest hash.Hash, r *http.Request, method, pattern string, wildcards []string) {
	field := func(value string) {
		var length [binary.MaxVarintLen64]byte
		digest.Write(length[:binary.PutUvarint(length[:], uint64(len(value)))])
		io.WriteString(digest, value)
	}
	if runs := r.Header.Values(contracts.GoingRunHeader); len(runs) > 0 {
		run, ok := GoingRunNamed(runs)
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

type KeyedSpillError struct{ err error }

func (e *KeyedSpillError) Error() string {
	return "spool a keyed request's body to a temporary file: " + e.err.Error()
}

func (e *KeyedSpillError) Unwrap() error { return e.err }

type preparedKeyedRequestKey struct{}

type PreparedKeyedRequest struct {
	requestURL   *url.URL
	Login        string                `json:"-" dispatch:"private"`
	Key          core.ParsedRequestKey `json:"-" dispatch:"private"`
	StorageKey   string                `json:"-" dispatch:"private"`
	RunRefused   bool                  `json:"-" dispatch:"private"`
	InFlight     bool                  `json:"-" dispatch:"private"`
	bodiless     bool
	Body         *core.KeyedBody     `json:"-" dispatch:"private"`
	Digest       string              `json:"-" dispatch:"private"`
	Size         int64               `json:"-" dispatch:"private"`
	Err          error               `json:"-" dispatch:"private"`
	InspectErr   error               `json:"-" dispatch:"private"`
	StopCounting func()              `json:"-" dispatch:"private"`
	Attempts     *core.KeyedAttempts `json:"-" dispatch:"private"`
	Handler      http.HandlerFunc    `json:"-" dispatch:"private"`
}

func (prepared *PreparedKeyedRequest) Close() {
	if prepared == nil {
		return
	}
	prepared.Body.Close()
	prepared.StopCounting()
}

func PreparedKeyedRequestOf(r *http.Request) *PreparedKeyedRequest {
	prepared, _ := r.Context().Value(preparedKeyedRequestKey{}).(*PreparedKeyedRequest)
	if prepared == nil || prepared.requestURL != r.URL {
		return nil
	}
	return prepared
}

type KeyedRequestInspector func(r *http.Request, discarded bool) (established bool, refusal error)

func (s *Server) PrepareKeyedRequest(
	w http.ResponseWriter, r *http.Request, mounted *core.ApiRoute, wildcards []string, route core.KeyedRoute, inspect KeyedRequestInspector,
) (*http.Request, *PreparedKeyedRequest, bool) {
	invocation, err := ParseInvocation(r)
	if err != nil {
		s.RefuseKeyed(w, r, route, err, nil)
		return r, nil, false
	}
	r = WithInvocation(r, invocation)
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
	return s.PrepareKeyedBody(w, r, mounted, wildcards, route, key, inspect)
}

func (s *Server) PrepareKeyedBody(
	w http.ResponseWriter, r *http.Request, mounted *core.ApiRoute, wildcards []string, route core.KeyedRoute, key core.ParsedRequestKey, inspect KeyedRequestInspector,
) (inspected *http.Request, prepared *PreparedKeyedRequest, ready bool) {
	prepared = &PreparedKeyedRequest{
		requestURL: r.URL, Key: key, bodiless: r.Body == nil || r.Body == http.NoBody, StopCounting: func() {},
	}
	defer func() {
		if !ready {
			prepared.Close()
			prepared = nil
		}
	}()
	if refused, ok := r.Context().Value(GoingRunRefusedKey{}).(GoingRunRefused); ok {
		prepared.Login, prepared.StorageKey, prepared.RunRefused = refused.Login, refused.Key, true
	} else {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return r, prepared, false
		}
		if r.ContentLength > mounted.BodyLimit.Bytes {
			s.RefuseKeyed(w, r, route, core.BodyLimitRefusal(mounted.BodyLimit), nil)
			return r, prepared, false
		}
		prepared.Login = core.RequestKeyLogin(caller, human)
		if mounted.SessionOwnsKey && core.CredentialProvesSession(caller) && !caller.Credential.Delegated {
			prepared.Login = sessionLoginPrefix + caller.ID
		}
		storageKey, found, err := s.ResolveInvocationKey(r.Context(), prepared.Login, InvocationOf(r), key.Logical)
		if err == nil && found {
			prepared.StorageKey = storageKey
			prepared.InFlight, err = s.requestKeyInFlight(r.Context(), prepared.Login, storageKey)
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
	if !prepared.RunRefused {
		at := core.ReceivingKey{Login: prepared.Login, Key: key.Logical}
		if invocation := InvocationOf(r); invocation != nil {
			at.Invocation = invocation.id
		}
		r.Body, prepared.StopCounting = s.Receiving.Start(at, r.Body, r.ContentLength)
	}
	r = r.WithContext(context.WithValue(r.Context(), preparedKeyedRequestKey{}, prepared))
	if prepared.InFlight {
		s.Hooks.RunAfterRepeatFoundInFlight()
		if ExpectsContinue(r) && route.ReplayBeforeClaim == nil {
			return r, prepared, true
		}
	}
	established, refusal := true, error(nil)
	if prepared.InFlight || prepared.RunRefused {
		established, refusal = s.discardKeyedRequest(w, r, mounted, wildcards, prepared, inspect)
	} else {
		digest := sha256.New()
		method, pattern := mounted.KeyedAddress()
		writeRequestFields(digest, r, method, pattern, wildcards)
		prepared.Body, prepared.Err = readKeyedBody(r.Body, digest, r.Header.Get("Content-Type"), mounted.BodyLimit.Bytes)
		prepared.Digest, prepared.Size = hex.EncodeToString(digest.Sum(nil)), prepared.Body.Size
		if prepared.Err != nil {
			prepared.Body.Close()
			prepared.Body = nil
		}
	}
	if inspect == nil || prepared.Err != nil || prepared.Size > mounted.BodyLimit.Bytes {
		return r, prepared, true
	}
	if prepared.Body != nil {
		if err := prepared.RestoreBody(r); err != nil {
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
	prepared.InspectErr = refusal
	return r, prepared, true
}

func (prepared *PreparedKeyedRequest) RestoreBody(r *http.Request) error {
	if prepared.bodiless {
		r.Body = http.NoBody
		return nil
	}
	body, err := prepared.Body.Reader()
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

func (s *Server) discardKeyedRequest(
	w http.ResponseWriter, r *http.Request, mounted *core.ApiRoute, wildcards []string, prepared *PreparedKeyedRequest, inspect KeyedRequestInspector,
) (established bool, refusal error) {
	if inspect == nil {
		countsNoBody(r)
	}
	digest := sha256.New()
	method, pattern := mounted.KeyedAddress()
	writeRequestFields(digest, r, method, pattern, wildcards)
	target, flush := bodyDigest(digest, r.Header.Get("Content-Type"))
	read := &keyedDigestReader{Reader: io.TeeReader(io.LimitReader(r.Body, mounted.BodyLimit.Bytes+1), target)}
	r.Body = io.NopCloser(read)
	lift := s.ReadFor(w)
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
	prepared.Digest, prepared.Size, prepared.Err = hex.EncodeToString(digest.Sum(nil)), read.size, read.err
	return established, refusal
}

type spillWriter struct{ file *os.File }

func (w spillWriter) Write(p []byte) (int, error) {
	n, err := w.file.Write(p)
	if err != nil {
		return n, &KeyedSpillError{err: err}
	}
	return n, nil
}

func readKeyedBody(body io.Reader, digest io.Writer, contentType string, limit int64) (*core.KeyedBody, error) {
	read := &core.KeyedBody{}
	target, flush := bodyDigest(digest, contentType)
	source := io.TeeReader(io.LimitReader(body, limit+1), target)
	inMemory := int64(KeyedBodyInMemory)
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
			return read, &KeyedSpillError{err: err}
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
	mediaType, _, err := mime.ParseMediaType(contentType)
	boundary, _ := documentkit.MultipartBoundary(contentType)
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") || boundary == "" {
		return digest, func() {}
	}
	mask := newBoundaryMask(digest, boundary)
	return mask, mask.flush
}

type boundaryMask struct {
	w             io.Writer
	boundary      []byte
	crlf          bool
	first, ending bool
	pending       []byte
	unsent        int
}

var (
	crlf      = []byte("\r\n")
	lineStart = []byte("\n--")
)

func newBoundaryMask(w io.Writer, boundary string) *boundaryMask {
	return &boundaryMask{w: w, boundary: []byte(boundary), first: true, pending: []byte("\n"), unsent: 1}
}

func (m *boundaryMask) Write(p []byte) (int, error) {
	held := append(m.pending, p...)
	m.pending = held
	for m.passLine() {
	}
	m.pending = append(held[:0], m.pending...)
	return len(p), nil
}

func (m *boundaryMask) passLine() bool {
	if m.ending {
		rest := bytes.TrimLeft(m.pending, " \t")
		m.send(len(m.pending) - len(rest))
		if len(rest) == 0 || string(rest) == "\r" {
			return false
		}
		m.ending = false
		m.crlf = bytes.HasPrefix(rest, crlf)
		m.first = !m.crlf && rest[0] != '\n'
	}
	at := bytes.Index(m.pending, lineStart)
	if at < 0 {
		m.send(max(len(m.pending)-len(crlf)-1, 0))
		return false
	}
	start := at + len(lineStart)
	line := m.pending[start:]
	rest, own := bytes.CutPrefix(line, m.boundary)
	switch {
	case own && endsDelimiter(rest) && (!m.crlf || at > 0 && m.pending[at-1] == '\r'):
		m.send(start)
		m.w.Write(maskedBoundary)
		m.pending, m.ending = m.pending[len(m.boundary):], m.first
	case own && endsDelimiter(rest):
		m.send(start)
		m.w.Write(ownBoundary)
		m.send(len(m.boundary))
	case own && (len(rest) == 0 || string(rest) == "-"), goesOn(line, m.boundary), goesOn(line, maskedBoundary):
		m.send(max(at-1, 0))
		return false
	case bytes.HasPrefix(line, maskedBoundary):
		m.send(start + len(maskedBoundary))
		m.w.Write(notDelimiter)
	default:
		m.send(start)
	}
	return true
}

func endsDelimiter(rest []byte) bool {
	return len(rest) > 0 && bytes.IndexByte([]byte(" \t\r\n"), rest[0]) >= 0 || bytes.HasPrefix(rest, []byte("--"))
}

func goesOn(line, whole []byte) bool {
	return len(line) < len(whole) && bytes.HasPrefix(whole, line)
}

func (m *boundaryMask) send(n int) {
	skipped := min(m.unsent, n)
	m.w.Write(m.pending[skipped:n])
	m.pending, m.unsent = m.pending[n:], m.unsent-skipped
}

func (m *boundaryMask) flush() { m.send(len(m.pending)) }

const storedFilePickerUpload = core.StoredSuccessorValue + "file-picker upload"

func TakeFilePickerUpload(headers http.Header) core.FilePickerUpload {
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

const storedProblemRepresentation = core.StoredSuccessorValue + "problem representation"

func TakeProblemRepresentation(headers http.Header) (*apirefusal.ProblemRepresentation, error) {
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

func (s *Server) requestKeyInFlight(ctx context.Context, login, key string) (bool, error) {
	var inFlight bool
	err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select status is null and coalesce(leased_at >= now() - make_interval(secs => $3), false)
			from request_keys
			where login = $1 and idempotency_key = $2 and created_at >= now() - make_interval(secs => $4)
		`, login, key, s.KeyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(&inFlight)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up an idempotency key: %w", err)
	}
	return inFlight, nil
}

func (s *Server) requestKeyAnswersItself(ctx context.Context, login, key string) (bool, error) {
	var answers bool
	err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select status is not null or coalesce(leased_at >= now() - make_interval(secs => $3), false)
			       or committed_at is not null or `+recoveryPointStored+`
			from request_keys
			where login = $1 and idempotency_key = $2 and created_at >= now() - make_interval(secs => $4)
		`, login, key, s.KeyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(&answers)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up an idempotency key: %w", err)
	}
	return answers, nil
}

func (s *Server) LookUpRequestKeyAnswers(ctx context.Context, w http.ResponseWriter, r *http.Request, login, storageKey string, key core.ParsedRequestKey) (answers, failed bool) {
	answers, err := s.requestKeyAnswersItself(ctx, login, storageKey)
	if err != nil {
		key.Echo(w)
		s.WriteHandlerError(w, r, err)
		return false, true
	}
	return answers, false
}

func FilterKeyedHeaders(headers http.Header) {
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

func (s *Server) WriteKeyFreed(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, key string, recovery json.RawMessage) {
	refusal := core.Errorf(apicode.KeyInFlight,
		"the first request under %s %q ended while this one's body arrived, and this one, whose body was not kept, was not run: ask again under the same key",
		contracts.IdempotencyKeyHeader, key)
	refusal.RetryAfter = 1
	s.RefuseKeyed(w, r, route, refusal, recovery)
}

func (s *Server) WriteKeyInFlight(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, key string, recovery json.RawMessage) {
	refusal := core.Errorf(apicode.KeyInFlight,
		"the first request under %s %q is still running; this one was not run: ask again under the same key",
		contracts.IdempotencyKeyHeader, key)
	refusal.RetryAfter = 1
	s.RefuseKeyed(w, r, route, refusal, recovery)
}

func (s *Server) WriteKeyCommitted(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, key string, held core.HeldRequestKey) {
	message := "the write under %s %q (%s %s) landed, but Dispatch lost its answer, so it is not run again and has no answer to replay: read what it wrote"
	if held.Status != nil {
		message = "Dispatch ran the request under %s %q (%s %s) and has no answer that it can repeat, so it is not run again: read what stands now"
	}
	s.RefuseKeyed(w, r, route, core.Errorf(apicode.KeyCommitted, message, contracts.IdempotencyKeyHeader, key, held.Method, held.Path), nil)
}

const answerEndedQuery = `
	select exists (select 1 from comments where id = any($1::uuid[]) and deleted_at is not null)
	    or exists (
	        select 1 from unnest($2::uuid[], $3::bigint[]) held (artifact_id, number)
	        join artifact_versions v on v.artifact_id = held.artifact_id and v.number = held.number
	        where v.renamed_by_delete is not null
	    )
`

func AnswerEndedByDelete(ctx context.Context, q store.Queryer, held core.HeldRequestKey) (bool, error) {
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

func (r *answerReader) list() (numbers []int64, err error) {
	if r.decoder.PeekKind() != '[' {
		return nil, r.value()
	}
	if _, err := r.decoder.ReadToken(); err != nil {
		return nil, err
	}
	for kind := r.decoder.PeekKind(); kind != ']'; kind = r.decoder.PeekKind() {
		if kind != '{' {
			if err := r.value(); err != nil {
				return nil, err
			}
			continue
		}
		number, err := r.object()
		if err != nil {
			return nil, err
		}
		if parsed, err := strconv.ParseInt(number, 10, 64); err == nil {
			numbers = append(numbers, parsed)
		}
	}
	_, err = r.decoder.ReadToken()
	return numbers, err
}

func (r *answerReader) object() (number string, err error) {
	if _, err := r.decoder.ReadToken(); err != nil {
		return "", err
	}
	var id, messageID string
	var versions []int64
	var heldUnder map[string]heldSpan
	carriesBody := false
	for r.decoder.PeekKind() == '"' {
		token, err := r.decoder.ReadToken()
		if err != nil {
			return "", err
		}
		name := token.String()
		if replaced, repeated := heldUnder[name]; repeated {
			clear(r.held[replaced.from:replaced.to])
			delete(heldUnder, name)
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
			if heldUnder == nil {
				heldUnder = map[string]heldSpan{}
			}
			heldUnder[name] = heldSpan{from: from, to: len(r.held)}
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
		switch answer.RefusalCode() {
		case apicode.StaleEpoch.Name(), apicode.ParentContended.Name(), apicode.KeyInFlight.Name(), apicode.AnchorMissing.Name():
			return false
		}
	case http.StatusServiceUnavailable:
		return answer.RefusalCode() == contracts.CheckStatesUnsettled
	}
	return storedStatus(status)
}

// KeptAnswer is what a key keeps of its request's answer.
type KeptAnswer struct {
	status     int
	headers    http.Header
	response   []byte
	session    string
	settlement core.KeySettlement
	final      bool
	stepReads  json.RawMessage
}

func (s *Server) keptAnswerOf(r *http.Request, answer *core.KeyedAnswer, settlement core.KeySettlement) (KeptAnswer, bool, error) {
	if !storedAnswer(answer) || !settlement.KeepsAnswer {
		return KeptAnswer{}, false, nil
	}
	status := answer.FinalStatus()
	headers := maps.Clone(answer.Header())
	FilterKeyedHeaders(headers)
	delete(headers, core.TokenExpiresHeader)
	headers = withSuccessorValues(r, headers)
	var response []byte
	if !answer.Passed {
		if apirefusal.IsProblem(headers) {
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
				return KeptAnswer{}, false, fmt.Errorf("encode a keyed request's recipients: %w", err)
			}
			headers[core.StoredWriteRecipients] = []string{string(encoded)}
		}
		if artifactID, version := accesslog.FilePickerUpload(r.Context()); artifactID != "" && version > 0 {
			headers[storedFilePickerUpload] = []string{artifactID, strconv.Itoa(version)}
		}
		if route, mounted := core.MountedRoute(r.Context()); status/100 != 2 && mounted && s.keepsOwnRefusals(*route) {
			headers[core.StoredOwnRefusal] = []string{}
		}
		if caller, _, admitted := core.AdmittedCallerOf(r); admitted {
			if writer := access.WriterMark(caller); writer != "" {
				headers[core.StoredWriter] = []string{writer}
			}
		}
	}
	return KeptAnswer{
		status: status, headers: headers, response: response, session: accesslog.ActingSession(r.Context()), settlement: settlement,
		stepReads: answer.StepReads,
	}, true, nil
}

const (
	keepsAnswerColumns = `status = $6, headers = $7, response = $8, leased_at = null, answered_before_read_check = $9,
		recovery = nullif(case when $11 then jsonb_build_object('` + core.PointOutside + `', attempt)
			when $6 between 200 and 299 or not $10 and recovery->'` + core.PointOutside + `' = to_jsonb(attempt)
			then recovery - '` + core.PointOutside + `' else recovery end - '` + core.PointUnsettled + `', '{}')`
	keepsUnsettledColumns = `answered_before_read_check = $7,
		recovery = coalesce(recovery - '` + core.PointOutside + `', '{}') || jsonb_build_object('` + core.PointUnsettled + `', $6::jsonb)`
	unansweredClaim = `login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null`
)

// UnsettledAnswer is the answer of a write in a recovery point: what its commit knew of it. StepReads is what the last step
// of the route reads, where the answer has no Response to read it from.
type UnsettledAnswer struct {
	Status    int             `json:"status"`
	Headers   http.Header     `json:"headers"`
	Response  []byte          `json:"response"`
	StepReads json.RawMessage `json:"step_reads,omitempty"`
}

// Fill gives held this answer as the one that its key keeps.
func (u UnsettledAnswer) Fill(held *core.HeldRequestKey) {
	held.Status, held.Headers, held.Response, held.Kept, held.Unsettled = &u.Status, u.Headers, u.Response, u.Response != nil, true
	held.StepReads = u.StepReads
}

func (k KeptAnswer) args(claim core.RequestKeyClaim) []any {
	return []any{
		claim.Login, claim.Key, claim.Attempt, claim.CreatedAt, k.session, k.status, k.headers, k.response,
		k.settlement.AnsweredBeforeReadCheck, k.settlement.OutsideMayStand, k.settlement.TakesPoint,
	}
}

// SettleRequestKey keeps the answer of the request that holds claim, or gives the key back where the answer
// is not to be repeated. A PARENT_CONTENDED applied nothing and asks for a retry. The Legion daemon retries
// under the same key, and a kept refusal would answer it for as long as the key lives.
func (s *Server) SettleRequestKey(
	ctx context.Context, r *http.Request, claim core.RequestKeyClaim, answer *core.KeyedAnswer, settlement core.KeySettlement,
) {
	if kept, keeps, err := s.keptAnswerOf(r, answer, settlement); err != nil {
		slog.Error("dispatch: store a keyed request's answer", "status", answer.FinalStatus(), "error", err)
	} else if keeps {
		s.keepAnswer(ctx, r, claim, kept)
	} else {
		s.ReleaseRequestKey(ctx, claim)
	}
}

func (s *Server) keepAnswer(ctx context.Context, r *http.Request, claim core.RequestKeyClaim, kept KeptAnswer) {
	bookkeeping, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), core.KeyedBookkeeping)
	defer cancel()
	var pointless bool
	if err := store.AsOwnerIn(bookkeeping, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		rows, err := q.Query(bookkeeping, `
			update request_keys set charged_session = nullif($5, ''), `+keepsAnswerColumns+`
			where `+unansweredClaim+`
			returning recovery is null`, kept.args(claim)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := rows.Scan(&pointless); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		slog.Error("dispatch: store a keyed request's answer", "status", kept.status, "error", err)
	}
	if pointless {
		s.logPointless(r, kept)
	}
}

// logPointless tells of a success that its key kept with no recovery point, on a route whose Recovery answers each
// repeat, so that no repeat gets an answer.
func (s *Server) logPointless(r *http.Request, kept KeptAnswer) {
	route, mounted := core.MountedRoute(r.Context())
	if mounted && kept.settlement.NeedsPoint && kept.status/100 == 2 && kept.headers[storedProblemRepresentation] == nil {
		s.Log().Error("dispatch: a write that its Recovery answers kept no recovery point", "method", route.Method, "route", route.Pattern)
	}
}

// UnlikeStored is how live, which the handler gave after its commit, differs from the answer that the commit stored, ""
// where it does not. Who received the events of the write, and the parts that later names, may differ.
func UnlikeStored(live, stored *core.KeyedAnswer, later []string) string {
	if live.FinalStatus() != stored.FinalStatus() {
		return fmt.Sprintf("it answers %d, and its commit stored a %d", live.FinalStatus(), stored.FinalStatus())
	}
	ofLive, ofStored := comparedHeaders(live), comparedHeaders(stored)
	for name := range ofLive {
		if !slices.Equal(ofLive[name], ofStored[name]) {
			return fmt.Sprintf("its header %s is %q, and %q in the answer that its commit stored", name, ofLive[name], ofStored[name])
		}
	}
	for name := range ofStored {
		if _, held := ofLive[name]; !held {
			return fmt.Sprintf("it has no header %s, and the answer that its commit stored has", name)
		}
	}
	if live.Passed || stored.Passed {
		if live.Passed != stored.Passed && len(later) == 0 {
			return "its body and the one that its commit stored differ in length"
		}
		return ""
	}
	if len(later) == 0 {
		if !bytes.Equal(beforeRecipients(live.Body.Bytes()), beforeRecipients(stored.Body.Bytes())) {
			return "its body is not the one that its commit stored"
		}
		return ""
	}
	var ofLiveBody, ofStoredBody map[string]json.RawMessage
	if json.Unmarshal(live.Body.Bytes(), &ofLiveBody) != nil || json.Unmarshal(stored.Body.Bytes(), &ofStoredBody) != nil {
		return "a later step gives members of its body, which is no object"
	}
	for _, part := range append([]string{writeRecipientsMember}, later...) {
		dropMember(ofLiveBody, part)
		dropMember(ofStoredBody, part)
	}
	if !maps.EqualFunc(ofLiveBody, ofStoredBody, func(one, other json.RawMessage) bool { return bytes.Equal(one, other) }) {
		return fmt.Sprintf("its body differs from the one that its commit stored in more than %v", later)
	}
	return ""
}

func dropMember(object map[string]json.RawMessage, path string) {
	member, rest, nested := strings.Cut(path, ".")
	if !nested {
		delete(object, member)
		return
	}
	var inner map[string]json.RawMessage
	if json.Unmarshal(object[member], &inner) != nil || inner == nil {
		return
	}
	if dropMember(inner, rest); len(inner) == 0 {
		delete(object, member)
		return
	}
	if left, err := json.Marshal(inner); err == nil {
		object[member] = left
	}
}

const writeRecipientsMember = "write_recipients"

func beforeRecipients(body []byte) []byte {
	if at := bytes.LastIndex(body, []byte(`"`+writeRecipientsMember+`":`)); at >= 0 {
		return body[:at]
	}
	return body
}

func comparedHeaders(answer *core.KeyedAnswer) http.Header {
	headers := maps.Clone(answer.Header())
	FilterKeyedHeaders(headers)
	headers.Del("Content-Length")
	headers.Del(core.TokenExpiresHeader)
	return headers
}

func (s *Server) ReleaseRequestKey(ctx context.Context, claim core.RequestKeyClaim) {
	bookkeeping, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), core.KeyedBookkeeping)
	defer cancel()
	if err := store.AsOwnerIn(bookkeeping, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		rows, err := q.Query(bookkeeping, `
			with released as (
				update request_keys set leased_at = null
				where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
				  and (`+recoveryPointStored+` or committed_at is not null)
			)
			delete from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
			  and `+core.RecoveryPointAbsent+` and committed_at is null
		`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
		if err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	}); err != nil {
		slog.Error("dispatch: release a keyed request's key", "error", err)
	}
}

// Handing is what the commits of a keyed write leave under its key.
type Handing struct {
	server     *Server
	request    *http.Request
	handed     *core.HandedAnswer
	settlement func(*core.KeyedAnswer) core.KeySettlement
}

// HandingOf is the Handing of r, whose handler gives its answer to handed.
func (s *Server) HandingOf(r *http.Request, handed *core.HandedAnswer, settlement func(*core.KeyedAnswer) core.KeySettlement) *Handing {
	return &Handing{server: s, request: r, handed: handed, settlement: settlement}
}

func (h *Handing) answerFor(ctx context.Context, tx pgx.Tx) (*KeptAnswer, error) {
	if h == nil {
		return nil, nil
	}
	answer, final, err := h.handed.For(tx)
	if err != nil || answer == nil {
		return nil, err
	}
	if err := h.nameSteps(ctx, tx, answer); err != nil {
		return nil, err
	}
	kept, keeps, err := h.server.keptAnswerOf(h.request, answer, h.settlement(answer))
	if err != nil || !keeps {
		return nil, err
	}
	kept.final = final
	return &kept, nil
}

func (h *Handing) nameSteps(ctx context.Context, tx pgx.Tx, answer *core.KeyedAnswer) error {
	member, holds := RefusalStepsMember(answer)
	if !holds {
		return nil
	}
	body, named, err := h.server.withStepsReadIn(ctx, tx, h.request, member, answer.Body.Bytes(), InvocationStepKey(h.request))
	if err != nil || !named || len(body) > core.KeyedAnswerKept {
		return err
	}
	answer.ReplaceBody(body)
	return nil
}

func (h *Handing) marked(tx pgx.Tx, stores bool) {
	if h != nil {
		h.handed.Marked(tx, stores)
	}
}

// MarkRequestKeyCommitted marks the key of claim committed in the transaction of a write, and stores with the mark the
// answer that handing has for that transaction, where it has one.
func MarkRequestKeyCommitted(
	claim core.RequestKeyClaim, running *atomic.Bool, chargedSession func() string, handing *Handing,
) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		if !running.Load() {
			return nil
		}
		kept, err := handing.answerFor(ctx, tx)
		if err != nil {
			return err
		}
		claimed, answer := `login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4`, ``
		args := []any{claim.Login, claim.Key, claim.Attempt, claim.CreatedAt, chargedSession()}
		switch {
		case kept == nil:
		case kept.final:
			claimed, answer, args = unansweredClaim, `, `+keepsAnswerColumns, kept.args(claim)
		default:
			unsettled, err := json.Marshal(UnsettledAnswer{Status: kept.status, Headers: kept.headers, Response: kept.response, StepReads: kept.stepReads})
			if err != nil {
				return fmt.Errorf("encode the answer of a write: %w", err)
			}
			claimed, answer = unansweredClaim, `, `+keepsUnsettledColumns
			args = append(args, unsettled, kept.settlement.AnsweredBeforeReadCheck)
		}
		var wrote, marked, pointless bool
		if err := store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				with wrote as (
					select txid_current_if_assigned() is not null as yes
				), marked as (
					update request_keys set committed_at = coalesce(committed_at, now()), charged_session = nullif($5, '')`+answer+`
					where `+claimed+` and (select yes from wrote)
					returning recovery is null as pointless
				)
				select (select yes from wrote), exists (select 1 from marked), coalesce((select pointless from marked), false)
			`, args...).Scan(&wrote, &marked, &pointless)
		}); err != nil {
			return fmt.Errorf("mark an idempotency key committed: %w", err)
		}
		if wrote && !marked {
			return core.ErrRequestKeyTakenOver
		}
		if marked {
			handing.marked(tx, kept != nil)
		}
		if pointless && kept != nil && kept.final {
			handing.server.logPointless(handing.request, *kept)
		}
		return nil
	}
}
