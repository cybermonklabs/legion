package hookkit

import "testing"

func TestParseURLMatchesBun(t *testing.T) {
	cases := []struct {
		input, base                                string
		ok                                         bool
		href, origin, host, pathname, search, hash string
	}{
		{"http://127.0.0.1:9", "", true, "http://127.0.0.1:9/", "http://127.0.0.1:9", "127.0.0.1:9", "/", "", ""},
		{"HTTP://D.Example:80/x/./y/../z", "", true, "http://d.example/x/z", "http://d.example", "d.example", "/x/z", "", ""},
		{"https://d.example:443//", "", true, "https://d.example//", "https://d.example", "d.example", "//", "", ""},
		{"http://user:long-password-1@127.0.0.1:4000", "", true, "http://user:long-password-1@127.0.0.1:4000/", "http://127.0.0.1:4000", "127.0.0.1:4000", "/", "", ""},
		{"http://us er:p@ss@h", "", true, "http://us%20er:p%40ss@h/", "http://h", "h", "/", "", ""},
		{"localhost:8766", "", true, "localhost:8766", "null", "", "8766", "", ""},
		{"nope", "", false, "", "", "", "", "", ""},
		{"https://d.example:0", "", true, "https://d.example:0/", "https://d.example:0", "d.example:0", "/", "", ""},
		{"ftp://x", "", true, "ftp://x/", "ftp://x", "x", "/", "", ""},
		{"not a url", "", false, "", "", "", "", "", ""},
		{"http://h/prefix//", "", true, "http://h/prefix//", "http://h", "h", "/prefix//", "", ""},
		{"api/v1/asks/open", "http://h/prefix//", true, "http://h/prefix//api/v1/asks/open", "http://h", "h", "/prefix//api/v1/asks/open", "", ""},
		{"api/v1/asks/open", "http://127.0.0.1:5/", true, "http://127.0.0.1:5/api/v1/asks/open", "http://127.0.0.1:5", "127.0.0.1:5", "/api/v1/asks/open", "", ""},
		{"http://0x7f.1/", "", true, "http://127.0.0.1/", "http://127.0.0.1", "127.0.0.1", "/", "", ""},
		{"http://[::1]:8080/a", "", true, "http://[::1]:8080/a", "http://[::1]:8080", "[::1]:8080", "/a", "", ""},
		{"http://[2001:db8:0:0:1:0:0:1]/", "", true, "http://[2001:db8::1:0:0:1]/", "http://[2001:db8::1:0:0:1]", "[2001:db8::1:0:0:1]", "/", "", ""},
		{"http://ex%41mple.com/", "", true, "http://example.com/", "http://example.com", "example.com", "/", "", ""},
		{"http://bücher.example/", "", true, "http://xn--bcher-kva.example/", "http://xn--bcher-kva.example", "xn--bcher-kva.example", "/", "", ""},
		{"/issues/LEGION-9#ask-9", "http://127.0.0.1:77", true, "http://127.0.0.1:77/issues/LEGION-9#ask-9", "http://127.0.0.1:77", "127.0.0.1:77", "/issues/LEGION-9", "", "#ask-9"},
		{"dispatch://LEGION-9/ask/ask-11", "http://dispatch.invalid", true, "dispatch://LEGION-9/ask/ask-11", "null", "LEGION-9", "/ask/ask-11", "", ""},
		{"/issues/LEGION-9#ask-9", "http://dispatch.invalid", true, "http://dispatch.invalid/issues/LEGION-9#ask-9", "http://dispatch.invalid", "dispatch.invalid", "/issues/LEGION-9", "", "#ask-9"},
		{"?a=b c&d", "http://h/p", true, "http://h/p?a=b%20c&d", "http://h", "h", "/p", "?a=b%20c&d", ""},
		{"http://h/a b?c d#e f", "", true, "http://h/a%20b?c%20d#e%20f", "http://h", "h", "/a%20b", "?c%20d", "#e%20f"},
		{"http://h/%7e~'^`{}", "", true, "http://h/%7e~'%5E%60%7B%7D", "http://h", "h", "/%7e~'%5E%60%7B%7D", "", ""},
		{"http:\\\\h\\a\\b", "", true, "http://h/a/b", "http://h", "h", "/a/b", "", ""},
		{"https://login.example/sso?x=1", "", true, "https://login.example/sso?x=1", "https://login.example", "login.example", "/sso", "?x=1", ""},
		{"//other/x", "http://h/p", true, "http://other/x", "http://other", "other", "/x", "", ""},
		{"http://h:65536/", "", false, "", "", "", "", "", ""},
		{"http://h:/", "", true, "http://h/", "http://h", "h", "/", "", ""},
		{"http://1.2.3.256/", "", false, "", "", "", "", "", ""},
		{"http://999999999/", "", true, "http://59.154.201.255/", "http://59.154.201.255", "59.154.201.255", "/", "", ""},
		{"http://a.b.c.d.1/", "", false, "", "", "", "", "", ""},
		{"mailto:a@b", "", true, "mailto:a@b", "null", "", "a@b", "", ""},
		{"file:///tmp/x", "", true, "file:///tmp/x", "null", "", "/tmp/x", "", ""},
		{"http://h/x?q='\"<>", "", true, "http://h/x?q=%27%22%3C%3E", "http://h", "h", "/x", "?q=%27%22%3C%3E", ""},
		{"ws://h/x?q='", "", true, "ws://h/x?q=%27", "ws://h", "h", "/x", "?q=%27", ""},
		{"http://@h/", "", true, "http://h/", "http://h", "h", "/", "", ""},
		{"http://:@h/", "", true, "http://h/", "http://h", "h", "/", "", ""},
		{"http://a:b@/", "", false, "", "", "", "", "", ""},
		{"sc://h/p", "", true, "sc://h/p", "null", "h", "/p", "", ""},
		{"http://h?x", "", true, "http://h/?x", "http://h", "h", "/", "?x", ""},
		{"http://h#y", "", true, "http://h/#y", "http://h", "h", "/", "", "#y"},
		{"  http://h/\t\n ", "", true, "http://h/", "http://h", "h", "/", "", ""},
		{"http://h/%2e%2E/x", "", true, "http://h/x", "http://h", "h", "/x", "", ""},
		{"http://xn--bcher-kva.example/", "", true, "http://xn--bcher-kva.example/", "http://xn--bcher-kva.example", "xn--bcher-kva.example", "/", "", ""},
		{"http://H_O.com/", "", true, "http://h_o.com/", "http://h_o.com", "h_o.com", "/", "", ""},
		{"http://example.com./", "", true, "http://example.com./", "http://example.com.", "example.com.", "/", "", ""},
		{"http://1.2.3.4./", "", true, "http://1.2.3.4/", "http://1.2.3.4", "1.2.3.4", "/", "", ""},
		{"http://0/", "", true, "http://0.0.0.0/", "http://0.0.0.0", "0.0.0.0", "/", "", ""},
		{"http://[::ffff:1.2.3.4]/", "", true, "http://[::ffff:102:304]/", "http://[::ffff:102:304]", "[::ffff:102:304]", "/", "", ""},
		{"http://[1:0:0:2:0:0:0:3]/", "", true, "http://[1:0:0:2::3]/", "http://[1:0:0:2::3]", "[1:0:0:2::3]", "/", "", ""},
	}
	for _, c := range cases {
		var base *URL
		if c.base != "" {
			parsed, err := ParseURL(c.base, nil)
			if err != nil {
				t.Fatalf("base %q: %v", c.base, err)
			}
			base = parsed
		}
		u, err := ParseURL(c.input, base)
		if (err == nil) != c.ok {
			t.Errorf("%q against %q: parsed %v, Bun %v", c.input, c.base, err == nil, c.ok)
			continue
		}
		if !c.ok {
			continue
		}
		got := [6]string{u.Href(), u.Origin(), u.Host(), u.Pathname(), u.Search(), u.Hash()}
		want := [6]string{c.href, c.origin, c.host, c.pathname, c.search, c.hash}
		if got != want {
			t.Errorf("%q against %q:\nGo:  %q\nBun: %q", c.input, c.base, got, want)
		}
	}
}

func TestFormEncodeMatchesURLSearchParams(t *testing.T) {
	pairs := [][2]string{{"a", "b c"}, {"sess 1/ü", "2026-12-31T00:00:00.000Z"}, {"~*-._!'()", "x+y&z=w"}}
	if got, want := FormEncode(pairs), "a=b+c&sess+1%2F%C3%BC=2026-12-31T00%3A00%3A00.000Z&%7E*-._%21%27%28%29=x%2By%26z%3Dw"; got != want {
		t.Errorf("FormEncode: %q, want %q", got, want)
	}
	parsed := ParseSearchParams("a=b+c&d=%C3%BC&&e&=f&g=%zz")
	want := [][2]string{{"a", "b c"}, {"d", "ü"}, {"e", ""}, {"", "f"}, {"g", "%zz"}}
	if len(parsed) != len(want) {
		t.Fatalf("ParseSearchParams: %q, want %q", parsed, want)
	}
	for i := range want {
		if parsed[i] != want[i] {
			t.Errorf("ParseSearchParams[%d]: %q, want %q", i, parsed[i], want[i])
		}
	}
}
