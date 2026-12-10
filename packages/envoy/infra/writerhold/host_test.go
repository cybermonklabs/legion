package writerhold

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// factsHost is a Host that answers the facts it holds, each read with err, and reaches and
// restarts nothing.
type factsHost struct {
	servers []string
	source  *Source
	store   ClaimBinding
	err     error
}

func (h factsHost) Servers(context.Context) ([]string, error) { return h.servers, h.err }

func (h factsHost) Reach(context.Context, string, int) (string, func(), error) {
	return "", nil, errors.New("factsHost reaches no port")
}

func (h factsHost) Source(context.Context) (*Source, error) { return h.source, h.err }

func (h factsHost) Store(context.Context, *Render, string, string) (ClaimBinding, string, error) {
	return h.store, "", h.err
}

func (h factsHost) Verify(context.Context, *Render, string) ([]string, error) { return nil, h.err }

func (h factsHost) Restart(context.Context, string, time.Duration) (Exit, error) {
	return Exit{}, errors.New("factsHost restarts nothing")
}

// diskFactsHost is a factsHost with persistent disks: a DiskHost.
type diskFactsHost struct{ factsHost }

func (diskFactsHost) PersistentDisks() Disks { return renderDisks() }

// diskless is host with no persistent disks: host's operations alone, so it is no DiskHost.
type diskless struct{ Host }

// wholeSource is a source every fact of which is read: one server, s0, which starts with nats.conf
// and its own name in its environment.
func wholeSource() *Source {
	return &Source{
		Namespace: "native", ConfigMapName: "config", StatefulSetName: "servers",
		Files: map[string]string{"nats.conf": "server_name: $SERVER_NAME\n"}, ConfigFile: "nats.conf",
		Image:         ImageRef{Reference: "nats-server 2.15.3", Version: "2.15.3", Digest: "sha256:" + strings.Repeat("a", 64)},
		ClaimTemplate: "store",
		Servers:       []ServerSource{{Name: "s0", Env: map[string]EnvValue{"SERVER_NAME": {Value: "s0", Known: true}}}},
	}
}

// A fact a Host did not read whole is UNKNOWN in the hold's own checks, never a pass, a refusal or
// a panic: no Host at all, no declared server, a read error of any kind, no source, a source that
// names no server, a server twice, no pinned digest or no store, a store binding with no volume, a
// DiskHost's binding with no disk id, and a proof held to no step-1 binding at all, even where the
// host's own binding is empty too. The controls: a whole source reaches the render's own check,
// which refuses the bare render as it refuses any (no auth_callout); and a whole binding on a host
// with no disks, held to the same binding, passes the proof. It fails when the hold compares an
// empty binding as equal, reads a missing fact as clean, panics on a missing Host, or answers a
// Host's plain error as a refusal.
func TestAHostsFactThatIsNotWholeIsUnknown(t *testing.T) {
	ctx := t.Context()
	r := &Render{Servers: []string{"s0"}, ClaimTemplate: "store", Image: ImageRef{Version: "2.15.3"}}
	varz := Varz{ServerID: "NS0", ServerName: "s0", Version: "2.15.3"}
	whole := ClaimBinding{Claim: "store-s0", Volume: "/stores/s0"}

	_, err := Discover(ctx, Hub{})
	requireUnknown(t, err, StepPreflight, "no host")
	_, err = Precondition(ctx, nil)
	requireUnknown(t, err, StepPreflight, "no host")
	_, err = Discover(ctx, Hub{Host: factsHost{}})
	requireUnknown(t, err, StepPreflight, "declares no server")
	_, err = Discover(ctx, Hub{Host: factsHost{err: errors.New("no answer")}})
	requireUnknown(t, err, StepPreflight, "read the declared servers", "no answer")

	_, err = Precondition(ctx, factsHost{})
	requireUnknown(t, err, StepPreflight, "read nothing")
	_, err = Precondition(ctx, factsHost{err: errors.New("no answer")})
	requireUnknown(t, err, StepPreflight, "read how the declared servers start", "no answer")
	for _, row := range []struct {
		name   string
		change func(*Source)
		want   string
	}{
		{"no server", func(s *Source) { s.Servers = nil }, "names no declared server"},
		{"a server twice", func(s *Source) { s.Servers = append(s.Servers, s.Servers[0]) }, `declared server "s0" with no name or twice`},
		{"no pinned digest", func(s *Source) { s.Image.Digest = "" }, "pins no nats-server version and sha256 digest"},
		{"no store", func(s *Source) { s.ClaimTemplate = "" }, "names no claim template"},
	} {
		t.Run(row.name, func(t *testing.T) {
			src := wholeSource()
			row.change(src)
			_, err := Precondition(ctx, factsHost{source: src})
			requireUnknown(t, err, StepPreflight, row.want)
		})
	}
	_, err = Precondition(ctx, factsHost{source: wholeSource()})
	requireRefusal(t, err, StepPreflight, "no auth_callout")

	noVolume := factsHost{store: ClaimBinding{Claim: "store-s0"}}
	_, err = ReadClaims(ctx, noVolume, r)
	requireUnknown(t, err, StepPreflight, "claim store-s0", "not a whole store binding")
	requireUnknown(t, r.ProveBinding(ctx, noVolume, "s0", varz, whole), StepProof, "not a whole store binding")
	_, err = ReadClaims(ctx, diskFactsHost{factsHost{store: whole}}, r)
	requireUnknown(t, err, StepPreflight, "claim store-s0", `disk id ""`)
	_, err = ReadClaims(ctx, factsHost{store: whole, err: errors.New("no answer")}, r)
	requireUnknown(t, err, StepPreflight, "read claim store-s0", "no answer")

	requireUnknown(t, r.ProveBinding(ctx, factsHost{store: ClaimBinding{Claim: "store-s0", Volume: ""}}, "s0", varz, ClaimBinding{}), StepProof,
		"claim store-s0 has no step-1 binding")
	requireUnknown(t, r.ProveBinding(ctx, factsHost{store: whole}, "s0", varz, ClaimBinding{}), StepProof, "claim store-s0 has no step-1 binding")
	require.NoError(t, r.ProveBinding(ctx, factsHost{store: whole}, "s0", varz, whole), "control: a whole binding held to itself")
}

// On a hub whose Host has no persistent disks (no DiskHost), hub-restore, which records and
// compares each claim's disk id, is UNKNOWN before the row moves: `hold prepare --workflow
// hub-restore` and `hold set --workflow hub-restore` leave the row released, and in a hub-restore
// hold set while the disks could be read, `hold prove` writes no entry and `hold abort` writes its
// stop, both leaving the row held. The control is the same hold's abort with the disks back, which
// releases it. It fails when a reading of the disks on such a host compares an empty reading with
// the journal's, or moves the row before it reads.
func TestAHostWithNoPersistentDisksRefusesHubRestore(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	kube := h.op.Hub.Host
	h.op.Hub.Host = diskless{kube}
	for _, word := range []string{actionPrepare, actionSet} {
		code, _, stderr := h.run(word, "--workflow", string(holdrecord.WorkflowHubRestore), "--reason", "a hub restore on a host with no disks")
		require.Equal(t, 2, code, "hold %s: %s", word, stderr)
		require.Contains(t, stderr, "no persistent disks")
		require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase, "hold %s moved the row", word)
	}

	h.op.Hub.Host = kube
	id := h.hubRestoreHold()
	h.op.Hub.Host = diskless{kube}
	code, _, stderr := h.run(actionProve, "--hold", id, "--restored", holdtest.Claim(0)+"="+holdtest.Name(0))
	require.Equal(t, 2, code, "hold prove: %s", stderr)
	require.Contains(t, stderr, "no persistent disks")
	_, proved := h.journal(id).Latest(holdrecord.CommandProve)
	require.False(t, proved, "hold prove wrote an entry")
	code, _, stderr = h.run(actionAbort, "--hold", id, "--reason", "abort on a host with no disks")
	require.Equal(t, 2, code, "hold abort: %s", stderr)
	require.Contains(t, stderr, "no persistent disks")
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase, "abort released with no disk read")
	require.Equal(t, holdrecord.StateStop, latestState(h.journal(id), holdrecord.CommandAbort))

	h.op.Hub.Host = kube
	code, _, stderr = h.run(actionAbort, "--hold", id, "--reason", "abort with the disks back")
	require.Zero(t, code, "control: the abort with the disks back: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
}
