package census

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/strictjson"
)

type encodedReading struct {
	Encoding string `json:"encoding"`
	Data     string `json:"data"`
}
type envelope struct {
	SchemaVersion int             `json:"schemaVersion"`
	RunID         string          `json:"runId"`
	Attempt       string          `json:"attempt"`
	Commit        string          `json:"commit"`
	Reading       *encodedReading `json:"reading"`
	Reason        *Reason         `json:"reason"`
}

func EncodeEnvelope(provenance Provenance, result Result) (string, error) {
	if err := result.Validate(); err != nil {
		return "", err
	}
	value := envelope{SchemaVersion: 1, RunID: provenance.RunID, Attempt: provenance.Attempt, Commit: provenance.Commit, Reason: result.NoReading}
	if result.Reading != nil {
		raw, err := json.Marshal(result.Reading)
		if err != nil {
			return "", errors.New("cannot encode census reading")
		}
		if len(raw) > maxExpandedBytes {
			return encodeOversize(provenance)
		}
		var buffer bytes.Buffer
		writer := gzip.NewWriter(&buffer)
		if _, err := writer.Write(raw); err != nil {
			return "", errors.New("cannot compress census reading")
		}
		if err := writer.Close(); err != nil {
			return "", errors.New("cannot finish census compression")
		}
		value.Reading = &encodedReading{Encoding: "gzip+base64", Data: base64.StdEncoding.EncodeToString(buffer.Bytes())}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return "", errors.New("cannot encode census envelope")
	}
	encoded := asciiJSON(raw)
	if len(encoded)+1 > maxEnvelopeBytes {
		return encodeOversize(provenance)
	}
	return string(append(encoded, '\n')), nil
}
func encodeOversize(provenance Provenance) (string, error) {
	value := envelope{SchemaVersion: 1, RunID: provenance.RunID, Attempt: provenance.Attempt, Commit: provenance.Commit, Reason: &Reason{Code: ReasonCensusOutput, Message: "census envelope exceeds the bounded output size"}}
	raw, _ := json.Marshal(value)
	raw = asciiJSON(raw)
	if len(raw)+1 > maxEnvelopeBytes {
		value.RunID = ""
		value.Attempt = ""
		value.Commit = ""
		raw, _ = json.Marshal(value)
	}
	return string(append(raw, '\n')), nil
}
func asciiJSON(raw []byte) []byte {
	var result bytes.Buffer
	for len(raw) > 0 {
		r, n := utf8.DecodeRune(raw)
		raw = raw[n:]
		if r < 128 {
			result.WriteByte(byte(r))
			continue
		}
		if r <= 0xffff {
			fmt.Fprintf(&result, "\\u%04x", r)
		} else {
			a, b := utf16.EncodeRune(r)
			fmt.Fprintf(&result, "\\u%04x\\u%04x", a, b)
		}
	}
	return result.Bytes()
}
func DecodeEnvelope(output string) (Provenance, Result, error) {
	var value envelope
	var provenance Provenance
	fail := func() (Provenance, Result, error) { return provenance, Result{}, errors.New("invalid census envelope") }
	if len(output) == 0 || len(output) > maxEnvelopeBytes {
		return fail()
	}
	for _, b := range []byte(output) {
		if b >= 128 {
			return fail()
		}
	}
	raw := []byte(output)
	if err := strictjson.Decode(raw, &value, []string{"schemaVersion", "runId", "attempt", "commit", "reading", "reason"}, "reading", "reason"); err != nil {
		return fail()
	}
	provenance = Provenance{RunID: value.RunID, Attempt: value.Attempt, Commit: value.Commit}
	if value.SchemaVersion != 1 || (value.Reading == nil) == (value.Reason == nil) {
		return fail()
	}
	var object map[string]json.RawMessage
	_ = json.Unmarshal(raw, &object)
	if value.Reason != nil {
		if _, err := strictjson.Fields(object["reason"], []string{"code", "message"}); err != nil {
			return fail()
		}
		result := Result{NoReading: value.Reason}
		if result.Validate() != nil {
			return fail()
		}
		return provenance, result, nil
	}
	if _, err := strictjson.Fields(object["reading"], []string{"encoding", "data"}); err != nil {
		return fail()
	}
	if value.Reading.Encoding != "gzip+base64" {
		return fail()
	}
	expanded, err := expand(value.Reading.Data)
	if err != nil {
		return fail()
	}
	reading, err := decodeReading(expanded)
	if err != nil {
		return fail()
	}
	return provenance, Success(reading), nil
}
func expand(data string) ([]byte, error) {
	compressed, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil {
		return nil, errors.New("invalid base64")
	}
	source := bytes.NewReader(compressed)
	reader, err := gzip.NewReader(source)
	if err != nil {
		return nil, errors.New("invalid gzip")
	}
	reader.Multistream(false)
	raw, err := io.ReadAll(io.LimitReader(reader, maxExpandedBytes+1))
	closeErr := reader.Close()
	if err != nil || closeErr != nil || len(raw) > maxExpandedBytes || source.Len() != 0 {
		return nil, errors.New("invalid or oversized compressed census")
	}
	return raw, nil
}
