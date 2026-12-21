//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// grantFile is the topology kind's file in calloutd's -service-grants directory. calloutd reads it
// at each decision, so each connection the command makes takes the grant the file holds then.
type grantFile string

// startGrantHub starts an empty hub whose calloutd refuses every service for refusal after its first
// service request and answers the topology service with grant until the test writes another.
func startGrantHub(t *testing.T, binary string, refusal time.Duration, grant natsgrant.Permissions) (*commandHub, grantFile) {
	t.Helper()
	dir := t.TempDir()
	file := grantFile(filepath.Join(dir, "topology.json"))
	require.NoError(t, file.write(grant))
	return startHub(t, binary, refusal, false, dir), file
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
	mu     sync.Mutex
	buffer bytes.Buffer
	on     func(refused string)
}

func (l *grantLog) Write(p []byte) (int, error) {
	if _, refused, ok := strings.Cut(string(p), " refused: "); ok && l.on != nil {
		l.on(strings.TrimSuffix(refused, "\n"))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.Write(p)
}

func (l *grantLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.String()
}

// refusedLine is one refused line of the command's stderr: the time it gives, and the subject the
// grant refused, empty for the server's authorization refusal at connect.
type refusedLine struct {
	at      time.Time
	subject string
}

// grantRun is what one apply wrote and how long it took, with each wait between refusals the loop
// planned (command.RecordAdmissionWaits).
type grantRun struct {
	stdout, stderr string
	refused        []refusedLine
	waits          []time.Duration
	elapsed        time.Duration
}

// applyWithin runs apply on h with --admit-wait admitWait, handing each refused line to on, and
// requires its exit code to be want.
func applyWithin(t *testing.T, h *commandHub, admitWait time.Duration, want int, on func(refused string)) grantRun {
	t.Helper()
	var r grantRun
	command.RecordAdmissionWaits(t, func(d time.Duration) { r.waits = append(r.waits, d) })
	stderr := &grantLog{on: on}
	var stdout bytes.Buffer
	started := time.Now()
	code := run(testwait.Context(t), h.args("apply", "--admit-wait", admitWait.String()), "", &stdout, stderr)
	r.elapsed = time.Since(started)
	r.stdout, r.stderr = stdout.String(), stderr.String()
	t.Logf("apply exited %d after %s; stdout:\n%s\nstderr:\n%s", code, r.elapsed, r.stdout, r.stderr)
	require.Equal(t, want, code, r.stderr)
	require.NotContains(t, r.stdout+r.stderr, listedToken)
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
		r.refused = append(r.refused, refusedLine{at: at, subject: refused})
	}
	return r
}

// requireSpaced requires the run's refusals spaced as the loop promises, admission and grant
// refusals alike: every wait between two refusals is retrySpacing save the last, which the bound
// may cut short, the waits fit in admitWait, the run's --admit-wait, and no refusal comes before the
// wait planned after the one before it ended.
func (r grantRun) requireSpaced(t *testing.T, admitWait time.Duration) {
	t.Helper()
	require.GreaterOrEqual(t, len(r.waits), len(r.refused)-1, "a refusal the loop retried without a wait: %v", r.waits)
	require.LessOrEqual(t, len(r.waits), len(r.refused), "a wait with no refusal before it: %v", r.waits)
	var planned time.Duration
	for i, wait := range r.waits {
		if i < len(r.waits)-1 {
			require.Equal(t, retrySpacing, wait, "planned retry spacing")
		} else {
			require.Positive(t, wait, "planned retry spacing")
			require.LessOrEqual(t, wait, retrySpacing, "planned retry spacing")
		}
		planned += wait
	}
	require.LessOrEqual(t, planned, admitWait, "planned waits %v past --admit-wait", r.waits)
	for i := 1; i < len(r.refused); i++ {
		require.GreaterOrEqual(t, r.refused[i].at.Sub(r.refused[i-1].at), r.waits[i-1], "a logged retry before its planned wait ended")
	}
}

// A grant that lacks a row's calls, as the auth service answers the topology identity before
// broker/'s apply gives it a new row, is waited for within --admit-wait, from the command's start:
// apply logs each refused subject with its time, connects again, which takes the auth service's
// grant at that moment, and applies again. A grant that comes within the bound, for a refused
// request or a refused reply subscription, after admission or after an admission wait too, ends
// in exit 0 and each change printed once. A grant that never comes ends in exit 1 at the bound,
// naming the last refused subject, with the changes the attempts made, and an admission wait and a
// grant wait together end at one bound counted from the command's start, not from admission.
func TestTopologyApplyWaitsForAGrantThatLacksARow(t *testing.T) {
	// Not parallel: each row plants a recorder in the package's admission timer, and each
	// three-member cluster runs alone in the shared issue pod.
	binary := calloutBinary(t)
	declared := topology.Declared()
	last := declared[len(declared)-1].Name()
	full := natsgrant.Topology()
	short := lacking(full, last)
	require.Less(t, len(short.Publish), len(full.Publish), "the grant names no call of the row %s", last)
	namesRow := func(subject string) bool { return slices.Contains(strings.Split(subject, "."), last) }
	// widen writes the full grant into file at the first refused subject of the row.
	widen := func(t *testing.T, file grantFile) (func(string), *bool) {
		widened := false
		return func(refused string) {
			if widened || !namesRow(refused) {
				return
			}
			widened = true
			if err := file.write(full); err != nil {
				t.Errorf("widen the grant: %v", err)
			}
		}, &widened
	}

	t.Run("late-grant", func(t *testing.T) {
		h, file := startGrantHub(t, binary, 0, short)
		on, widened := widen(t, file)
		r := applyWithin(t, h, time.Minute, 0, on)
		require.True(t, *widened, "no refused line named a subject of %s", last)
		require.Equal(t, madeLines(), lines(r.stdout))
		require.NotEmpty(t, r.refused)
		for _, each := range r.refused {
			require.True(t, namesRow(each.subject), "a refusal of no subject of %s: %+v", last, each)
		}
		require.Less(t, r.elapsed, time.Minute)
		r.requireSpaced(t, time.Minute)
	})

	t.Run("grant-never-comes", func(t *testing.T) {
		h, _ := startGrantHub(t, binary, 0, short)
		r := applyWithin(t, h, 25*time.Second, 1, nil)
		require.GreaterOrEqual(t, r.elapsed, 25*time.Second)
		require.NotEmpty(t, r.refused)
		// The loop connects at most three times in 25 s: at 0, after 10 s and after 20 s.
		require.LessOrEqual(t, len(r.refused), 3)
		final := r.refused[len(r.refused)-1].subject
		require.True(t, namesRow(final), "the last refusal names no subject of %s: %q", last, final)
		require.Contains(t, r.stderr, "grant wait of 25s ended; last refused subject: "+final)
		made := slices.DeleteFunc(madeLines(), func(line string) bool { return strings.HasSuffix(line, " "+last) })
		require.Equal(t, made, lines(r.stdout), "each change the attempts made, once")
		r.requireSpaced(t, 25*time.Second)
	})

	t.Run("subscribe-refused-then-granted", func(t *testing.T) {
		// calloutd's guard refuses an empty Subscribe at connect (natsgrant.OpenDirection), so the grant
		// names another reply root: the connect is admitted and the reply subscription refused.
		elsewhere := full
		elsewhere.Subscribe = []string{natsgrant.ReplyRoot + "._other.>"}
		h, file := startGrantHub(t, binary, 0, elsewhere)
		inbox := natsgrant.TopologyInbox + "."
		restored := false
		r := applyWithin(t, h, time.Minute, 0, func(refused string) {
			if restored || !strings.HasPrefix(refused, inbox) {
				return
			}
			restored = true
			if err := file.write(full); err != nil {
				t.Errorf("restore the grant: %v", err)
			}
		})
		require.True(t, restored, "no refused line named the reply subscription under %s", inbox)
		require.Equal(t, madeLines(), lines(r.stdout))
		r.requireSpaced(t, time.Minute)
	})

	t.Run("admission-and-grant-share-one-bound", func(t *testing.T) {
		h, _ := startGrantHub(t, binary, 20*time.Second, short)
		r := applyWithin(t, h, 30*time.Second, 1, nil)
		require.GreaterOrEqual(t, r.elapsed, 30*time.Second)
		granted := slices.IndexFunc(r.refused, func(each refusedLine) bool { return each.subject != "" })
		require.Positive(t, granted, "want an admission refusal, then a refused subject: %+v", r.refused)
		require.Greater(t, len(r.waits), granted-1, "no wait after the last admission refusal: %v", r.waits)
		// One apply's time: from the end of the wait before the admitted connection to its refusal.
		applyTime := r.refused[granted].at.Sub(r.refused[granted-1].at) - r.waits[granted-1]
		require.Less(t, r.elapsed, 30*time.Second+applyTime+retrySpacing, "one apply took %s", applyTime)
		require.Contains(t, r.stderr, "grant wait of 30s ended; last refused subject: ")
		r.requireSpaced(t, 30*time.Second)
	})

	t.Run("admission-then-late-grant", func(t *testing.T) {
		h, file := startGrantHub(t, binary, 12*time.Second, short)
		on, widened := widen(t, file)
		r := applyWithin(t, h, time.Minute, 0, on)
		require.True(t, *widened, "no refused line named a subject of %s", last)
		granted := slices.IndexFunc(r.refused, func(each refusedLine) bool { return each.subject != "" })
		require.Positive(t, granted, "want an admission refusal, then a refused subject: %+v", r.refused)
		require.Equal(t, madeLines(), lines(r.stdout))
		r.requireSpaced(t, time.Minute)
	})
}
