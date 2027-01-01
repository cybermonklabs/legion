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

const maxRewrittenBody = 16 << 20

var errNotOK = errors.New("GitHub did not answer 200")

func nullMergeable(resp *http.Response) (string, error) {
	if resp.StatusCode != http.StatusOK {
		return "", errNotOK
	}
	original := resp.Body
	body, err := io.ReadAll(io.LimitReader(original, maxRewrittenBody+1))
	if err != nil {
		_ = original.Close()
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), failingReader{err}))
		return "", fmt.Errorf("read GitHub's answer: %w", err)
	}
	if len(body) > maxRewrittenBody {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), original), original}
		return "", fmt.Errorf("GitHub's answer passes %d bytes", maxRewrittenBody)
	}
	_ = original.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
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
		if err != nil {
			return "", fmt.Errorf("read GitHub's gzip answer: %w", err)
		}
		if len(plain) > maxRewrittenBody {
			return "", fmt.Errorf("GitHub's gzip answer unpacks past %d bytes", maxRewrittenBody)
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

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func setMergeableNull(body []byte) (rewritten []byte, was string, err error) {
	if !json.Valid(body) {
		return nil, "", errors.New("GitHub's answer is no valid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return nil, "", errors.New("GitHub's answer is no JSON object")
	}
	brace := int(decoder.InputOffset())
	start, end := -1, -1
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, "", fmt.Errorf("read GitHub's answer: %w", err)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, "", fmt.Errorf("read GitHub's answer: %w", err)
		}
		if key != "mergeable" {
			continue
		}
		if start >= 0 {
			return nil, "", errors.New("GitHub's answer has \"mergeable\" more than once")
		}
		end = int(decoder.InputOffset())
		start = end - len(value)
		if start < 0 || !bytes.Equal(body[start:end], value) {
			return nil, "", errors.New("read GitHub's answer: the value of \"mergeable\" is not where the decoder read it")
		}
		was = string(value)
	}
	if start >= 0 {
		rewritten = make([]byte, 0, len(body))
		rewritten = append(append(append(rewritten, body[:start]...), "null"...), body[end:]...)
		return rewritten, was, nil
	}
	member := `"mergeable":null`
	if rest := bytes.TrimSpace(body[brace:]); !bytes.HasPrefix(rest, []byte("}")) {
		member += ","
	}
	rewritten = make([]byte, 0, len(body)+len(member))
	rewritten = append(append(append(rewritten, body[:brace]...), member...), body[brace:]...)
	return rewritten, "", nil
}
