package writerhold

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/authreplicas"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The commits of main the tests' auth services run, oldest first, and one off main.
var (
	behindCommit   = strings.Repeat("b", 40)
	floorCommit    = strings.Repeat("f", 40)
	aheadCommit    = strings.Repeat("a", 40)
	divergedCommit = strings.Repeat("d", 40)
)

// mainHistory answers as the registry does for images whose digest repeats their commit's digit, and
// as GitHub does of the commits above.
type mainHistory struct{}

func (mainHistory) Revisions(_ context.Context, image string) ([]string, error) {
	return []string{image[len(image)-40:]}, nil
}

func (mainHistory) Compare(_ context.Context, base, head string) (authreplicas.CompareStatus, error) {
	order := []string{behindCommit, floorCommit, aheadCommit}
	from, to := slices.Index(order, base), slices.Index(order, head)
	switch {
	case from < 0 || to < 0:
		return "diverged", nil
	case to > from:
		return authreplicas.Ahead, nil
	case to < from:
		return "behind", nil
	}
	return authreplicas.Identical, nil
}

type noWait struct{ clock.Clock }

func (noWait) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// authAt is Deps.AuthBuilds of a hub whose one auth Deployment runs one ReplicaSet for each of
// commits.
func authAt(commits ...string) func(context.Context, HubFlags, string) (authreplicas.Reader, authreplicas.Release, error) {
	const namespace, name = "example-broker", "auth"
	controller := true
	client := fake.NewClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: "auth"}})
	for _, commit := range commits {
		set := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-" + commit[:1], Namespace: namespace, Generation: 1,
				OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: name, UID: "auth", Controller: &controller}}},
			Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
				{Name: "auth", Image: "registry.example/auth@sha256:" + strings.Repeat(commit[:1], 64)}}}}},
			Status: appsv1.ReplicaSetStatus{Replicas: 1},
		}
		if err := client.Tracker().Add(set); err != nil {
			panic(err)
		}
	}
	return func(context.Context, HubFlags, string) (authreplicas.Reader, authreplicas.Release, error) {
		return authreplicas.Reader{Deployments: []authreplicas.Deployment{{Client: client, Namespace: namespace, Name: name}},
			MaxGrace: time.Minute, Clock: noWait{clock.Real()}}, mainHistory{}, nil
	}
}

// Each streams word but census needs an auth floor, the full id of a commit, whether or not its run
// adds a capture, and may take a paused-consumer floor of the same form. A run with a missing or a
// malformed one is a usage error that names the input before anything opens, so it takes no hold, and
// so is a census given either, which has no use for one.
//
// Control: a word that goes on with no floor.
func TestTheStreamsWordsRefuseAFloorThatIsNoCommitBeforeAnyHold(t *testing.T) {
	unopened := Deps{Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
		return nil, errors.New("the broker's routes are open")
	}}
	run := func(args ...string) (int, string) {
		full := append(append([]string{}, args...), commonArgs...)
		full = append(full, "--nats", "nats://127.0.0.1:1", "--probe-token-file", "/dev/null", "--reason", "r")
		var stdout, stderr bytes.Buffer
		return StreamsCommand(context.Background(), full, &stdout, &stderr, unopened), stderr.String()
	}
	auth, paused := authFloorInput, pausedConsumerFloorInput
	for _, word := range [][]string{{"update"}, {"update", "--barrier-capture"}, {"lower"}} {
		for _, c := range []struct {
			args []string
			want string
		}{
			{nil, auth + " is required"},
			{[]string{auth, ""}, auth + " is required"},
			{[]string{auth, "main"}, auth + ` "main" is no full commit id`},
			{[]string{auth, floorCommit[:12]}, auth + " "},
			{[]string{auth, floorCommit, paused, "main"}, paused + ` "main" is no full commit id`},
		} {
			code, stderr := run(append(append([]string{}, word...), c.args...)...)
			require.Equal(t, 2, code, "%v %v: %s", word, c.args, stderr)
			require.Contains(t, stderr, c.want, "%v %v", word, c.args)
			require.NotContains(t, stderr, "the broker's routes are open", "%v %v", word, c.args)
		}
		for _, args := range [][]string{{auth, floorCommit}, {auth, floorCommit, paused, floorCommit}} {
			code, stderr := run(append(append([]string{}, word...), args...)...)
			require.Equal(t, 1, code, "%v %v", word, args)
			require.Contains(t, stderr, "the broker's routes are open", "%v %v", word, args)
		}
	}
	for _, input := range []string{auth, paused} {
		code, stderr := run("census", input, floorCommit)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, "are not census's")
	}
}

// uncaptured is a hold on a stack whose ENVOY_NOTIFICATIONS does not capture the hold barrier's
// subject, and answers the hold's id.
func (h *heldStack) uncaptured() string {
	h.t.Helper()
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		h.update(ctx, nc, bus.Stream, func(config *jetstream.StreamConfig) {
			config.Subjects = slices.DeleteFunc(slices.Clone(config.Subjects), func(subject string) bool { return subject == topology.NotificationsBarrier })
		})
	})
	id := h.s.Prepare(h.t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(h.t, id)
	return id
}

// `streams update --barrier-capture` adds its capture only once every running auth ReplicaSet is of
// the --auth-floor's build or a later one, by GitHub's compare of the floor with the build, and then
// the deny's read passes. That read is given the floor and the hub's names, and is the last thing
// before the capture. A build behind the floor or diverged from it, a deny that does not pass, and a
// command with neither read each leave the stream as it was, so `streams lower` does not start. A
// well-formed --paused-consumer-floor changes nothing in any of these runs: the row lists no paused
// consumer.
//
// Controls: a compare whose base is the deployed build; a capture applied before the deny's read.
func TestHoldTheBarrierIsCapturedOnlyBehindTheAuthFloor(t *testing.T) {
	h := newHeldStack(t)
	h.d.Table = measured(lowersToRow)
	h.seedProtectedStreams()
	id := h.uncaptured()
	captures := func() bool {
		return slices.Contains(h.streamInfo(bus.Stream).Config.Subjects, topology.NotificationsBarrier)
	}
	require.False(t, captures(), "setup")
	held := h.row()
	var denied error
	var reads []string
	deny := func(_ context.Context, flags HubFlags, floor string) error {
		require.False(t, captures(), "the capture was applied before the deny's read")
		reads = append(reads, floor+" "+flags.Namespace+" "+flags.StatefulSet+" "+flags.ConfigMap)
		return denied
	}
	capture := func() (int, string) {
		reads = nil
		code, stdout, _ := h.streamsRun(nil, "update", "--barrier-capture", "--hold", id, pausedConsumerFloorInput, behindCommit)
		return code, stdout
	}
	for _, c := range []struct {
		name   string
		builds func(context.Context, HubFlags, string) (authreplicas.Reader, authreplicas.Release, error)
		deny   func(context.Context, HubFlags, string) error
		denied error
		want   string
		reads  int
	}{
		{"a build behind the floor beside one at it", authAt(floorCommit, behindCommit), deny, nil, "example-broker/auth-b", 0},
		{"a build off the floor's history", authAt(divergedCommit), deny, nil, `"diverged"`, 0},
		{"no read of the builds", nil, deny, nil, ErrNoAuthBuilds.Error(), 0},
		{"no read of the deny", authAt(aheadCommit), nil, nil, ErrNoDenyRead.Error(), 0},
		{"a deny that does not pass", authAt(aheadCommit), deny, errors.New("a static user may publish it"), "a static user may publish it", 1},
	} {
		h.d.AuthBuilds, h.d.BarrierDeny, denied = c.builds, c.deny, c.denied
		code, stdout := capture()
		require.Equal(t, 1, code, c.name)
		require.Contains(t, stdout, c.want, c.name)
		require.Len(t, reads, c.reads, c.name)
		require.False(t, captures(), "%s: the capture was added", c.name)
		code, _, stderr := h.streamsRun(nil, "lower", "--hold", id)
		require.Equal(t, 1, code, c.name)
		require.Contains(t, stderr, CommandBarrierCapture, c.name)
	}

	h.d.AuthBuilds, h.d.BarrierDeny, denied = authAt(floorCommit, aheadCommit), deny, nil
	code, stdout := capture()
	require.Zero(t, code)
	require.Contains(t, stdout, "CHANGED "+bus.Stream+": captures "+topology.NotificationsBarrier)
	require.Equal(t, []string{floorCommit + " " + DefaultNamespace + " " + DefaultStatefulSet + " " + DefaultConfigMap}, reads)
	require.True(t, captures())
	require.Equal(t, held, h.row(), "a run given a paused-consumer floor changed the hold row")
}

// The client a streams word opens signs a row that lists paused consumers only past the word's
// --paused-consumer-floor, so an operation that comes to write one is held to it: with none given and
// with an auth build behind it no row is sent, and with every build at it the broker is asked.
//
// Control: a word that leaves its client without the gate.
func TestAStreamsWordGatesTheRowsOfItsClient(t *testing.T) {
	paused := signedrecord.PausedConsumer{Stream: bus.Stream, Consumer: topology.ClickHouseNotificationsDurable}
	broker := holdrecordtest.Start(t)
	for _, c := range []struct {
		name, floor, build string
		want               func(t *testing.T, err error)
	}{
		{"no floor", "", floorCommit, func(t *testing.T, err error) { require.ErrorIs(t, err, authreplicas.ErrNoFloor) }},
		{"a build behind it", floorCommit, behindCommit, func(t *testing.T, err error) {
			var refused *authreplicas.FloorError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, pausedConsumerFloorInput, refused.Input)
		}},
		{"a build at it", floorCommit, floorCommit, func(t *testing.T, err error) {
			var route *holdrecord.RouteError
			require.ErrorAs(t, err, &route, "the broker was not asked")
		}},
	} {
		var client *holdrecord.Client
		d := Deps{AuthBuilds: authAt(c.build),
			Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
				client = broker.Client(t)
				return client, nil
			},
			Operator: func(context.Context, HubFlags) (*Operator, error) { return nil, errors.New("no hub here") }}
		args := append([]string{"update", "--reason", "r", "--nats", "nats://127.0.0.1:1", "--probe-token-file", "/dev/null", authFloorInput, floorCommit}, commonArgs...)
		if c.floor != "" {
			args = append(args, pausedConsumerFloorInput, c.floor)
		}
		var stdout, stderr bytes.Buffer
		require.Equal(t, 1, StreamsCommand(context.Background(), args, &stdout, &stderr, d), c.name)
		require.Contains(t, stderr.String(), "no hub here", c.name)
		_, err := client.MoveRow(t.Context(), 1, natsgrant.OperatorPhaseHeld, "h-paused", "resume", paused)
		c.want(t, err)
	}
}
