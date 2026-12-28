package githubrate

import (
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ObserveGraphQLQuotaResponse reads one of GitHub's answers to a GraphQL query for the old Legion
// daemon's GitHub relay (packages/daemon), its only caller, by the refusal rule, as
// ObserveHTTPQuotaResponse reads a REST call's: a query's 200 by its errors and its headers, a 401,
// 403, 422 or 429 as a REST call's answer of that status, and any other answer observed at once. Its
// resource is GraphQL where GitHub's headers name none.
func ObserveGraphQLQuotaResponse(installation string, response *http.Response, at time.Time, observe func(answer QuotaResponse, inspected bool)) {
	if response == nil || response.StatusCode == http.StatusNotModified {
		return
	}
	answer := quotaResponseHeaders(installation, "/graphql", response, at)
	if answer.Resource == "unknown" {
		answer.Resource = GraphQL
	}
	if answer.Status != http.StatusOK && !isRuleRefusalStatus(answer.Status) {
		observe(answer, true)
		return
	}
	readRefusal(response, true, observeReading(answer, response.Header, observe))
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

// scanGraphQLEnvelope reads body as one JSON object to its end, hands each to each error of its
// errors, and reports whether it read it whole (scanned) and whether its data is an object (data).
func scanGraphQLEnvelope(body io.Reader, each func(errorType, message string)) (scanned, data bool) {
	input := graphQLQuotaInput{Reader: body}
	dec := jsontext.NewDecoder(&input, jsontext.AllowDuplicateNames(true))
	input.decoder = dec
	if token, err := dec.ReadToken(); err != nil || token.Kind() != jsontext.KindBeginObject {
		return false, false
	}
	var seenErrors bool
	for dec.PeekKind() != jsontext.KindEndObject {
		name, err := dec.ReadToken()
		if err != nil {
			return false, false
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
