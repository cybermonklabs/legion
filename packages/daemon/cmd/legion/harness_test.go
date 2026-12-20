package main

import (
	"strings"
	"testing"
)

// `legion harness run` and `legion harness gateway` serve on exactly one of --stdio and --listen,
// a listener on a loopback address only and with a token file: any other set of flags is refused
// before the log is opened, and a good one passes on to the DSN file.
func TestHarnessServesOnStdioOrALoopbackListenerWithAToken(t *testing.T) {
	t.Parallel()
	token := writeFile(t, "token", "secret\n")
	missing := token + ".missing"
	for _, command := range []string{"run", "gateway"} {
		refused := map[string][]string{
			"neither --stdio nor --listen":   {},
			"both --stdio and --listen":      {"--stdio", "--listen", "127.0.0.1:0", "--token-file", token},
			"a listener with no token file":  {"--listen", "127.0.0.1:0"},
			"a token file on stdio":          {"--stdio", "--token-file", token},
			"a listener on every address":    {"--listen", "0.0.0.0:0", "--token-file", token},
			"a listener on every IPv6 one":   {"--listen", "[::]:0", "--token-file", token},
			"a listener on another machine":  {"--listen", "192.0.2.1:7000", "--token-file", token},
			"a listener named by a hostname": {"--listen", "localhost:7000", "--token-file", token},
		}
		for what, flags := range refused {
			code, stdout, stderr := legionRun(t, append([]string{"harness", command, "--postgres-dsn-file", missing}, flags...)...)
			if code != 1 || stdout != "" || strings.Contains(stderr, "read the DSN") {
				t.Errorf("harness %s with %s = %d, stdout %q, stderr %q; want 1, refused before the DSN is read", command, what, code, stdout, stderr)
			}
		}
		for _, flags := range [][]string{{"--stdio"}, {"--listen", "127.0.0.1:0", "--token-file", token}} {
			code, _, stderr := legionRun(t, append([]string{"harness", command, "--postgres-dsn-file", missing}, flags...)...)
			if code != 1 || !strings.Contains(stderr, "read the DSN") {
				t.Errorf("harness %s %v = %d, stderr %q; want it past the flags, failing on the missing DSN file", command, flags, code, stderr)
			}
		}
	}
}
