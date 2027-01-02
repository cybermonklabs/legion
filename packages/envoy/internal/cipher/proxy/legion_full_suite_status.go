package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
)

// legionFullSuiteStatusBody checks the bytes the proxy sends to GitHub. The request can carry
// only the create-status fields, with one context and no alternate parsing of that context.
func legionFullSuiteStatusBody(r *http.Request) ([]byte, string) {
	sha, ok := strings.CutPrefix(r.URL.Path, proxyrules.LegionFullSuiteStatusPrefix)
	if !ok || len(sha) != 40 || strings.Trim(sha, "0123456789abcdef") != "" || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		return nil, "the path must name one exact Legion commit status and carry no query"
	}
	contentType := r.Header.Values("Content-Type")
	if len(contentType) != 1 || len(r.Header.Values("Content-Encoding")) != 0 {
		return nil, "the request must carry one JSON content type and no content encoding"
	}
	kind, params, err := mime.ParseMediaType(contentType[0])
	if err != nil || kind != "application/json" || len(params) != 0 || r.Body == nil {
		return nil, "the request must have an application/json body"
	}
	const limit = 8 << 10
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || len(body) > limit {
		return nil, "the status body cannot be read within 8 KiB"
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, "the status body must be one JSON object"
	}
	const contextField = 1
	var seen uint8
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, "a status field cannot be read"
		}
		var bit uint8
		switch key {
		case "context":
			bit = contextField
		case "state":
			bit = 2
		case "description":
			bit = 4
		case "target_url":
			bit = 8
		default:
			return nil, "the status carries a field other than context, state, description or target_url"
		}
		if seen&bit != 0 {
			return nil, "the status names a field twice"
		}
		seen |= bit
		tok, err := d.Token()
		value, ok := tok.(string)
		if err != nil || !ok {
			return nil, "each status field must be a string"
		}
		if bit == contextField && value != "legion/full-suite" {
			return nil, "the status context must be legion/full-suite"
		}
	}
	if seen&contextField == 0 {
		return nil, "the status must name the legion/full-suite context"
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil, "the status JSON object is incomplete"
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, "something follows the status JSON object"
	}
	return body, ""
}
