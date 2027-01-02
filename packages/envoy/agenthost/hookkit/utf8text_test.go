package hookkit

import "testing"

func TestDecodeUTF8ReplacesMaximalSubparts(t *testing.T) {
	cases := map[string]string{
		"\xe2\x82A":          "\ufffdA",
		"\xf0\x80\x80A":      "\ufffd\ufffd\ufffdA",
		"\xed\xa0\x80":       "\ufffd\ufffd\ufffd",
		"\xf4\x90\x80\x80":   "\ufffd\ufffd\ufffd\ufffd",
		"\xc0\xaf":           "\ufffd\ufffd",
		"\xf1\x80\x80":       "\ufffd",
		"\xef\xbb\xbf{}":     "\ufeff{}",
		"a\xff\xfeb":         "a\ufffd\ufffdb",
		"\xe0\xa0":           "\ufffd",
		"plain \u00e9 text":  "plain \u00e9 text",
		"\xef\xbf\xbd valid": "\ufffd valid",
	}
	for raw, want := range cases {
		if got := DecodeUTF8([]byte(raw)); got != want {
			t.Errorf("DecodeUTF8(%q) = %q, want %q", raw, got, want)
		}
	}
}
