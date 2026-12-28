package buckets

import (
	"bytes"
	"context"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/infra/writerhold"
)

// The usage names every flag `envoy-infra buckets` takes, for each of its words: each flag the
// parse defines, read from the flag package's own help listing of `<word> --help`, is in the usage
// text as `--<name>`, followed by a character no flag's name holds, or by the end of the text, so
// `--to` is not found inside `--token-file`. create's listing is its four flags and no other
// (--bucket, --inbox-prefix, --nats, --replicas), and each word of the hold's lists the hold's
// flags too. recreate is asked with --hold, without which it is refused before it reads --help
// (recreateRefusal). Its controls are go test -overlay copies of buckets.go whose usage leaves out
// `--inbox-prefix`, or `--to DIR`, under which it fails naming inbox-prefix, or to.
func TestTheUsageNamesEveryFlag(t *testing.T) {
	flagLine := regexp.MustCompile(`(?m)^\s+-([a-z][a-z-]*)\b`)
	for _, word := range []string{"create", "recreate", "restore", "backup"} {
		args := []string{word, "--help"}
		if word == "recreate" {
			args = []string{word, "--hold", "h", "--help"}
		}
		var stdout, stderr bytes.Buffer
		if code := Command(context.Background(), args, &stdout, &stderr, writerhold.Deps{}); code != 0 {
			t.Fatalf("buckets %q = %d, want 0\n%s", args, code, stderr.String())
		}
		var names []string
		for _, m := range flagLine.FindAllStringSubmatch(stderr.String(), -1) {
			names = append(names, m[1])
		}
		if word == "create" {
			if want := []string{"bucket", "inbox-prefix", "nats", "replicas"}; !slices.Equal(names, want) {
				t.Fatalf("buckets create --help listed %q, want %q:\n%s", names, want, stderr.String())
			}
		} else if len(names) < 10 {
			t.Fatalf("buckets %s --help listed %d flags, want every one of them:\n%s", word, len(names), stderr.String())
		}
		for _, name := range names {
			if !regexp.MustCompile(`--` + regexp.QuoteMeta(name) + `([^a-z-]|$)`).MatchString(usage) {
				t.Errorf("buckets %s takes --%s, which the usage does not name", word, name)
			}
		}
	}
}
