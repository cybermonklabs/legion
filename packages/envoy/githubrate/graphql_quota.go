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

// ObserveGraphQLQuotaResponse reads one GraphQL answer for the old Legion daemon's GitHub relay
// (packages/daemon), its only caller, by the classification that daemon keeps until it is
// deleted. Every other process reads answers by the refusal rule (ReadAnswer, LogRefusal,
// QuotaObserver).
func ObserveGraphQLQuotaResponse(installation string, response *http.Response, at time.Time, observe func(answer QuotaResponse, inspected bool)) {
	if response == nil || response.StatusCode == http.StatusNotModified {
		return
	}
	answer := quotaResponseHeaders(installation, "/graphql", response, at)
	if answer.Resource == "unknown" {
		answer.Resource = GraphQL
	}
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests {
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
	r.err = err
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
	var kind LimitKind
	if scanned, _ := scanGraphQLEnvelope(body, restMessage, func(errorType, message string) {
		entry := classifyGraphQLError(errorType, isSecondaryRefusalMessage(message))
		if entry == SecondaryLimit || kind == NoLimit {
			kind = entry
		}
	}); !scanned {
		return quotaBodyResult{}
	}
	return quotaBodyResult{kind: kind, inspected: true}
}

// scanGraphQLEnvelope reads body as one JSON object to its end, hands each to each error of its
// errors, and reports whether it read it whole (scanned) and whether its data is an object (data).
func scanGraphQLEnvelope(body io.Reader, restMessage *string, each func(errorType, message string)) (scanned, data bool) {
	input := graphQLQuotaInput{Reader: body}
	dec := jsontext.NewDecoder(&input, jsontext.AllowDuplicateNames(true))
	input.decoder = dec
	if token, err := dec.ReadToken(); err != nil || token.Kind() != jsontext.KindBeginObject {
		return false, false
	}
	var seenErrors, seenMessage bool
	for dec.PeekKind() != jsontext.KindEndObject {
		name, err := dec.ReadToken()
		if err != nil {
			return false, false
		}
		if restMessage != nil && name.String() == "message" {
			if seenMessage {
				return false, false
			}
			seenMessage = true
			value, err := dec.ReadToken()
			if err != nil || (value.Kind() != jsontext.KindString && value.Kind() != jsontext.KindNull) {
				return false, false
			}
			if value.Kind() == jsontext.KindString {
				*restMessage = value.String()
			}
			continue
		}
		if name.String() != "errors" {
			data = data || name.String() == "data" && dec.PeekKind() == jsontext.KindBeginObject
			if err := dec.SkipValue(); err != nil {
				return false, false
			}
			continue
		}
		if seenErrors {
			return false, false
		}
		seenErrors = true
		if !scanGraphQLErrors(dec, each) {
			return false, false
		}
	}
	if restMessage != nil && !seenErrors && !seenMessage {
		return false, false
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, false
	}
	if _, err := dec.ReadToken(); err != io.EOF || input.err != io.EOF {
		return false, false
	}
	return true, data
}

func scanGraphQLErrors(dec *jsontext.Decoder, each func(errorType, message string)) bool {
	token, err := dec.ReadToken()
	if err != nil {
		return false
	}
	if token.Kind() == jsontext.KindNull {
		return true
	}
	if token.Kind() != jsontext.KindBeginArray {
		return false
	}
	for dec.PeekKind() != jsontext.KindEndArray {
		errorType, message, ok := readGraphQLQuotaError(dec)
		if !ok {
			return false
		}
		each(errorType, message)
	}
	_, err = dec.ReadToken()
	return err == nil
}

func readGraphQLQuotaError(dec *jsontext.Decoder) (errorType, message string, ok bool) {
	if token, err := dec.ReadToken(); err != nil || token.Kind() != jsontext.KindBeginObject {
		return "", "", false
	}
	var seenType, seenMessage bool
	for dec.PeekKind() != jsontext.KindEndObject {
		name, err := dec.ReadToken()
		if err != nil {
			return "", "", false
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
				return "", "", false
			}
			continue
		}
		if *seen {
			return "", "", false
		}
		*seen = true
		token, err := dec.ReadToken()
		if err != nil {
			return "", "", false
		}
		switch token.Kind() {
		case jsontext.KindString:
			*field = token.String()
		case jsontext.KindNull:
		default:
			return "", "", false
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return "", "", false
	}
	return errorType, message, true
}
