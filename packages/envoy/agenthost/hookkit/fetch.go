package hookkit

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// FetchUserAgent is the User-Agent Bun's fetch sends when the caller sets none.
const FetchUserAgent = "Bun/1.4.4"

const fetchAcceptEncoding = "gzip, deflate, br, zstd"

// FetchHeaderError is the TypeError Bun's fetch throws, before it sends anything, for a header value
// that is not a byte string: one with NUL, CR or LF inside it, or a character above U+00FF.
type FetchHeaderError struct{ Header string }

func (e *FetchHeaderError) Error() string { return "Header '" + e.Header + "' has invalid value" }

// FetchDecodeError is the TypeError Bun's fetch gives when a body in a Content-Encoding it decodes does
// not decode; Code is Bun's error code, such as ZlibError.
type FetchDecodeError struct {
	Code string
	URL  string
}

func (e *FetchDecodeError) Error() string {
	return e.Code + " fetching \"" + e.URL + "\". For more information, pass `verbose: true` in the second argument to fetch()"
}

// FetchTransport sends and reads as Bun's fetch does. It refuses a header value fetch refuses, sends
// each value as Latin-1 bytes, adds the Accept, User-Agent and Accept-Encoding headers fetch adds
// when the request has none, and decodes a body in the one gzip, deflate (zlib or raw), br or zstd
// Content-Encoding a response names, with identity ignored. A body that does not decode makes it write
// "Decompression error: <code>" to Stderr (os.Stderr when nil), as Bun does. Base is
// http.DefaultTransport when nil.
type FetchTransport struct {
	Base   http.RoundTripper
	Stderr io.Writer
}

// RoundTrip sends request as Bun's fetch does.
func (t FetchTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	header := make(http.Header, len(request.Header)+3)
	for name, values := range request.Header {
		for _, value := range values {
			sent, ok := fetchHeaderValue(value)
			if !ok {
				return nil, &FetchHeaderError{Header: name}
			}
			header[name] = append(header[name], sent)
		}
	}
	for name, value := range map[string]string{"Accept": "*/*", "User-Agent": FetchUserAgent, "Accept-Encoding": fetchAcceptEncoding} {
		if _, ok := header[name]; !ok {
			header.Set(name, value)
		}
	}
	out := request.Clone(request.Context())
	out.Header = header
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	response, err := base.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	if encoding := fetchEncoding(response.Header.Values("Content-Encoding")); encoding != "" {
		stderr := t.Stderr
		if stderr == nil {
			stderr = os.Stderr
		}
		response.Body = &fetchDecoder{raw: response.Body, encoding: encoding, url: request.URL.String(), stderr: stderr}
		response.ContentLength = -1
	}
	return response, nil
}

func fetchHeaderValue(value string) (string, bool) {
	value = strings.Trim(value, "\t\n\r ")
	out := make([]byte, 0, len(value))
	for _, r := range value {
		if r == 0 || r == '\r' || r == '\n' || r > 0xff {
			return "", false
		}
		out = append(out, byte(r))
	}
	return string(out), true
}

func fetchEncoding(values []string) string {
	found := ""
	for _, token := range strings.Split(strings.Join(values, ","), ",") {
		token = strings.ToLower(strings.Trim(token, " \t"))
		switch token {
		case "", "identity":
			continue
		case "x-gzip":
			token = "gzip"
		case "gzip", "deflate", "br", "zstd":
		default:
			return ""
		}
		if found != "" {
			return ""
		}
		found = token
	}
	return found
}

type fetchDecoder struct {
	raw      io.ReadCloser
	encoding string
	url      string
	stderr   io.Writer
	decoded  *bytes.Reader
}

func (d *fetchDecoder) Read(p []byte) (int, error) {
	if d.decoded == nil {
		raw, err := io.ReadAll(d.raw)
		if err != nil {
			return 0, err
		}
		body, err := fetchDecode(d.encoding, raw)
		if err != nil {
			_, _ = io.WriteString(d.stderr, "Decompression error: "+err.Error()+"\n")
			return 0, &FetchDecodeError{Code: err.Error(), URL: d.url}
		}
		d.decoded = bytes.NewReader(body)
	}
	return d.decoded.Read(p)
}

func (d *fetchDecoder) Close() error { return d.raw.Close() }

type fetchCodeError string

func (e fetchCodeError) Error() string { return string(e) }

func fetchDecode(encoding string, raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	switch encoding {
	case "gzip":
		return fetchGunzip(raw)
	case "deflate":
		var reader io.Reader
		if raw[0]&0x0f == 8 && len(raw) > 1 && (uint16(raw[0])<<8|uint16(raw[1]))%31 == 0 {
			z, err := zlib.NewReader(bytes.NewReader(raw))
			if err != nil {
				return nil, fetchCodeError("ZlibError")
			}
			reader = z
		} else {
			reader = flate.NewReader(bytes.NewReader(raw))
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			return nil, fetchCodeError("ZlibError")
		}
		return body, nil
	case "br":
		body, err := io.ReadAll(brotli.NewReader(bytes.NewReader(raw)))
		if err != nil {
			return nil, fetchCodeError("BrotliDecompressionError")
		}
		return body, nil
	default:
		decoder, err := zstd.NewReader(nil)
		if err != nil {
			return nil, fetchCodeError("ZstdDecompressionError")
		}
		defer decoder.Close()
		body, err := decoder.DecodeAll(raw, nil)
		if err != nil {
			return nil, fetchCodeError("ZstdDecompressionError")
		}
		return body, nil
	}
}

func fetchGunzip(raw []byte) ([]byte, error) {
	source := bytes.NewReader(raw)
	var out []byte
	for {
		reader, err := gzip.NewReader(source)
		if err != nil {
			return nil, fetchCodeError("ZlibError")
		}
		reader.Multistream(false)
		member, err := io.ReadAll(reader)
		if err != nil {
			return nil, fetchCodeError("ZlibError")
		}
		out = append(out, member...)
		rest := raw[len(raw)-source.Len():]
		if len(rest) < 2 || rest[0] != 0x1f || rest[1] != 0x8b {
			return out, nil
		}
	}
}
