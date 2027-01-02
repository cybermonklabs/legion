package hookkit

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchEncodingMatchesBun(t *testing.T) {
	for value, want := range map[string]string{
		"gzip": "gzip", "GZIP": "gzip", " gzip ": "gzip", "gzip\t": "gzip", "x-gzip": "gzip", "gzip,": "gzip", ",gzip": "gzip",
		"gzip,,": "gzip", "gzip, identity": "gzip", "identity, gzip": "gzip", "GZip , Identity": "gzip", "Br": "br",
		"br, identity": "br", "identity,br": "br", "zstd, identity": "zstd", "deflate": "deflate",
		"gzip;q=1": "", "gzip, br": "", "br, gzip": "", "gzip, gzip": "", "deflate, gzip": "", "foo, gzip": "", "gzip, foo": "",
		"identity": "", "identity, identity": "", "x-deflate": "", "x-br": "", "compress": "", "gzip identity": "", "gzip;q=1, br": "",
	} {
		if got := fetchEncoding([]string{value}); got != want {
			t.Errorf("fetchEncoding(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestFetchHeaderValueMatchesBun(t *testing.T) {
	for value, want := range map[string]string{
		"abc-\u00e9-synthetic": "abc-\xe9-synthetic",
		"a\u00ffb":             "a\xffb",
		" a b ":                "a b",
		"a\tb":                 "a\tb",
		"a\x7fb":               "a\x7fb",
	} {
		got, ok := fetchHeaderValue(value)
		if !ok || got != want {
			t.Errorf("fetchHeaderValue(%q) = %q, %v, want %q", value, got, ok, want)
		}
	}
	for _, value := range []string{"abc-\u2603-synthetic", "a\x00b", "a\rb", "a\nb"} {
		if _, ok := fetchHeaderValue(value); ok {
			t.Errorf("fetchHeaderValue(%q) is sent; Bun's fetch refuses it", value)
		}
	}
}

func TestFetchTransportSendsBunHeadersAndDecodes(t *testing.T) {
	var seen http.Header
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write([]byte(`{"a":1}`))
	_ = writer.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(append(zipped.Bytes(), zipped.Bytes()...))
	}))
	defer server.Close()
	client := &http.Client{Transport: FetchTransport{}}
	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if string(body) != `{"a":1}{"a":1}` {
		t.Errorf("body %q", body)
	}
	for name, want := range map[string]string{"Accept": "*/*", "User-Agent": "Bun/1.4.4", "Accept-Encoding": "gzip, deflate, br, zstd"} {
		if got := seen.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	request, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	request.Header.Set("Authorization", "Bearer abc-\u2603-synthetic")
	if _, err := client.Do(request); err == nil || !strings.Contains(err.Error(), "Header 'Authorization' has invalid value") {
		t.Errorf("a header above U+00FF gave %v", err)
	}
}
