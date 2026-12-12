package rendering_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// stalledRegexPattern is reconnect-hooks-stalled's pattern with its date and time anchored by
// regular expressions, as the listener's other text filters anchor theirs. The rendered pattern
// anchors them with wildcards, since the listener's log group has no room for a sixth filter
// holding a regular expression, and must count exactly the lines this one counts.
const stalledRegexPattern = `[date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%, level=ERROR, w1=envoy, w2=nats, w3=reconnect, w4=hooks, w5=have, w6=not, w7=succeeded, ...]`

// listenerFilter is the pattern of the filter a WebhookListener named example-listener registers
// as example-listener-<name>.
func listenerFilter(t *testing.T, name string) string {
	t.Helper()
	for _, f := range rendering.ListenerMetricFilters("example-listener", "example/EnvoyListener") {
		if f.LogicalName == "example-listener-"+name {
			return f.Pattern
		}
	}
	t.Fatalf("aws:WebhookListener registers no %s", name)
	return ""
}

// cloudWatchFields splits line into the fields a space-delimited filter pattern reads: runs of
// characters between whitespace, where a field that starts with `"` or `[` runs to the next `"` or
// `]` and is read without them.
func cloudWatchFields(line string) []string {
	const space = " \t\r\n"
	var fields []string
	for rest := strings.TrimLeft(line, space); rest != ""; rest = strings.TrimLeft(rest, space) {
		closer := map[byte]string{'"': `"`, '[': "]"}[rest[0]]
		if end := strings.Index(rest[1:], closer); closer != "" && end >= 0 {
			fields = append(fields, rest[1:1+end])
			rest = rest[2+end:]
			continue
		}
		end := strings.IndexAny(rest, space)
		if end < 0 {
			end = len(rest)
		}
		fields = append(fields, rest[:end])
		rest = rest[end:]
	}
	return fields
}

// spaceDelimitedMatches reports whether CloudWatch Logs counts line under pattern, a
// space-delimited filter pattern of the shapes the listener's text filters take: `[f1, f2, ...]`,
// whose fields name the line's fields in order. A field with no `=` takes any field, `=x` the field
// x, `=x*` a field starting with x, `="g"` a field the glob g matches whole (`*` any run of
// characters), `=%re%` a field re matches, and `a || b` either condition; a last `...` takes any
// further fields, none included, and without it the line has exactly as many fields as the pattern.
// TestTheListenerTextFilterMatcherAgreesWithCloudWatch holds it to CloudWatch's own verdicts.
func spaceDelimitedMatches(t *testing.T, pattern, line string) bool {
	t.Helper()
	body, ok := strings.CutPrefix(pattern, "[")
	require.True(t, ok, "pattern %q is space-delimited", pattern)
	body, ok = strings.CutSuffix(body, "]")
	require.True(t, ok, "pattern %q ends with ]", pattern)
	conditions := strings.Split(body, ",")
	rest := strings.TrimSpace(conditions[len(conditions)-1]) == "..."
	if rest {
		conditions = conditions[:len(conditions)-1]
	}
	fields := cloudWatchFields(line)
	if len(fields) < len(conditions) || !rest && len(fields) != len(conditions) {
		return false
	}
	for i, condition := range conditions {
		if !fieldMatches(t, strings.TrimSpace(condition), fields[i]) {
			return false
		}
	}
	return true
}

// fieldMatches reports whether field meets condition, one field of a space-delimited pattern.
func fieldMatches(t *testing.T, condition, field string) bool {
	t.Helper()
	for alternative := range strings.SplitSeq(condition, "||") {
		_, want, named := strings.Cut(strings.TrimSpace(alternative), "=")
		want = strings.TrimSpace(want)
		var met bool
		switch {
		case !named:
			met = true
		case len(want) > 1 && strings.HasPrefix(want, "%") && strings.HasSuffix(want, "%"):
			met = regexp.MustCompile(want[1 : len(want)-1]).MatchString(field)
		case len(want) > 1 && strings.HasPrefix(want, `"`) && strings.HasSuffix(want, `"`):
			glob := strings.ReplaceAll(regexp.QuoteMeta(want[1:len(want)-1]), `\*`, ".*")
			met = regexp.MustCompile(`^` + glob + `$`).MatchString(field)
		case strings.HasSuffix(want, "*"):
			met = strings.HasPrefix(field, strings.TrimSuffix(want, "*"))
		default:
			require.NotContains(t, want, `"`, "condition %q is a shape the matcher reads", condition)
			met = field == want
		}
		if met {
			return true
		}
	}
	return false
}

// The matcher gives CloudWatch's own verdicts. Each row is a line and whether CloudWatch Logs'
// TestMetricFilter counted it under the rendered pattern and under stalledRegexPattern: the bus's
// ERROR as the listener writes it, with and without its attributes; the same words at another
// level, quoted in another message, or past a word before the date; the WARN of a stall under the
// grace; a JSON record carrying the phrase or quoting the whole line; the listener's other text
// lines; and the field splitting on tabs, leading spaces and quotes. The two patterns differ only on
// the rows marked unwritten, whose dates or times the listener's logger never writes: it writes Go's
// log.LstdFlags, a four-digit year from its clock and the time to the second.
func TestTheListenerTextFilterMatcherAgreesWithCloudWatch(t *testing.T) {
	rendered := listenerFilter(t, "reconnect-hooks-stalled-filter")
	for _, row := range []struct {
		line                       string
		rendered, regex, unwritten bool
	}{
		{line: `2026/12/12 03:04:05 ERROR envoy nats reconnect hooks have not succeeded name=example error="rewatch interest cache: nats: timeout" stall_ms=60000`, rendered: true, regex: true},
		{line: "2026/12/12 03:04:05 ERROR envoy nats reconnect hooks have not succeeded", rendered: true, regex: true},
		{line: "2026/12/12\t03:04:05\tERROR envoy nats reconnect hooks have not succeeded", rendered: true, regex: true},
		{line: "  2026/12/12 03:04:05 ERROR envoy nats reconnect hooks have not succeeded", rendered: true, regex: true},
		{line: `2026/12/12 03:04:05 ERROR "envoy" nats reconnect hooks have not succeeded`, rendered: true, regex: true},
		{line: `2026/12/12 03:04:05 WARN envoy nats reconnect hook failed; it is retried name=example error="nats: timeout" stall_ms=0`},
		{line: "2026/12/12 03:04:05 INFO envoy nats reconnect hooks have not succeeded"},
		{line: "2026/12/12 03:04:05 WARN envoy nats reconnect hooks have not succeeded"},
		{line: "2026/12/12 03:04:05 ERROR quoting envoy nats reconnect hooks have not succeeded"},
		{line: "2026/12/12 03:04:05 INFO quoted ERROR envoy nats reconnect hooks have not succeeded"},
		{line: "example 2026/12/12 03:04:05 ERROR envoy nats reconnect hooks have not succeeded"},
		{line: "2026/12/12 03:04:05 ERROR envoy nats reconnect hooks have not"},
		{line: "2026/12/12 03:04:05 ERROR envoy nats reconnect hooks have not succeededX"},
		{line: "2026/12/12 03:04:05 ERROR envoy nats reconnect hook have not succeeded"},
		{line: "2026/12/12 03:04:05 error envoy nats reconnect hooks have not succeeded"},
		{line: `2026/12/12 03:04:05 ERROR "envoy nats" reconnect hooks have not succeeded`},
		{line: `{"time":"2026-12-12T03:04:05Z","level":"ERROR","msg":"envoy nats reconnect hooks have not succeeded"}`},
		{line: `{"time":"2026-12-12T03:04:05Z","level":"INFO","msg":"2026/12/12 03:04:05 ERROR envoy nats reconnect hooks have not succeeded"}`},
		{line: `{"msg":"2026/12/12 03:04:05 ERROR envoy nats reconnect hooks have not succeeded"}`},
		{line: "ab cd ERROR envoy nats reconnect hooks have not succeeded"},
		{line: "2026/12/12 03:04:05 github publish failed: nats: no response from stream"},
		{line: "2026/12/12 03:04:05 WARN envoy nats stream subject replaced by an overlapping one dropped=a kept=b"},
		{line: "2026/12/12 03:04:05.123456 ERROR envoy nats reconnect hooks have not succeeded", rendered: true, unwritten: true},
		{line: "2// :: ERROR envoy nats reconnect hooks have not succeeded", rendered: true, unwritten: true},
		{line: "2/a/b/c 1:2:3 ERROR envoy nats reconnect hooks have not succeeded", rendered: true, unwritten: true},
		{line: "1970/01/01 00:00:00 ERROR envoy nats reconnect hooks have not succeeded", regex: true, unwritten: true},
	} {
		require.Equal(t, row.rendered, spaceDelimitedMatches(t, rendered, row.line), "the rendered pattern on %q", row.line)
		require.Equal(t, row.regex, spaceDelimitedMatches(t, stalledRegexPattern, row.line), "the regular-expression pattern on %q", row.line)
		require.Equal(t, row.unwritten, row.rendered != row.regex, "the patterns differ exactly on the unwritten rows: %q", row.line)
	}
}

// steppedNow is a clock the test moves itself, for the bus's stall (bus.WithReconnectErrClock).
type steppedNow struct {
	mu sync.Mutex
	at time.Time
}

func (c *steppedNow) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *steppedNow) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// reconnect-hooks-stalled counts the ERROR the bus writes once its reconnect hooks have failed for
// bus.RepairGrace, and no other line the bus writes: not the WARN of a failed run under the grace,
// nor the stream's dropped-subject WARN, nor its connection lines. The bus writes them as the
// listener's main client does, through the process's default logger in Go's text format (the
// client is built with no WithLogger), on a start that drops a deployed overlapping stream subject
// and then a reconnect whose hook keeps failing. On every line written, the rendered pattern and
// stalledRegexPattern agree. The controls, which neither counts, are the ERROR at INFO and at WARN,
// the phrase quoted in another message, and the listener's JSON records: one with the phrase as its
// message, and one quoting the whole ERROR line.
//
// It is in this package's tests, which link no Pulumi: the Pulumi SDK's logging package replaces
// slog's default handler when it loads, so in package aws's tests the bus's lines never reach the
// log package.
func TestTheStalledHooksFilterCountsTheBusErrorAndNoOtherLine(t *testing.T) {
	// Not parallel: it sets the log package's output, which the process's default logger writes to.
	require.Equal(t, "*slog.defaultHandler", fmt.Sprintf("%T", slog.Default().Handler()),
		"the default logger writes through the log package, as the listener's does")
	var logs logtest.Buffer
	logtest.Keep(t)
	log.SetOutput(&logs)
	log.SetFlags(log.LstdFlags)

	_, uri := testnats.Start(t)
	js, err := testnats.Connect(t, uri).JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.legion.example.>"}, Storage: natsgo.FileStorage})
	require.NoError(t, err)

	clock := &steppedNow{at: time.Now()}
	client, err := bus.ConnectOwningStream([]string{uri}, bustest.Answered(t, bus.WithName("envoy-listener example"), bus.WithReconnectErrClock(clock.Now))...)
	require.NoError(t, err)
	t.Cleanup(func() { bustest.Close(t, client) })
	failed := errors.New("rewatch interest cache: nats: timeout")
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error { return failed })
	require.NoError(t, client.Connection().ForceReconnect())
	const (
		warned   = "WARN envoy nats reconnect hook failed; it is retried"
		stalled  = "ERROR envoy nats reconnect hooks have not succeeded"
		replaced = "WARN envoy nats stream subject replaced by an overlapping one"
	)
	logtest.AwaitLogged(t, &logs, "the stream's dropped subject and the failed run under the grace at WARN", replaced, warned)
	clock.Advance(bus.RepairGrace)
	logtest.AwaitLogged(t, &logs, "the recovery's next failed run past the grace at ERROR", stalled)
	bustest.Close(t, client)

	rendered := listenerFilter(t, "reconnect-hooks-stalled-filter")
	var written, counted []string
	for line := range strings.Lines(logs.String()) {
		line = strings.TrimSuffix(line, "\n")
		require.Equal(t, spaceDelimitedMatches(t, stalledRegexPattern, line), spaceDelimitedMatches(t, rendered, line),
			"the rendered pattern and the regular-expression one agree on %q", line)
		if strings.Contains(line, stalled) {
			written = append(written, line)
		}
		if spaceDelimitedMatches(t, rendered, line) {
			counted = append(counted, line)
		}
	}
	require.NotEmpty(t, written, "the bus wrote the stall's ERROR:\n%s", logs.String())
	require.Equal(t, written, counted, "the filter counts the stall's ERROR and no other line of:\n%s", logs.String())
	dropped, _, _ := strings.Cut(logs.Lines(replaced), "\n")
	require.True(t, spaceDelimitedMatches(t, listenerFilter(t, "stream-subject-dropped-filter"), dropped),
		"control: the matcher reads the listener's regular-expression filters, which count the stream's WARN %q", dropped)

	line := written[0]
	var records logtest.Buffer
	listener := logging.NewWithWriter("example-machine", &records)
	listener.Error("envoy nats reconnect hooks have not succeeded")
	listener.Info(line)
	controls := append([]string{
		strings.Replace(line, " ERROR ", " INFO ", 1),
		strings.Replace(line, " ERROR ", " WARN ", 1),
		strings.Replace(line, " ERROR envoy ", " ERROR quoting envoy ", 1),
	}, strings.Split(strings.TrimSpace(records.String()), "\n")...)
	require.Len(t, controls, 5)
	for _, control := range controls {
		require.NotEqual(t, line, control)
		require.False(t, spaceDelimitedMatches(t, rendered, control), "control %q", control)
		require.False(t, spaceDelimitedMatches(t, stalledRegexPattern, control), "control %q", control)
	}
}
