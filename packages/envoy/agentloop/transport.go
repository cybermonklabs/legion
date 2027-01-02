package agentloop

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/serverwait"
)

type modelTransport struct {
	base        http.RoundTripper
	kind        Kind
	token       func(context.Context) (string, error)
	query       url.Values
	session     string
	endpoint    string
	posted      atomic.Pointer[string]
	deployment  string
	streamLimit int64
	idled       atomic.Bool
	meter       *attemptMeter // set only for a Call
	sentTokens  atomic.Int64  // estimated input from written requests with no HTTP status
	replyBytes  atomic.Int64  // request size for the successful HTTP response
	tooLarge    atomic.Bool
	status      atomic.Int32
	named       atomic.Int64
	filtered    atomic.Bool
	filterWords atomic.Pointer[string]

	final                 json.RawMessage
	log                   *slog.Logger
	clock                 Clock
	end                   time.Time
	onWait                func(until time.Time)
	beforeSend            func(context.Context, string, int64) error
	tools                 toolRewrite
	prompt                *wirePrompt
	compact               *CompactRequest
	compactionBlocks      []json.RawMessage
	compactionDropsChoice bool
}

const filterPeek = 64 << 10

var contentFilterMark = regexp.MustCompile(`"(?:finish_reason|code)"\s*:\s*"content_filter"|"ResponsibleAIPolicyViolation"`)

const (
	filterErrorLimit = 200
	filterWordsLimit = 400
)

var errStreamTooLarge = errors.New("the model's response passed its stream limit")

func (t *modelTransport) overLimit() bool {
	return t.tooLarge.Load()
}

func (t *modelTransport) failedStatus() int {
	return int(t.status.Load())
}

func (t *modelTransport) namedWait() time.Duration {
	return time.Duration(t.named.Load())
}

func (t *modelTransport) contentFiltered() bool {
	return t.filtered.Load()
}

func (t *modelTransport) contentFilterWords() string {
	if words := t.filterWords.Load(); words != nil {
		return *words
	}
	return ""
}

func newModelTransport(endpoint Endpoint, final json.RawMessage, log *slog.Logger, c Clock, end time.Time) *modelTransport {
	return &modelTransport{
		base: http.DefaultTransport, kind: endpoint.Kind, token: endpoint.Token, query: endpoint.Query,
		endpoint: endpoint.BaseURL, final: final, log: cmp.Or(log, slog.Default()), clock: c, end: end,
	}
}

func deploymentOf(model Model) string {
	return cmp.Or(model.Endpoint.Deployment, model.ID)
}

func (t *modelTransport) client() *http.Client {
	return &http.Client{Transport: t, CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		return &ownFailure{fmt.Errorf("the %s endpoint answered %s, a redirect to %s, which is never followed",
			t.kind, req.Response.Status, req.URL.Host)}
	}}
}

type ownFailure struct{ err error }

func (f *ownFailure) Error() string { return f.err.Error() }
func (f *ownFailure) Unwrap() error { return f.err }

func (t *modelTransport) failure(err error) error {
	var posted string
	if p := t.posted.Load(); p != nil {
		posted = *p
	}
	var own *ownFailure
	var quoted *url.Error
	switch {
	case errors.As(err, &own):
		return own
	case errors.As(err, &quoted):
		return redact.CauseAt(err, t.endpoint, posted)
	case posted != "" && t.failedStatus() != 0 && !redact.Clean(t.endpoint):
		return errors.New(strings.ReplaceAll(err.Error(), posted, redact.NotPrinted))
	}
	return shownFailure(t.endpoint, err)
}

func shownFailure(base string, err error) error {
	if redact.Clean(base) {
		return err
	}
	return redact.Error(err, base)
}

const defaultRetryWait = time.Second

func (t *modelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	posted := req.URL.String()
	t.posted.Store(&posted)
	body, size := &sentBody{first: req.Body, reopen: req.GetBody}, req.ContentLength
	// The SDK already has the serialized bytes and a reader for a resend. Only read them again
	// when we must change those bytes, supply a missing reader, or learn a length the attempt
	// meter counts and the SDK did not state.
	compaction := t.compact != nil || len(t.compactionBlocks) > 0
	if body.first == nil || body.reopen == nil || t.prompt != nil || t.final != nil || t.tools.choice != nil ||
		compaction || (t.meter != nil && size < 0) {
		wire, err := t.prepareBody(req)
		if err != nil {
			return nil, err
		}
		body, size = &sentBody{reopen: wire.reopen}, wire.size()
	}
	// No attempt starts once RoundTrip returns. The HTTP transport keeps each attempt's request
	// until its response body ends, so nothing it keeps may hold the bytes after that.
	defer body.release()
	betas, err := t.tools.betas(req.Header)
	if err != nil {
		return nil, &ownFailure{err}
	}
	if compaction {
		if betas == "" {
			betas = strings.Join(req.Header.Values("anthropic-beta"), ",")
		}
		if !slices.ContainsFunc(strings.Split(betas, ","), func(beta string) bool {
			return strings.TrimSpace(beta) == AnthropicCompactionBeta
		}) {
			if betas != "" {
				betas += ","
			}
			betas += AnthropicCompactionBeta
		}
	}
	ctx := req.Context()
	unauthorized := false
	for attempt := 0; ; attempt++ {
		t.status.Store(0)
		t.named.Store(0)
		t.filtered.Store(false)
		t.filterWords.Store(nil)
		var key string
		if t.kind != AzureAnthropic || unauthorized {
			var err error
			if key, err = t.readToken(ctx); err != nil {
				return nil, &ownFailure{fmt.Errorf("reading the %s token: %w", t.kind, err)}
			}
		}
		if attempt == 0 && t.beforeSend != nil {
			if err := t.beforeSend(ctx, req.URL.Host, size); err != nil {
				return nil, &ownFailure{err}
			}
		}
		wireCtx, cancel := context.WithCancel(ctx)
		var sent atomic.Bool
		if t.meter != nil {
			wireCtx = httptrace.WithClientTrace(wireCtx, &httptrace.ClientTrace{
				WroteRequest: func(info httptrace.WroteRequestInfo) { sent.Store(info.Err == nil) },
			})
		}
		r := req.Clone(wireCtx)
		if r.Body, err = body.open(); err != nil {
			cancel()
			return nil, err
		}
		r.ContentLength, r.GetBody = size, body.open
		switch t.kind {
		case AnthropicMessages:
			r.Header.Set("X-Api-Key", key)
		case OpenAIResponses, OpenAIChat, SystemOne:
			r.Header.Set("Authorization", "Bearer "+key)
		case AzureAnthropic:
			if unauthorized {
				r.Header.Set("Authorization", "Bearer "+key)
			}
		}
		if betas != "" {
			r.Header.Set("anthropic-beta", betas)
		}
		if t.session != "" {
			r.Header.Set("X-Litellm-Session-Id", t.session)
		}
		if len(t.query) > 0 {
			q := r.URL.Query()
			for name, values := range t.query {
				if _, ok := q[name]; !ok {
					q[name] = values
				}
			}
			r.URL.RawQuery = q.Encode()
		}
		resp, err := t.base.RoundTrip(r)
		noRetry := err == nil && resp.Header.Get("X-Should-Retry") == "false"
		if attempt == 0 && err == nil && resp.StatusCode == http.StatusUnauthorized && !noRetry {
			cancel()
			_ = resp.Body.Close()
			unauthorized = true
			continue
		}
		if err == nil && resp.StatusCode >= http.StatusBadRequest {
			t.status.Store(int32(resp.StatusCode))
		}
		wait, retry := retryable(resp, err, t.clock)
		retry = retry && !noRetry && attempt == 0 && waitable(ctx, wait, t.clock, t.end)
		limited := err == nil && resp.StatusCode == http.StatusTooManyRequests
		if limited {
			t.rateLimited(attempt, wait, retry)
		}
		if err != nil && sent.Load() {
			t.sentTokens.Add(int64(estimatedTokens(int(size))))
		}
		if retry {
			cancel()
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !t.pause(ctx, wait, limited) {
				return nil, ctx.Err()
			}
			continue
		}
		if err != nil {
			cancel()
			return nil, err
		}
		resp.Body = t.watchIdle(wireCtx, cancel, resp.Body)
		if resp.StatusCode/100 != 2 {
			t.peekFilter(resp)
			if retryStatus(resp) {
				if wait, named := serverwait.Read(resp.Header, t.clock.Now()); named {
					t.named.Store(int64(wait))
				}
			}
		}
		if t.streamLimit > 0 {
			resp.Body = &limitedBody{ReadCloser: resp.Body, left: t.streamLimit, over: &t.tooLarge}
		}
		if anthropicKind(t.kind) && resp.StatusCode/100 == 2 {
			resp.Body = &stopCheckedBody{ReadCloser: resp.Body}
		}
		if t.meter != nil && resp.StatusCode/100 == 2 {
			t.replyBytes.Store(size)
			resp.Body = &meterBody{ReadCloser: resp.Body, meter: t.meter}
		}
		return resp, nil
	}
}

func (t *modelTransport) prepareBody(req *http.Request) (wireBody, error) {
	var body []byte
	if req.Body != nil {
		// The SDK states the length: read into one buffer of that size, rather than growing one
		// as io.ReadAll does, which allocates several times the request on the way.
		buf := bytes.NewBuffer(make([]byte, 0, max(req.ContentLength, 0)+bytes.MinRead))
		_, err := buf.ReadFrom(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return wireBody{}, err
		}
		body = buf.Bytes()
	}
	// Schema and tool-choice changes touch the envelope, not the cached prompt
	// groups. Apply them before opening readers over the assembled request.
	body, err := t.tools.apply(t.inFinalOrder(body))
	if err != nil {
		return wireBody{}, &ownFailure{err}
	}
	if t.compact != nil || len(t.compactionBlocks) > 0 {
		blocks := t.compactionBlocks
		if t.prompt != nil && len(blocks) > 0 {
			// The SDK did not encode the reused groups; their cached bytes already contain
			// the original blocks. Restore just the SDK's suffix before learning new groups.
			skipped := t.prompt.reusedCompactions()
			if skipped > len(blocks) {
				return wireBody{}, &ownFailure{errCompactionReplay}
			}
			blocks = blocks[skipped:]
		}
		body = rewriteCompaction(body, blocks, t.compact, t.compactionDropsChoice)
		if body == nil {
			return wireBody{}, &ownFailure{errCompactionReplay}
		}
	}
	if t.prompt != nil {
		assembled, err := t.prompt.apply(body)
		if err != nil {
			return wireBody{}, &ownFailure{err}
		}
		return assembled, nil
	}
	return wireBody{body: body}, nil
}

// sentBody lends one RoundTrip's request bytes to its attempts: first, the SDK's own reader, to
// the first attempt, and a reader reopen opens to each later one. release drops both.
type sentBody struct {
	mu     sync.Mutex
	first  io.ReadCloser
	reopen func() (io.ReadCloser, error)
}

var errBodyReleased = errors.New("agentloop: the request body was read after its call ended")

func (b *sentBody) open() (io.ReadCloser, error) {
	b.mu.Lock()
	rc, reopen := b.first, b.reopen
	b.first = nil
	b.mu.Unlock()
	if rc == nil {
		if reopen == nil {
			return nil, errBodyReleased
		}
		var err error
		if rc, err = reopen(); err != nil {
			return nil, err
		}
	}
	if rc == http.NoBody {
		return rc, nil
	}
	return &attemptBody{rc: rc}, nil
}

func (b *sentBody) release() {
	b.mu.Lock()
	first := b.first
	b.first, b.reopen = nil, nil
	b.mu.Unlock()
	if first != nil {
		_ = first.Close()
	}
}

// attemptBody is one attempt's request body. The HTTP transport closes it once the request is
// written, but keeps the request until the response body ends, which for a streamed reply can be
// minutes; Close lets the bytes go. The transport may close it while another goroutine reads.
type attemptBody struct {
	mu sync.Mutex
	rc io.ReadCloser
}

func (b *attemptBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rc == nil {
		return 0, errBodyReleased
	}
	return b.rc.Read(p)
}

func (b *attemptBody) Close() error {
	b.mu.Lock()
	rc := b.rc
	b.rc = nil
	b.mu.Unlock()
	if rc == nil {
		return nil
	}
	return rc.Close()
}

func (t *modelTransport) pause(ctx context.Context, wait time.Duration, limited bool) bool {
	until := t.clock.Now().Add(wait)
	elapsed := t.clock.After(wait)
	if limited && wait > 0 && t.onWait != nil {
		t.onWait(until)
		defer t.onWait(time.Time{})
	}
	select {
	case <-elapsed:
		return true
	case <-ctx.Done():
		return false
	}
}

func (t *modelTransport) peekFilter(resp *http.Response) {
	head, _ := io.ReadAll(io.LimitReader(resp.Body, filterPeek))
	if words, filtered := ContentFilterRefusal(head); filtered {
		t.filtered.Store(true)
		t.filterWords.Store(&words)
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
}

func ContentFilterRefusal(body []byte) (string, bool) {
	if !contentFilterMark.Match(body) {
		return "", false
	}
	var words filterVerdict
	if trimmed := bytes.TrimSpace(body); bytes.HasPrefix(trimmed, []byte("{")) {
		words.read(trimmed)
	} else {
		for line := range bytes.Lines(body) {
			if data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
				words.read(bytes.TrimSpace(data))
			}
		}
	}
	return words.String(), true
}

type filterVerdict struct {
	errors, labels []string
}

func (v *filterVerdict) read(data []byte) {
	var value any
	if json.Unmarshal(data, &value) == nil {
		v.walk(value)
	}
}

func (v *filterVerdict) walk(value any) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			v.walk(item)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			child, _ := value[key].(map[string]any)
			switch key {
			case "error":
				v.addError(child)
			case "content_filter_result", "content_filter_results":
				v.addLabels(child)
			}
			v.walk(value[key])
		}
	}
}

func (v *filterVerdict) addError(object map[string]any) {
	code, _ := object["code"].(string)
	message, _ := object["message"].(string)
	text := strings.TrimSpace(code)
	if message = strings.Join(strings.Fields(message), " "); message != "" {
		if text != "" {
			text += ": "
		}
		text += message
	}
	if text = strings.TrimSpace(cutBytes(text, filterErrorLimit)); text != "" && !slices.Contains(v.errors, text) {
		v.errors = append(v.errors, text)
	}
}

func (v *filterVerdict) addLabels(results map[string]any) {
	for _, label := range slices.Sorted(maps.Keys(results)) {
		if result, ok := results[label].(map[string]any); ok && result["filtered"] == true && !slices.Contains(v.labels, label) {
			v.labels = append(v.labels, label)
		}
	}
}

func (v *filterVerdict) String() string {
	parts := slices.Clone(v.errors)
	if len(v.labels) > 0 {
		parts = append(parts, "filtered: "+strings.Join(v.labels, ", "))
	}
	return cutBytes(strings.Join(parts, "; "), filterWordsLimit)
}

func cutBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func (t *modelTransport) rateLimited(attempt int, wait time.Duration, retry bool) {
	slog.Warn("agentloop: the model service answered 429, its rate limit",
		"deployment", t.deployment, "attempt", attempt+1, "wait", wait, "retry", retry)
}

func (t *modelTransport) readToken(ctx context.Context) (key string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("agentloop: an endpoint's token callback panicked", "panic", recovered, "stack", string(debug.Stack()))
			key, err = "", fmt.Errorf("the token callback panicked: %v", recovered)
		}
	}()
	return t.token(ctx)
}

type limitedBody struct {
	io.ReadCloser
	left int64
	over *atomic.Bool
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		var one [1]byte
		if n, err := b.ReadCloser.Read(one[:]); n == 0 && err != nil {
			return 0, err
		}
		b.over.Store(true)
		return 0, errStreamTooLarge
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}

type stopCheckedBody struct {
	io.ReadCloser
	line              []byte
	long              bool
	stopping, stopped bool
}

const stopLineMax = 64

func (b *stopCheckedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	for _, c := range p[:n] {
		if c != '\n' {
			if len(b.line) < stopLineMax {
				b.line = append(b.line, c)
			} else {
				b.long = true
			}
			continue
		}
		line := bytes.TrimSpace(b.line)
		switch {
		case b.long:
		case len(line) == 0:
			b.stopped = b.stopped || b.stopping
			b.stopping = false
		case isStopLine(line):
			b.stopping = true
		}
		b.line, b.long = b.line[:0], false
	}
	if err == io.EOF && !b.stopped {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func isStopLine(line []byte) bool {
	field, value, found := bytes.Cut(line, []byte(":"))
	if !found {
		return false
	}
	value = bytes.TrimSpace(value)
	switch string(field) {
	case "event":
		return string(value) == "message_stop"
	case "data":
		var event struct {
			Type string `json:"type"`
		}
		return json.Unmarshal(value, &event) == nil && event.Type == "message_stop"
	}
	return false
}

func finalSchemaPath(kind Kind) []string {
	switch kind {
	case AnthropicMessages, AzureAnthropic:
		return []string{"output_config", "format", "schema"}
	case OpenAIResponses:
		return []string{"text", "format", "schema"}
	case OpenAIChat:
		return []string{"response_format", "json_schema", "schema"}
	default:
		return nil
	}
}

func (t *modelTransport) inFinalOrder(body []byte) []byte {
	path := finalSchemaPath(t.kind)
	if t.final == nil || path == nil {
		return body
	}
	unordered := func(reason string) []byte {
		t.log.Warn("agentloop: the final schema was not put back in its caller's order, so this call sends it as the SDK wrote it",
			"protocol", string(t.kind), "reason", reason)
		return body
	}
	members, ok := jsonParts(body, jsontext.KindBeginObject)
	if !ok {
		return unordered("the body is no JSON object")
	}
	if anthropicKind(t.kind) && offersTools(body, members) {
		return withoutFormat(body, members)
	}
	start, end := 0, len(body)
	for i, name := range path {
		if i > 0 {
			if members, ok = jsonParts(body[start:end], jsontext.KindBeginObject); !ok {
				return unordered(strings.Join(path[:i], ".") + " is no JSON object")
			}
		}
		j := memberIndex(members, name)
		if j < 0 {
			return unordered(fmt.Sprintf("no member %q on the path %s", name, strings.Join(path, ".")))
		}
		start, end = start+members[j].start, start+members[j].end
	}
	schema := body[start:end]
	sent, want := jsontext.Value(schema).Kind(), jsontext.Value(t.final).Kind()
	if sent == want {
		if ordered, ok := appendInOrder(make([]byte, 0, len(schema)), schema, t.final); ok {
			if bytes.Equal(ordered, schema) {
				return body
			}
			return slices.Concat(body[:start], ordered, body[end:])
		}
	} else if name, ok := jsonKinds[want]; ok {
		return unordered(fmt.Sprintf("the schema at %s is a JSON %s where Final is a JSON %s",
			strings.Join(path, "."), jsonKinds[sent], name))
	}
	return unordered("Final is no JSON the transport can read")
}

func withoutFormat(body []byte, members []jsonPart) []byte {
	i := memberIndex(members, "output_config")
	if i < 0 {
		return body
	}
	config := body[members[i].start:members[i].end]
	inner, _ := jsonParts(config, jsontext.KindBeginObject)
	j := memberIndex(inner, "format")
	switch {
	case j < 0:
		return body
	case len(inner) == 1:
		return withoutMember(body, members, i)
	}
	return slices.Concat(body[:members[i].start], withoutMember(config, inner, j), body[members[i].end:])
}

var errCompactionReplay = errors.New("agentloop: could not put the Anthropic compaction blocks back into the request")

// rewriteCompaction replaces the SDK's lossy compaction placeholders with the stored blocks,
// keeping the cache marks it placed. It edits JSON ranges instead of marshaling the request
// again, so the other fields of the cached prefix are untouched. A mismatch returns nil rather
// than sending a placeholder where the provider requires a signed block.
func rewriteCompaction(body []byte, blocks []json.RawMessage, request *CompactRequest, dropChoice bool) []byte {
	if request == nil && len(blocks) == 0 {
		return body
	}
	members, ok := jsonParts(body, jsontext.KindBeginObject)
	if !ok {
		return nil
	}
	var out []byte
	at := 0
	replace := func(from, to int, value []byte) {
		if out == nil {
			out = make([]byte, 0, len(body)+len(value)-(to-from))
		}
		out = append(append(out, body[at:from]...), value...)
		at = to
	}
	last := -1
	for i, field := range members {
		value := body[field.start:field.end]
		var remove bool
		var replacement []byte
		if request != nil {
			switch field.name {
			case "tool_choice":
				// Call gave the SDK an auto choice in place of a forced choice.
				remove = dropChoice
			case "stop_sequences", "context_management", "compaction":
				remove = true
			case "output_config":
				config, _ := jsonParts(value, jsontext.KindBeginObject)
				if format := memberIndex(config, "format"); format >= 0 {
					remove = len(config) == 1
					if !remove {
						replacement = withoutMember(value, config, format)
					}
				}
			}
		}
		if remove {
			continue
		}
		if i > last+1 {
			if last < 0 {
				end := members[i-1].end
				replace(bytes.IndexByte(body, '{')+1, end+bytes.IndexByte(body[end:], ',')+1, nil)
			} else {
				replace(members[last].end, members[i-1].end, nil)
			}
		}
		last = i
		if replacement != nil {
			replace(field.start, field.end, replacement)
		}
		if field.name == "messages" && len(blocks) > 0 {
			if !replaceCompactionBlocks(value, field.start, blocks, replace) {
				return nil
			}
			blocks = nil
		}
	}
	if len(blocks) != 0 {
		return nil
	}
	if last < len(members)-1 {
		start := bytes.IndexByte(body, '{') + 1
		if last >= 0 {
			start = members[last].end
		}
		replace(start, members[len(members)-1].end, nil)
	}
	if request != nil {
		config, _ := json.Marshal(struct {
			Type         string `json:"type"`
			Instructions string `json:"instructions,omitempty"`
		}{Type: "summarize", Instructions: request.Instructions})
		end := bytes.LastIndexByte(body, '}')
		replace(end, end, nil)
		if last >= 0 {
			out = append(out, ',')
		}
		out = append(append(out, `"compaction":`...), config...)
	}
	return append(out, body[at:]...)
}

func replaceCompactionBlocks(messages []byte, offset int, blocks []json.RawMessage, replace func(int, int, []byte)) bool {
	rows, _ := jsonParts(messages, jsontext.KindBeginArray)
	for _, row := range rows {
		message := messages[row.start:row.end]
		fields, _ := jsonParts(message, jsontext.KindBeginObject)
		i := memberIndex(fields, "content")
		if i < 0 {
			continue
		}
		content := message[fields[i].start:fields[i].end]
		parts, _ := jsonParts(content, jsontext.KindBeginArray)
		for _, part := range parts {
			placeholder := content[part.start:part.end]
			if !isCompactionJSON(placeholder) {
				continue
			}
			if len(blocks) == 0 {
				return false
			}
			raw := []byte(blocks[0])
			blocks = blocks[1:]
			keys, _ := jsonParts(placeholder, jsontext.KindBeginObject)
			if i := memberIndex(keys, "cache_control"); i >= 0 {
				var err error
				raw, err = withMember(raw, "cache_control", placeholder[keys[i].start:keys[i].end])
				if err != nil {
					return false
				}
			}
			start := offset + row.start + fields[i].start
			replace(start+part.start, start+part.end, raw)
		}
	}
	return len(blocks) == 0
}

func offersTools(body []byte, members []jsonPart) bool {
	value := func(name string) []byte {
		if i := memberIndex(members, name); i >= 0 {
			return body[members[i].start:members[i].end]
		}
		return nil
	}
	tools := jsontext.NewDecoder(bytes.NewBuffer(value("tools")))
	if open, err := tools.ReadToken(); err != nil || open.Kind() != jsontext.KindBeginArray ||
		tools.PeekKind() == jsontext.KindEndArray {
		return false
	}
	choice := value("tool_choice")
	if choice == nil {
		return true
	}
	var read struct {
		Type *string `json:"type"`
	}
	return json.Unmarshal(choice, &read) == nil && read.Type != nil && *read.Type != "none"
}

func withoutMember(object []byte, parts []jsonPart, j int) []byte {
	from, to := bytes.IndexByte(object, '{')+1, parts[j].end
	switch {
	case j > 0:
		from = parts[j-1].end
	case len(parts) > 1:
		to += bytes.IndexByte(object[to:], ',') + 1
	}
	return slices.Concat(object[:from], object[to:])
}

var jsonKinds = map[jsontext.Kind]string{
	jsontext.KindBeginObject: "object", jsontext.KindBeginArray: "array", jsontext.KindString: "string",
	jsontext.KindNumber: "number", jsontext.KindTrue: "true", jsontext.KindFalse: "false",
	jsontext.KindNull: "null",
}

func appendInOrder(dst, sent, final []byte) ([]byte, bool) {
	kind := jsontext.Value(sent).Kind()
	if (kind != jsontext.KindBeginObject && kind != jsontext.KindBeginArray) || jsontext.Value(final).Kind() != kind {
		return append(dst, sent...), true
	}
	sentParts, ok := jsonParts(sent, kind)
	if !ok {
		return nil, false
	}
	finalParts, ok := jsonParts(final, kind)
	if !ok {
		return nil, false
	}
	type pair struct {
		sent  jsonPart
		final []byte
	}
	pairs := make([]pair, 0, len(sentParts))
	end := jsontext.KindEndArray
	if kind == jsontext.KindBeginArray {
		for i, p := range sentParts {
			var f []byte
			if i < len(finalParts) {
				f = final[finalParts[i].start:finalParts[i].end]
			}
			pairs = append(pairs, pair{sent: p, final: f})
		}
	} else {
		end = jsontext.KindEndObject
		placed := make([]bool, len(sentParts))
		for _, f := range finalParts {
			if i := memberIndex(sentParts, f.name); i >= 0 {
				pairs = append(pairs, pair{sent: sentParts[i], final: final[f.start:f.end]})
				placed[i] = true
			}
		}
		for i, p := range sentParts {
			if !placed[i] {
				pairs = append(pairs, pair{sent: p})
			}
		}
	}
	dst = append(dst, byte(kind))
	for i, p := range pairs {
		if i > 0 {
			dst = append(dst, ',')
		}
		if kind == jsontext.KindBeginObject {
			var err error
			if dst, err = jsontext.AppendQuote(dst, p.sent.name); err != nil {
				return nil, false
			}
			dst = append(dst, ':')
		}
		if dst, ok = appendInOrder(dst, sent[p.sent.start:p.sent.end], p.final); !ok {
			return nil, false
		}
	}
	return append(dst, byte(end)), true
}

type jsonPart struct {
	name       string
	start, end int
}

func memberIndex(parts []jsonPart, name string) int {
	return slices.IndexFunc(parts, func(p jsonPart) bool { return p.name == name })
}

func jsonParts(value []byte, kind jsontext.Kind) (all []jsonPart, ok bool) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(value))
	if open, err := dec.ReadToken(); err != nil || open.Kind() != kind {
		return nil, false
	}
	for {
		switch dec.PeekKind() {
		case jsontext.KindEndObject, jsontext.KindEndArray:
			return all, true
		}
		var p jsonPart
		if kind == jsontext.KindBeginObject {
			name, err := dec.ReadToken()
			if err != nil {
				return nil, false
			}
			p.name = name.String()
		}
		v, err := dec.ReadValue()
		if err != nil {
			return nil, false
		}
		p.end = int(dec.InputOffset())
		p.start = p.end - len(v)
		all = append(all, p)
	}
}

func retryable(resp *http.Response, err error, c Clock) (time.Duration, bool) {
	if err != nil {
		return defaultRetryWait, !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
	}
	if !retryStatus(resp) {
		return 0, false
	}
	if wait, named := serverwait.Read(resp.Header, c.Now()); named {
		return wait, true
	}
	return defaultRetryWait, true
}

func retryStatus(resp *http.Response) bool {
	return httpoutage.Is(resp.StatusCode) ||
		resp.StatusCode >= http.StatusBadRequest && resp.Header.Get("X-Should-Retry") == "true"
}

func waitable(ctx context.Context, wait time.Duration, c Clock, end time.Time) bool {
	if ctx.Err() != nil {
		return false
	}
	if !end.IsZero() && end.Sub(c.Now()) <= wait {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) > wait
}
