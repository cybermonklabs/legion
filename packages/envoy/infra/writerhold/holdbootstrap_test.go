package writerhold

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/natsgrant"
)

// bootstrapStack is the broker's hold routes over an empty hold log, and no hub.
type bootstrapStack struct {
	t      *testing.T
	broker *holdrecordtest.Broker
}

func newBootstrapStack(t *testing.T) *bootstrapStack {
	t.Helper()
	requireHoldDatabase(t)
	return &bootstrapStack{t: t, broker: holdrecordtest.Start(t)}
}

func (b *bootstrapStack) deps() Deps {
	return Deps{
		Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) { return b.broker.Client(b.t), nil },
		Operator: func(context.Context, HubFlags) (*Operator, error) {
			b.t.Error("the bootstrap opened the hub")
			return nil, errors.New("no hub")
		},
	}
}

func (b *bootstrapStack) run(args ...string) (int, string, string) {
	b.t.Helper()
	var stdout, stderr bytes.Buffer
	code := Command(b.t.Context(), append(args, commonArgs...), &stdout, &stderr, b.deps())
	b.t.Logf("envoy-infra hold %s: exit %d\n%s%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

// logged is how many rows the hold log holds.
func (b *bootstrapStack) logged() int {
	b.t.Helper()
	var n int
	require.NoError(b.t, b.broker.Pool.QueryRow(b.t.Context(), `select count(*) from nats_hold_log`).Scan(&n))
	return n
}

// `hold bootstrap` writes a stack's first hold row and then reads the row, there before the run or
// not: it prints the row's generation, its phase and that it verifies, and exits 0 only where the row
// is released and verifies. It dials no hub and begins no hold. A run killed after its write, or
// whose read failed, is a rerun over a row that is there.
//
// Controls: a run that fails on a row that is there; one that prints the row it sent and reads none.
func TestHoldBootstrapWritesTheFirstRowAndReadsIt(t *testing.T) {
	b := newBootstrapStack(t)
	b.broker.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodGet {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	code, stdout, _ := b.run(actionBootstrap)
	require.NotZero(t, code, "a run that read no row")
	require.NotContains(t, stdout, "verifies")
	b.broker.Intercept(nil)

	code, stdout, _ = b.run(actionBootstrap)
	require.Zero(t, code, "the rerun")
	require.Contains(t, stdout, "gen 1, phase released, verifies")
	require.Equal(t, 1, b.logged(), "the rerun wrote a row")

	records := b.broker.Client(t)
	row, err := records.Row(t.Context())
	require.NoError(t, err)
	row, err = records.MoveRow(t.Context(), row.Gen, natsgrant.OperatorPhasePrepare, "a-hold", "a hold")
	require.NoError(t, err)
	code, stdout, stderr := b.run(actionBootstrap)
	require.Equal(t, 1, code, "a prepared row")
	require.Contains(t, stdout, "gen 2, phase prepare, verifies")
	require.Contains(t, stderr, "prepare")
	require.Contains(t, stderr, "a-hold")

	_, err = records.MoveRow(t.Context(), row.Gen, natsgrant.OperatorPhaseReleased, "a-hold", "its end")
	require.NoError(t, err)
	code, stdout, _ = b.run(actionBootstrap)
	require.Zero(t, code, "the row a later hold left")
	require.Contains(t, stdout, "gen 3, phase released, verifies")
	require.Equal(t, 3, b.logged())
}

// The bootstrap passes no row it cannot trust and writes over no log: a row signed by a key the
// operator does not list is UNKNOWN, and a lost row of a log with entries is refused, naming
// `hold restore`. `hold restore --bootstrap` still refuses a row that is there.
//
// Control: a bootstrap that prints a row whose signature it did not check.
func TestHoldBootstrapPassesNoRowItCannotTrust(t *testing.T) {
	b := newBootstrapStack(t)
	code, _, _ := b.run(actionBootstrap)
	require.Zero(t, code)
	code, _, stderr := b.run(actionRestore, "--bootstrap", "--reason", "a row is there")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "row_exists")

	other, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	d := b.deps()
	d.Records = func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
		config := b.broker.Config()
		config.VerifyKeys = []ed25519.PublicKey{other}
		return holdrecord.New(config)
	}
	var stdout, errs bytes.Buffer
	require.Equal(t, 2, Command(t.Context(), append([]string{actionBootstrap}, commonArgs...), &stdout, &errs, d))
	require.Contains(t, errs.String(), "UNKNOWN")
	require.Empty(t, stdout.String())

	_, err = b.broker.Pool.Exec(t.Context(), `delete from nats_hold`)
	require.NoError(t, err)
	code, _, stderr = b.run(actionBootstrap)
	require.Equal(t, 1, code, "a lost row")
	require.Contains(t, stderr, "hold restore")
	require.Equal(t, 1, b.logged())
}

// `--list-inputs` prints the inputs of `hold bootstrap`, which are its flags but the two of the file
// itself, and reads no file, opens nothing and checks no other flag; --inputs takes each and no other,
// and the command takes no flag of the hub.
//
// Control: a list written by hand, which a new flag does not join.
func TestHoldBootstrapsInputsAreItsFlags(t *testing.T) {
	const listed = "broker-url required\nsigning-key-secret required\ntoken-file required\nverify-keys required\n"
	command := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Command(t.Context(), append([]string{actionBootstrap}, args...), &stdout, &stderr, Deps{})
		return code, stdout.String(), stderr.String()
	}
	code, stdout, stderr := command("--inputs", filepath.Join(t.TempDir(), "absent"), "--list-inputs")
	require.Zero(t, code)
	require.Equal(t, listed, stdout)
	require.Empty(t, stderr)

	file := filepath.Join(t.TempDir(), "inputs")
	require.NoError(t, os.WriteFile(file, []byte("broker-url=https://broker.holdtest\ntoken-file=/dev/null\nverify-keys=AAAA\nsigning-key-secret=projects/p/secrets/s\n"), 0o600))
	opened := errors.New("the broker's routes")
	var got HubFlags
	var out, errs bytes.Buffer
	code = Command(t.Context(), []string{actionBootstrap, "--inputs", file}, &out, &errs, Deps{Records: func(_ context.Context, h HubFlags, signing bool) (*holdrecord.Client, error) {
		got = h
		require.True(t, signing)
		return nil, opened
	}})
	require.Equal(t, 1, code)
	require.Contains(t, errs.String(), opened.Error())
	require.Equal(t, HubFlags{BrokerURL: "https://broker.holdtest", TokenFile: "/dev/null", VerifyKeys: "AAAA", KeySecret: "projects/p/secrets/s"}, got)

	for _, args := range [][]string{append([]string{"--nats", "nats://hub:4222"}, commonArgs...), append([]string{"--hold", "h"}, commonArgs...), commonArgs[2:]} {
		code, _, _ := command(args...)
		require.Equal(t, 2, code, "%q", args)
	}
	require.NoError(t, os.WriteFile(file, []byte("nats=nats://hub:4222\n"), 0o600))
	code, _, _ = command(append([]string{"--inputs", file}, commonArgs...)...)
	require.Equal(t, 2, code, "an input it does not list")
}
