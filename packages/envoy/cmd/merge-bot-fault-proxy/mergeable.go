package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// maxRewrittenBody bounds the body of a pull request read that the proxy reads whole to rewrite. A
// pull request's JSON is a few tens of kilobytes.
const maxRewrittenBody = 16 << 20

// nullMergeable answers resp, GitHub's answer to a pull request read, with "mergeable": null, the
// UNKNOWN answer, and every other byte of the body as GitHub wrote it. A gzip body is read and
// written as gzip again. The ETag and Last-Modified go, so the worker's conditional reads keep
// no validator for a body that GitHub never wrote. It answers what it changed, or "" for a
// status other than 200, whose body it leaves. On an error it leaves resp as GitHub answered it.
func nullMergeable(resp *http.Response) (string, error) {
	if resp.StatusCode != http.StatusOK {
		return "", nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRewrittenBody+1))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("read GitHub's answer: %w", err)
	}
	if len(body) > maxRewrittenBody {
		return "", fmt.Errorf("GitHub's answer passes %d bytes", maxRewrittenBody)
	}
	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	plain := body
	switch encoding {
	case "", "identity":
	case "gzip":
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return "", fmt.Errorf("read GitHub's gzip answer: %w", err)
		}
		plain, err = io.ReadAll(io.LimitReader(reader, maxRewrittenBody+1))
		if err != nil || len(plain) > maxRewrittenBody {
			return "", fmt.Errorf("read GitHub's gzip answer: %v", err)
		}
	default:
		return "", fmt.Errorf("GitHub's answer has Content-Encoding %q, which the proxy does not read", encoding)
	}
	rewritten, was, err := setMergeableNull(plain)
	if err != nil {
		return "", err
	}
	if encoding == "gzip" {
		var packed bytes.Buffer
		writer := gzip.NewWriter(&packed)
		if _, err := writer.Write(rewritten); err != nil {
			return "", err
		}
		if err := writer.Close(); err != nil {
			return "", err
		}
		rewritten = packed.Bytes()
	}
	resp.Body = io.NopCloser(bytes.NewReader(rewritten))
	resp.ContentLength = int64(len(rewritten))
	resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
	resp.Header.Del("ETag")
	resp.Header.Del("Last-Modified")
	if was == "" {
		return `added "mergeable": null, which GitHub's answer lacked, and dropped its ETag and Last-Modified`, nil
	}
	return fmt.Sprintf(`set "mergeable" from %s to null and dropped the answer's ETag and Last-Modified`, was), nil
}

// setMergeableNull is body, a JSON object, with the value of its top-level "mergeable" key
// replaced by null, and that value as it was written. Every other byte stays where it was. An
// object without the key gets it as its first member, and was is "".
func setMergeableNull(body []byte) (rewritten []byte, was string, err error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return nil, "", errors.New("GitHub's answer is no JSON object")
	}
	brace := int(decoder.InputOffset())
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, "", fmt.Errorf("read GitHub's answer: %w", err)
		}
		afterKey := int(decoder.InputOffset())
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, "", fmt.Errorf("read GitHub's answer: %w", err)
		}
		if key != "mergeable" {
			continue
		}
		end := int(decoder.InputOffset())
		start := valueStart(body, afterKey)
		if start < 0 || start > end {
			return nil, "", errors.New("read GitHub's answer: no value after \"mergeable\"")
		}
		rewritten = make([]byte, 0, len(body))
		rewritten = append(append(append(rewritten, body[:start]...), "null"...), body[end:]...)
		return rewritten, string(body[start:end]), nil
	}
	member := `"mergeable":null`
	if rest := bytes.TrimSpace(body[brace:]); !bytes.HasPrefix(rest, []byte("}")) {
		member += ","
	}
	rewritten = make([]byte, 0, len(body)+len(member))
	rewritten = append(append(append(rewritten, body[:brace]...), member...), body[brace:]...)
	return rewritten, "", nil
}

// valueStart is where the value after a key starts: past the white space and the colon that
// follow the key's closing quote at from. It answers -1 where no colon follows.
func valueStart(body []byte, from int) int {
	i := from
	for i < len(body) && isJSONSpace(body[i]) {
		i++
	}
	if i >= len(body) || body[i] != ':' {
		return -1
	}
	i++
	for i < len(body) && isJSONSpace(body[i]) {
		i++
	}
	return i
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}
