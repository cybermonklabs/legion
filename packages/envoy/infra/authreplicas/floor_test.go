package authreplicas_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"

	"github.com/sjawhar/envoy/infra/authreplicas"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/natsgrant"
)

func commit(digit string) string { return strings.Repeat(digit, 40) }

func image(digit string) string { return "registry.example/auth@sha256:" + strings.Repeat(digit, 64) }

var (
	floorCommit    = commit("f")
	aheadCommit    = commit("a")
	behindCommit   = commit("b")
	divergedCommit = commit("d")

	aheadImage     = image("a")
	floorImage     = image("f")
	behindImage    = image("b")
	divergedImage  = image("d")
	unlabeledImage = image("0")
	branchImage    = image("1")
	mixedImage     = image("2")
	unknownImage   = image("3")
	unreadImage    = image("4")
)

var errUnread = errors.New("the registry did not answer")

// release answers as the registry and GitHub do for the images and commits above.
type release struct{ asked int }

func (r *release) Revisions(_ context.Context, image string) ([]string, error) {
	r.asked++
	switch image {
	case aheadImage:
		return []string{aheadCommit}, nil
	case floorImage:
		return []string{floorCommit, floorCommit}, nil
	case behindImage:
		return []string{behindCommit}, nil
	case divergedImage:
		return []string{divergedCommit}, nil
	case unlabeledImage:
		return []string{aheadCommit, ""}, nil
	case branchImage:
		return []string{"main"}, nil
	case mixedImage:
		return []string{aheadCommit, behindCommit}, nil
	case unknownImage:
		return []string{commit("c")}, nil
	}
	return nil, errUnread
}

func (r *release) Compare(_ context.Context, base, head string) (authreplicas.CompareStatus, error) {
	if base != floorCommit {
		return "", errors.New("the compare's base is " + base + ", not the floor")
	}
	switch head {
	case floorCommit:
		return authreplicas.Identical, nil
	case aheadCommit, "main":
		return authreplicas.Ahead, nil
	case behindCommit:
		return "behind", nil
	case divergedCommit:
		return "diverged", nil
	}
	return "", errors.New("no such commit: " + head)
}

const pausedConsumerFloor = "--paused-consumer-floor"

func gate(c *cluster, floor string, namespaces ...string) authreplicas.FloorGate {
	return authreplicas.FloorGate{Input: pausedConsumerFloor, Floor: floor, Reader: c.reader(namespaces...), Release: &release{}}
}

func TestNoHoldRowListsPausedConsumersWithoutAFloor(t *testing.T) {
	t.Parallel()
	broker := holdrecordtest.Start(t)
	c := newCluster(t, deployment(authNamespace, nil), replicaSet(authNamespace, "live", 2, aheadImage))
	client := func(floor string) *holdrecord.Client {
		cfg := broker.Config()
		cfg.PausedConsumersGate = gate(c, floor, authNamespace).Check
		records, err := holdrecord.New(cfg)
		require.NoError(t, err)
		return records
	}
	require.NoError(t, client("").Bootstrap(t.Context()))
	prepared, err := client("").MoveRow(t.Context(), 1, natsgrant.OperatorPhasePrepare, "hold-1", "prepare")
	require.NoError(t, err)
	paused := signedrecord.PausedConsumer{Stream: "ENVOY_NOTIFICATIONS", Consumer: "clickhouse-notifications"}

	moved, err := client("").MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseHeld, "hold-1", "resume", paused)
	require.ErrorIs(t, err, authreplicas.ErrNoFloor, "the row was written with no floor: %+v", moved)
	require.ErrorContains(t, err, pausedConsumerFloor)
	now, err := client("").Row(t.Context())
	require.NoError(t, err)
	require.Equal(t, prepared, now, "the refused list moved the row")

	held, err := client(floorCommit).MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseHeld, "hold-1", "resume", paused)
	require.NoError(t, err)
	require.Equal(t, []signedrecord.PausedConsumer{paused}, held.PausedConsumers)
}

func TestTheGateRefusesEachReplicaSetNotShownAtTheFloor(t *testing.T) {
	t.Parallel()
	c := newCluster(t,
		deployment(brokerNamespace, nil),
		replicaSet(brokerNamespace, "identical", 1, floorImage),
		replicaSet(brokerNamespace, "ahead", 1, aheadImage, floorImage),
		replicaSet(brokerNamespace, "idle", 0, behindImage),
		replicaSet(brokerNamespace, "behind", 1, behindImage),
		terminating(replicaSet(brokerNamespace, "leaving", 0, behindImage), 1),
		deployment(authNamespace, nil),
		replicaSet(authNamespace, "diverged", 1, divergedImage),
		replicaSet(authNamespace, "sidecar", 1, aheadImage, behindImage),
		replicaSet(authNamespace, "unlabeled", 1, unlabeledImage),
		replicaSet(authNamespace, "branch", 1, branchImage),
		replicaSet(authNamespace, "mixed", 1, mixedImage),
		replicaSet(authNamespace, "unknown", 1, unknownImage),
		replicaSet(authNamespace, "unread", 1, unreadImage),
		replicaSet(authNamespace, "tagged", 1, "registry.example/auth:v1"),
		replicaSet(authNamespace, "imageless", 1),
	)
	err := gate(c, floorCommit, brokerNamespace, authNamespace).Check(t.Context())
	var refused *authreplicas.FloorError
	require.ErrorAs(t, err, &refused)
	var names []string
	for _, set := range refused.Refused {
		names = append(names, set.ReplicaSet.String())
		require.ErrorContains(t, err, set.ReplicaSet.String())
	}
	require.ElementsMatch(t, []string{
		"example-broker/auth-behind", "example-broker/auth-leaving",
		"example-auth/auth-diverged", "example-auth/auth-sidecar", "example-auth/auth-unlabeled", "example-auth/auth-branch", "example-auth/auth-mixed",
		"example-auth/auth-unknown", "example-auth/auth-unread", "example-auth/auth-tagged", "example-auth/auth-imageless",
	}, names)
	require.ErrorIs(t, err, errUnread)
}

func TestTheGateCountsAPodThatIsOnlyTerminatingAtOneRead(t *testing.T) {
	t.Parallel()
	for name, atFirst := range map[string]bool{"the first read": true, "the second read": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			old := replicaSet(authNamespace, "old", 0, behindImage)
			if atFirst {
				terminating(old, 1)
			}
			c := newCluster(t, deployment(authNamespace, nil), old, replicaSet(authNamespace, "new", 1, aheadImage))
			c.wait.between = func() {
				c.update(authNamespace, "old", func(set *appsv1.ReplicaSet) {
					if atFirst {
						terminating(set, 0)
					} else {
						terminating(set, 1)
					}
				})
			}
			err := gate(c, floorCommit, authNamespace).Check(t.Context())
			var refused *authreplicas.FloorError
			require.ErrorAs(t, err, &refused)
			require.Len(t, refused.Refused, 1)
			require.Equal(t, "example-auth/auth-old", refused.Refused[0].ReplicaSet.String())
		})
	}
}

func TestTheGatePassesOnlyOverTwoReadsThatAgree(t *testing.T) {
	t.Parallel()
	c := newCluster(t, deployment(authNamespace, nil), replicaSet(authNamespace, "live", 1, aheadImage), replicaSet(authNamespace, "idle", 0, behindImage))
	require.NoError(t, gate(c, floorCommit, authNamespace).Check(t.Context()))
	c.wait.between = func() { c.create(replicaSet(authNamespace, "rollout", 0, aheadImage)) }
	require.ErrorContains(t, gate(c, floorCommit, authNamespace).Check(t.Context()), "example-auth/auth-rollout")
	c.wait.between = func() {
		c.update(authNamespace, "live", func(set *appsv1.ReplicaSet) { set.Generation++ })
	}
	require.ErrorContains(t, gate(c, floorCommit, authNamespace).Check(t.Context()), "example-auth/auth-live")
}

func TestTheGateReadsNothingBeforeAUsableFloor(t *testing.T) {
	t.Parallel()
	for _, floor := range []string{"", "main", commit("f")[:12], commit("F"), commit("f") + "\n"} {
		c := newCluster(t, deployment(authNamespace, nil), replicaSet(authNamespace, "live", 1, aheadImage))
		g := gate(c, floor, authNamespace)
		require.Error(t, g.Check(t.Context()), "floor %q", floor)
		require.Empty(t, c.client.Actions(), "floor %q: the gate read the cluster", floor)
		require.Zero(t, g.Release.(*release).asked, "floor %q: the gate read the registry", floor)
	}
}

func TestTheGateRefusesADeploymentThatRunsNoPod(t *testing.T) {
	t.Parallel()
	c := newCluster(t, deployment(brokerNamespace, nil), replicaSet(brokerNamespace, "live", 1, aheadImage), deployment(authNamespace, nil), replicaSet(authNamespace, "idle", 0, aheadImage))
	require.NoError(t, gate(c, floorCommit, brokerNamespace).Check(t.Context()))
	require.ErrorContains(t, gate(c, floorCommit, brokerNamespace, authNamespace).Check(t.Context()), "example-auth/auth")
}

// A command gives each of its floors through its own input, so every refusal names that input: of no
// floor, of a value that is no full commit id, and of a build before the floor.
//
// Control: a gate that names one input, whichever gave its floor.
func TestTheGateNamesTheInputThatGaveItsFloor(t *testing.T) {
	t.Parallel()
	c := newCluster(t, deployment(authNamespace, nil), replicaSet(authNamespace, "old", 1, behindImage))
	for _, input := range []string{"--auth-floor", pausedConsumerFloor} {
		for name, floor := range map[string]string{"no floor": "", "a branch": "main", "a floor ahead of the build": floorCommit} {
			g := gate(c, floor, authNamespace)
			g.Input = input
			require.ErrorContains(t, g.Check(t.Context()), input, name)
		}
	}
}

// CheckFloor is what a command asks before it takes a hold: it reads the value alone.
func TestAFloorIsAFullCommitID(t *testing.T) {
	t.Parallel()
	require.NoError(t, authreplicas.CheckFloor("--auth-floor", floorCommit))
	require.ErrorIs(t, authreplicas.CheckFloor("--auth-floor", ""), authreplicas.ErrNoFloor)
	for _, value := range []string{"main", commit("f")[:12], commit("F"), commit("f") + "\n"} {
		require.ErrorContains(t, authreplicas.CheckFloor("--auth-floor", value), "--auth-floor", "%q", value)
	}
}
