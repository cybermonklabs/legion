package githubrate

import (
	"bytes"
	"compress/gzip"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ObserveGraphQLQuotaResponse watches an actual upstream GraphQL response. Attach it before
// anyone reads or translates the response. Pass the installation bound to the outgoing
// credential, or an empty string if unknown.
//
// The caller still owns reading and closing Body and sees its original bytes and errors. The
// observer never reads ahead from Body. It calls observe once, on end of read or early Close
// (immediately for a missing body or unsupported encoding). If the complete JSON envelope
// cannot be read within the decoder's bounds, refusal is unknown (inspected is false), but any
// valid budget headers are still in answer. The callback must not read or close Body.
func ObserveGraphQLQuotaResponse(installation string, response *http.Response, at time.Time, observe func(answer QuotaResponse, inspected bool)) {
	if response == nil || response.StatusCode == http.StatusNotModified {
		return
	}
	answer := quotaResponseHeaders(installation, "/graphql", response, at)
	if answer.Resource == "unknown" {
		answer.Resource = GraphQL
	}
	if isRefusalStatus(response.StatusCode) {
		observeHTTPQuotaBody(response, answer, true, observe)
		return
	}
	if response.StatusCode != http.StatusOK {
		observe(answer, true)
		return
	}
	compressed, supported := quotaBodyEncoding(response.Header)
	if response.Body == nil || response.Body == http.NoBody || !supported {
		observe(answer, false)
		return
	}

	requestID := quotaRequestID(response.Header)
	observeQuotaBody(response, func(reader io.Reader) quotaBodyResult {
		return readGraphQLQuota(reader, compressed)
	}, func(result quotaBodyResult) {
		if result.inspected && result.kind != NoLimit {
			answer.Kind, answer.RequestID = result.kind, requestID
		}
		observe(answer, result.inspected)
	})
}

// An HTTP refusal on a GraphQL endpoint can carry an errors envelope or a REST message.
// The wire and decoded body caps have already been checked for either form.
func classifyGraphQLQuotaFailure(kind LimitKind, body []byte) quotaBodyResult {
	var message string
	result := readGraphQLQuotaEnvelope(bytes.NewReader(body), &message)
	if !result.inspected {
		return quotaBodyResult{kind, false}
	}
	if result.kind != NoLimit {
		kind = result.kind
	}
	return quotaBodyResult{quotaKindFromMessage(kind, message), true}
}

func quotaBodyEncoding(header http.Header) (compressed, supported bool) {
	encodings := header.Values("Content-Encoding")
	switch len(encodings) {
	case 0:
		return false, true
	case 1:
		encoding := strings.TrimSpace(encodings[0])
		if strings.EqualFold(encoding, "gzip") {
			return true, true
		}
		return false, encoding == "" || strings.EqualFold(encoding, "identity")
	default:
		return false, false
	}
}

type quotaBodyResult struct {
	kind      LimitKind
	inspected bool
}

func observeQuotaBody(response *http.Response, parse func(io.Reader) quotaBodyResult, observe func(quotaBodyResult)) {
	reader, writer := io.Pipe()
	parsed := make(chan quotaBodyResult, 1)
	go func() {
		result := parse(reader)
		// Stop taking bytes before handing back the result, including on early parser error.
		_ = reader.Close()
		parsed <- result
	}()
	response.Body = &quotaObservingBody{body: response.Body, feed: writer, parsed: parsed, observe: observe}
}

type quotaObservingBody struct {
	body    io.ReadCloser
	feed    *io.PipeWriter
	parsed  <-chan quotaBodyResult
	observe func(quotaBodyResult)
	once    sync.Once
}

func (b *quotaObservingBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n != 0 {
		_, _ = b.feed.Write(p[:n])
	}
	if err != nil {
		b.finish(err == io.EOF)
	}
	return n, err
}

func (b *quotaObservingBody) Close() error {
	b.finish(false)
	return b.body.Close()
}

func (b *quotaObservingBody) finish(eof bool) {
	b.once.Do(func() {
		if eof {
			_ = b.feed.Close()
		} else {
			_ = b.feed.CloseWithError(io.ErrClosedPipe)
		}
		b.observe(<-b.parsed)
	})
}

const (
	graphQLQuotaReadAhead = 512 << 10
	graphQLQuotaDepth     = 64
)

var errGraphQLQuotaBound = errors.New("GitHub GraphQL quota inspection exceeded its decoder bound")

// SkipValue walks large objects without buffering them, but jsontext can buffer a single
// token and retain a name per open object. Bound read-ahead from the last completed token
// and the depth at each refill, not the total length of the response.
type graphQLQuotaInput struct {
	io.Reader
	decoder *jsontext.Decoder
	offset  int64
	err     error
}

func (r *graphQLQuotaInput) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	remaining := graphQLQuotaReadAhead - (r.offset - r.decoder.InputOffset())
	if remaining <= 0 || r.decoder.StackDepth() > graphQLQuotaDepth {
		return 0, errGraphQLQuotaBound
	}
	n, err := r.Reader.Read(p[:min(int64(len(p)), remaining)])
	r.offset += int64(n)
	r.err = err // jsontext can defer a read error when the read also returned bytes.
	return n, err
}

func readGraphQLQuota(body io.Reader, compressed bool) quotaBodyResult {
	if compressed {
		reader, err := gzip.NewReader(body)
		if err != nil {
			return quotaBodyResult{}
		}
		defer reader.Close()
		body = reader
	}
	return readGraphQLQuotaEnvelope(body, nil)
}

func readGraphQLQuotaEnvelope(body io.Reader, restMessage *string) quotaBodyResult {
	input := graphQLQuotaInput{Reader: body}
	// Do not retain all object keys in data. Reject duplicate keys we actually interpret.
	dec := jsontext.NewDecoder(&input, jsontext.AllowDuplicateNames(true))
	input.decoder = dec
	if token, err := dec.ReadToken(); err != nil || token.Kind() != jsontext.KindBeginObject {
		return quotaBodyResult{}
	}
	var kind LimitKind
	var seenErrors, seenMessage bool
	for dec.PeekKind() != jsontext.KindEndObject {
		name, err := dec.ReadToken()
		if err != nil {
			return quotaBodyResult{}
		}
		if restMessage != nil && name.String() == "message" {
			if seenMessage {
				return quotaBodyResult{}
			}
			seenMessage = true
			value, err := dec.ReadToken()
			if err != nil || (value.Kind() != jsontext.KindString && value.Kind() != jsontext.KindNull) {
				return quotaBodyResult{}
			}
			if value.Kind() == jsontext.KindString {
				*restMessage = value.String()
			}
			continue
		}
		if name.String() != "errors" {
			if err := dec.SkipValue(); err != nil {
				return quotaBodyResult{}
			}
			continue
		}
		if seenErrors {
			return quotaBodyResult{}
		}
		seenErrors = true
		var ok bool
		if kind, ok = readGraphQLQuotaErrors(dec); !ok {
			return quotaBodyResult{}
		}
	}
	if restMessage != nil && !seenErrors && !seenMessage {
		return quotaBodyResult{}
	}
	if _, err := dec.ReadToken(); err != nil {
		return quotaBodyResult{}
	}
	// Insist on the end of the stream, not just the end of the JSON. For gzip this makes
	// the decompressor check its trailer and reject truncation or a bad checksum.
	if _, err := dec.ReadToken(); err != io.EOF || input.err != io.EOF {
		return quotaBodyResult{}
	}
	return quotaBodyResult{kind: kind, inspected: true}
}

func readGraphQLQuotaErrors(dec *jsontext.Decoder) (LimitKind, bool) {
	token, err := dec.ReadToken()
	if err != nil {
		return NoLimit, false
	}
	if token.Kind() == jsontext.KindNull {
		return NoLimit, true
	}
	if token.Kind() != jsontext.KindBeginArray {
		return NoLimit, false
	}
	var kind LimitKind
	for dec.PeekKind() != jsontext.KindEndArray {
		entry, ok := readGraphQLQuotaError(dec)
		if !ok {
			return NoLimit, false
		}
		if entry == SecondaryLimit || kind == NoLimit {
			kind = entry
		}
	}
	_, err = dec.ReadToken()
	return kind, err == nil
}

func readGraphQLQuotaError(dec *jsontext.Decoder) (LimitKind, bool) {
	if token, err := dec.ReadToken(); err != nil || token.Kind() != jsontext.KindBeginObject {
		return NoLimit, false
	}
	var errorType, message string
	var seenType, seenMessage bool
	for dec.PeekKind() != jsontext.KindEndObject {
		name, err := dec.ReadToken()
		if err != nil {
			return NoLimit, false
		}
		var field *string
		var seen *bool
		switch name.String() {
		case "type":
			field, seen = &errorType, &seenType
		case "message":
			field, seen = &message, &seenMessage
		default:
			if err := dec.SkipValue(); err != nil {
				return NoLimit, false
			}
			continue
		}
		if *seen {
			return NoLimit, false
		}
		*seen = true
		token, err := dec.ReadToken()
		if err != nil {
			return NoLimit, false
		}
		switch token.Kind() {
		case jsontext.KindString:
			*field = token.String()
		case jsontext.KindNull:
		default:
			return NoLimit, false
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return NoLimit, false
	}
	// For a receipt, require GitHub's statement, not a mention of a secondary rate limit
	// in a permission error (which may, for example, quote a repository name).
	return classifyGraphQLError(errorType, isSecondaryRefusalMessage(message)), true
}
