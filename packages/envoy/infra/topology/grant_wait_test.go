//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// grantFile is the topology kind's file in calloutd's -service-grants directory. calloutd reads it
// at each decision, so each connection the command makes takes the grant the file holds then.
type grantFile string

// startGrantHub starts an empty hub whose calloutd answers the topology service with grant until
// the test writes another.
func startGrantHub(t *testing.T, binary string, grant natsgrant.Permissions) (*commandHub, grantFile) {
	t.Helper()
	dir := t.TempDir()
	file := grantFile(filepath.Join(dir, "topology.json"))
	require.NoError(t, file.write(grant))
	return startHub(t, binary, false, dir), file
}

// write replaces the file with grant through a file of its own renamed over it, so no decision
// reads a file half written.
func (f grantFile) write(grant natsgrant.Permissions) error {
	raw, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	written := string(f) + ".written"
	if err := os.WriteFile(written, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(written, string(f))
}

// lacking is grant less every subject that names stream as one of its tokens.
func lacking(grant natsgrant.Permissions, stream string) natsgrant.Permissions {
	names := func(subject string) bool { return slices.Contains(strings.Split(subject, "."), stream) }
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), names)
	grant.Subscribe = slices.DeleteFunc(slices.Clone(grant.Subscribe), names)
	return grant
}

// grantLog is the command's stderr. It hands what each refused line names, as the command writes
// the line, to on.
type grantLog struct {
	buffer bytes.Buffer
	on     func(refused string)
}

func (l *grantLog) Write(p []byte) (int, error) {
	if _, refused, ok := strings.Cut(string(p), " refused: "); ok && l.on != nil {
		l.on(strings.TrimSuffix(refused, "\n"))
	}
	return l.buffer.Write(p)
}

// refusedLine is one refused line of the command's stderr: when it came, on the command's clock
// from its start, and the subject the grant refused, empty for the server's authorization refusal
// at connect.
type refusedLine struct {
	after   time.Duration
	subject string
}

// grantRun is what one apply wrote, each wait it took and how long it took, on its clock.
type grantRun struct {
	stdout, stderr string
	refused        []refusedLine
	waits          []time.Duration
	elapsed        time.Duration
}

// applyWithin runs apply with args and --admit-wait admitWait on a fake clock that each wait
// advances, handing each refused line to on and the number of each wait to onWait as it starts,
// and requires its exit code to be want.
func applyWithin(t *testing.T, args []string, admitWait time.Duration, want int, on func(refused string), onWait func(int)) grantRun {
	t.Helper()
	start := time.Unix(0, 0).UTC()
	fake := &admissionClock{Fake: clocktest.New(start)}
	if onWait != nil {
		fake.onWait = func(_ context.Context, attempt int) { onWait(attempt) }
	}
	stderr := &grantLog{on: on}
	var stdout bytes.Buffer
	args = append(slices.Clone(args), "--admit-wait", admitWait.String())
	code := command.CommandWithClock(testwait.Context(t), args, &stdout, stderr, func(string) string { return "" }, fake)
	r := grantRun{stdout: stdout.String(), stderr: stderr.buffer.String(), waits: fake.waits, elapsed: fake.Now().Sub(start)}
	t.Logf("apply exited %d after %s; stdout:\n%s\nstderr:\n%s", code, r.elapsed, r.stdout, r.stderr)
	require.Equal(t, want, code, r.stderr)
	require.NotContains(t, r.stdout+r.stderr, listedToken)
	require.NotContains(t, r.stdout+r.stderr, unlistedToken)
	for _, line := range lines(r.stderr) {
		stamp, refused, ok := strings.Cut(line, " refused: ")
		if !ok {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		require.NoError(t, err, "each refusal must have its time: %s", line)
		if refused == serverAuthorizationRefusal {
			refused = ""
		}
		r.refused = append(r.refused, refusedLine{after: at.Sub(start), subject: refused})
	}
	return r
}

// grantCase is what a grant-wait test runs against: the table's last row, the topology identity's
// full grant, and that grant less the last row's calls, as the auth service answers the identity
// before broker/'s apply gives it a new row.
type grantCase struct {
	last        string
	full, short natsgrant.Permissions
}

// grantRetry is the wait apply takes after each refusal, at connect or of a grant.
const grantRetry = 10 * time.Second

func newGrantCase(t *testing.T) grantCase {
	t.Helper()
	declared := topology.Declared()
	c := grantCase{last: declared[len(declared)-1].Name(), full: natsgrant.Topology()}
	c.short = lacking(c.full, c.last)
	require.Less(t, len(c.short.Publish), len(c.full.Publish), "the grant names no call of the row %s", c.last)
	return c
}

func (c grantCase) namesRow(subject string) bool {
	return slices.Contains(strings.Split(subject, "."), c.last)
}

// widen writes the full grant into file at the first refused subject of the row.
func (c grantCase) widen(t *testing.T, file grantFile) (func(string), *bool) {
	widened := false
	return func(refused string) {
		if widened || !c.namesRow(refused) {
			return
		}
		widened = true
		if err := file.write(c.full); err != nil {
			t.Errorf("widen the grant: %v", err)
		}
	}, &widened
}

// subjectOf is the subject of the run's refused line i, which must name the row.
func (c grantCase) subjectOf(t *testing.T, r grantRun, i int) string {
	t.Helper()
	require.Greater(t, len(r.refused), i, "refused lines: %+v", r.refused)
	require.True(t, c.namesRow(r.refused[i].subject), "refusal %d names no subject of %s: %+v", i, c.last, r.refused)
	return r.refused[i].subject
}

// admittedAtThirdTry makes args name a token file the auth service refuses until the command's
// second wait between refusals, so the command is admitted at its third connect, at 20 s.
func admittedAtThirdTry(t *testing.T, h *commandHub) ([]string, func(int)) {
	dir := t.TempDir()
	path := writeFile(t, dir, "token", unlistedToken)
	return []string{"apply", "--servers", h.url, "--token-file", path}, func(attempt int) {
		if attempt == 2 {
			writeFile(t, dir, "token", listedToken)
		}
	}
}

// A grant that lacks a row's calls is waited for within --admit-wait: apply logs the refused
// subject with its time, waits 10 s, connects again, which takes the auth service's grant at that
// moment, and applies again, and prints each change once.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyWaitsForALateGrant(t *testing.T) {
	c := newGrantCase(t)
	h, file := startGrantHub(t, calloutBinary(t), c.short)
	on, widened := c.widen(t, file)
	r := applyWithin(t, h.args("apply"), time.Minute, 0, on, nil)
	require.True(t, *widened, "no refused line named a subject of %s", c.last)
	require.Equal(t, madeLines(), lines(r.stdout))
	subject := c.subjectOf(t, r, 0)
	require.Equal(t, []refusedLine{{0, subject}}, r.refused)
	require.Equal(t, []time.Duration{grantRetry}, r.waits)
	require.Equal(t, grantRetry, r.elapsed)
}

// A grant that never comes ends apply in exit 1 at --admit-wait, naming the last refused subject,
// with the changes its attempts made, each once.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyEndsItsGrantWaitAtTheBound(t *testing.T) {
	c := newGrantCase(t)
	h, _ := startGrantHub(t, calloutBinary(t), c.short)
	r := applyWithin(t, h.args("apply"), 25*time.Second, 1, nil, nil)
	require.Len(t, r.refused, 3, "one connect at 0, 10 s and 20 s")
	for i, after := range []time.Duration{0, grantRetry, 2 * grantRetry} {
		c.subjectOf(t, r, i)
		require.Equal(t, after, r.refused[i].after, "refusal %d", i)
	}
	require.Equal(t, []time.Duration{grantRetry, grantRetry, 5 * time.Second}, r.waits)
	require.Equal(t, 25*time.Second, r.elapsed)
	require.Contains(t, r.stderr, "grant wait of 25s ended; last refused subject: "+r.refused[2].subject)
	made := slices.DeleteFunc(madeLines(), func(line string) bool { return strings.HasSuffix(line, " "+c.last) })
	require.Equal(t, made, lines(r.stdout), "each change the attempts made, once")
}

// A refused reply subscription is waited for as a refused request is.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyWaitsForAGrantOfItsReplySubscription(t *testing.T) {
	c := newGrantCase(t)
	// calloutd's guard refuses an empty Subscribe at connect (natsgrant.OpenDirection), so the grant
	// names another reply root: the connect is admitted and the reply subscription refused.
	elsewhere := c.full
	elsewhere.Subscribe = []string{natsgrant.ReplyRoot + "._other.>"}
	h, file := startGrantHub(t, calloutBinary(t), elsewhere)
	inbox := natsgrant.TopologyInbox + "."
	restored := false
	r := applyWithin(t, h.args("apply"), time.Minute, 0, func(refused string) {
		if restored || !strings.HasPrefix(refused, inbox) {
			return
		}
		restored = true
		if err := file.write(c.full); err != nil {
			t.Errorf("restore the grant: %v", err)
		}
	}, nil)
	require.True(t, restored, "no refused line named the reply subscription under %s", inbox)
	require.Equal(t, madeLines(), lines(r.stdout))
	require.Len(t, r.refused, 1)
	require.Equal(t, []time.Duration{grantRetry}, r.waits)
	require.Equal(t, grantRetry, r.elapsed)
}

// An admission wait and a grant wait end at one bound counted from the command's start, not from
// admission.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyAdmissionAndGrantWaitsShareOneBound(t *testing.T) {
	c := newGrantCase(t)
	h, _ := startGrantHub(t, calloutBinary(t), c.short)
	args, onWait := admittedAtThirdTry(t, h)
	r := applyWithin(t, args, 30*time.Second, 1, nil, onWait)
	require.Len(t, r.refused, 3, "two admission refusals, then one refused subject: %+v", r.refused)
	require.Equal(t, refusedLine{0, ""}, r.refused[0])
	require.Equal(t, refusedLine{grantRetry, ""}, r.refused[1])
	subject := c.subjectOf(t, r, 2)
	require.Equal(t, 2*grantRetry, r.refused[2].after)
	require.Equal(t, []time.Duration{grantRetry, grantRetry, grantRetry}, r.waits)
	require.Equal(t, 30*time.Second, r.elapsed, "a bound counted from admission would end at 50 s")
	require.Contains(t, r.stderr, "grant wait of 30s ended; last refused subject: "+subject)
}

// A grant that comes after an admission wait and a refusal of the grant ends apply in exit 0.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyWaitsForAGrantAfterAnAdmissionWait(t *testing.T) {
	c := newGrantCase(t)
	h, file := startGrantHub(t, calloutBinary(t), c.short)
	args, onWait := admittedAtThirdTry(t, h)
	on, widened := c.widen(t, file)
	r := applyWithin(t, args, time.Minute, 0, on, onWait)
	require.True(t, *widened, "no refused line named a subject of %s", c.last)
	require.Equal(t, madeLines(), lines(r.stdout))
	require.Len(t, r.refused, 3, "two admission refusals, then one refused subject: %+v", r.refused)
	c.subjectOf(t, r, 2)
	require.Equal(t, 2*grantRetry, r.refused[2].after)
	require.Equal(t, []time.Duration{grantRetry, grantRetry, grantRetry}, r.waits)
	require.Equal(t, 3*grantRetry, r.elapsed)
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyKeepsItsLastGrantRefusalWhenAdmissionEnds(t *testing.T) {
	c := newGrantCase(t)
	h, _ := startGrantHub(t, calloutBinary(t), c.short)
	dir := t.TempDir()
	path := writeFile(t, dir, "token", listedToken)
	args := []string{"apply", "--servers", h.url, "--token-file", path}
	refusedGrant := false
	r := applyWithin(t, args, 25*time.Second, 1, func(refused string) {
		if refusedGrant || !c.namesRow(refused) {
			return
		}
		refusedGrant = true
		writeFile(t, dir, "token", unlistedToken)
	}, nil)
	require.True(t, refusedGrant, "no refused line named a subject of %s", c.last)
	subject := c.subjectOf(t, r, 0)
	require.Equal(t, []refusedLine{{0, subject}, {grantRetry, ""}, {2 * grantRetry, ""}}, r.refused)
	require.Equal(t, []time.Duration{grantRetry, grantRetry, 5 * time.Second}, r.waits)
	require.Equal(t, 25*time.Second, r.elapsed)
	require.Contains(t, r.stderr, "connect: admission wait of 25s ended; last refusal: "+serverAuthorizationRefusal)
	require.Contains(t, r.stderr, "grant wait of 25s ended; last refused subject: "+subject)
	made := slices.DeleteFunc(madeLines(), func(line string) bool { return strings.HasSuffix(line, " "+c.last) })
	require.Equal(t, made, lines(r.stdout), "each change the attempts made, once")
}
