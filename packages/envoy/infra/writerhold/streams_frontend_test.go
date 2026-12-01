package writerhold

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
)

// `envoy-infra streams update|census` parse their flags as `envoy-infra hold` and `buckets` do
// (flagerr.Parse): a flag value that holds an nkey seed is refused naming the flag, never the
// value (infra/AGENTS.md: a seed is refused where it enters), and every line the words write names
// the command that wrote it, `envoy-infra streams <word>`. The control is the words as they stood:
// a seed in --reason passed the parse and reached the hold's records, and a failure printed
// `envoy-infra hold streams <word>`, the name of no command.
func TestTheStreamsWordsRefuseASeedAndNameThemselves(t *testing.T) {
	seed, _ := testnats.User(t)
	unreachable := Deps{
		Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			return nil, errors.New("no broker here")
		},
		Operator: func(context.Context, HubFlags) (*Operator, error) { return nil, errors.New("no hub here") },
	}
	run := func(args ...string) (int, string) {
		full := append(append([]string{}, args...), commonArgs...)
		full = append(full, "--nats", "nats://127.0.0.1:1", "--minters-job", "minters-run", "--probe-token-file", "/dev/null", "--replicas", "3")
		var stdout, stderr bytes.Buffer
		code := StreamsCommandOn(context.Background(), full, &stdout, &stderr, unreachable)
		return code, stderr.String()
	}

	for _, word := range []string{"update", "census"} {
		code, stderr := run(word, "--family", "session", "--reason", "for "+seed)
		require.Equal(t, 2, code, "streams %s with a seed in --reason", word)
		require.Contains(t, stderr, "envoy-infra streams "+word+": --reason: an nkey seed, which is never an argument (not echoed)")
		require.NotContains(t, stderr, seed)

		code, stderr = run(word, "--family", "session", "--reason", "a reason")
		require.Equal(t, 1, code, "streams %s with no broker", word)
		require.True(t, strings.HasPrefix(stderr, "envoy-infra streams "+word+": "), "the failure names %q", stderr)
		require.Contains(t, stderr, "no broker here")
	}
}

// Every command that takes the hold's flags refuses a --nats URL it cannot read before it opens
// anything, with a fixed line under its own name that prints no part of the URL (RefusedNATSURL):
// a hold word and a streams word, each on two of the rows of buckets'
// TestAConnectToAURLThatDoesNotParsePrintsNoPartOfIt (#4296's lines), exit 1, and neither opens the
// broker's hold routes or the hub. It fails when a word reaches its hold, or prints the URL's user,
// password or host, before refusing such a URL.
func TestTheHoldAndStreamsWordsRefuseANATSURLTheyCannotReadBeforeAnyDial(t *testing.T) {
	at := string(rune(64))
	user, head, tail := "user+"+rand.Text(), "head+"+rand.Text(), "tail+"+rand.Text()
	const unreadable = ": connect: the --nats URL does not parse as user info and a server, so no part of it is printed: percent-encode every character of its user and its password but letters, digits and `-._~` (`/`, `?`, `#`, `@` and `:` among them)\n"
	const padded = ": connect: the --nats URL starts or ends with white space (a space, a tab or a line break), so it is not dialed and no part of it is printed: give it with none\n"
	unopened := Deps{
		Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			t.Error("the run opened the broker's hold routes")
			return nil, errors.New("no broker here")
		},
		Operator: func(context.Context, HubFlags) (*Operator, error) {
			t.Error("the run opened the hub")
			return nil, errors.New("no hub here")
		},
	}
	for _, c := range []struct {
		name, url, want string
		secrets         []string
	}{
		{"a password holding a slash, which does not parse", "nats://" + user + ":" + head + "/" + tail + at + "db.example:4222", unreadable, []string{user, head, tail}},
		{"a space before the URL, which nats.go does not trim", " nats://" + user + ":" + tail + at + "db.example:4222", padded, []string{user, tail}},
	} {
		for _, word := range []struct {
			program string
			run     func(context.Context, []string, io.Writer, io.Writer, Deps) int
			args    []string
		}{
			{"envoy-infra hold set", CommandOn, append([]string{actionSet, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "a reason",
				"--minters-job", "minters-run", "--probe-token-file", "/dev/null"}, brokerArgs(selected(brokerClusterA, oldBroker))...)},
			{"envoy-infra streams update", StreamsCommandOn, []string{"update", "--family", "session", "--reason", "a reason",
				"--minters-job", "minters-run", "--probe-token-file", "/dev/null", "--replicas", "3"}},
		} {
			args := append(append(append([]string{}, word.args...), commonArgs...), "--nats", c.url)
			var stdout, stderr bytes.Buffer
			code := word.run(context.Background(), args, &stdout, &stderr, unopened)
			if code != 1 || !strings.Contains(stderr.String(), word.program+c.want) {
				t.Errorf("%s, %s = %d, want 1 and %q\n%s%s", c.name, word.program, code, word.program+c.want, stdout.String(), stderr.String())
			}
			for _, part := range append(c.secrets, "db.example") {
				if strings.Contains(stdout.String()+stderr.String(), part) {
					tag, _, _ := strings.Cut(part, "+")
					t.Errorf("%s, %s printed the URL's %s:\n%s%s", c.name, word.program, tag, stdout.String(), stderr.String())
				}
			}
		}
	}
}
