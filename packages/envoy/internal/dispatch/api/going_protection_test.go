package api

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// reservedKeys are the keys that no project has: a pull request whose words are unread is for a reader of every project
// alone, and the words of an item that is not stored are for nobody.
var reservedKeys = []string{store.EveryProjectTarget, store.NobodyTarget}

// keepCopyOf stores that run copied words of sources that need projects, as every collector does.
func keepCopyOf(t *testing.T, rig *privateProjectRig, run sourceRun, projects ...string) error {
	t.Helper()
	ctx := store.WithSystemWork(t.Context())
	return rig.served.withGoingSources(ctx, func() error {
		return keepGoingCopyProtection(ctx, rig.served.deps.Store.Pool, keepGoingRunProtection, run.id, goingCopyProtection{projects: projects})
	})
}

func requireCopied(t *testing.T, what string, run sourceRun, want ...string) {
	t.Helper()
	got := run.copied(t)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: the run names the projects %q, want %q", what, got, want)
	}
}

func TestACopyKeepsAReservedKeyWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	for _, key := range reservedKeys {
		for _, row := range []struct {
			name            string
			sources, copied []string
		}{
			{"beside a project", []string{"NOPE", brokerTestProject, key}, []string{brokerTestProject, key}},
			{"alone", []string{key}, []string{key}},
		} {
			t.Run(key+" "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newPrivateProjectRig(t, testServerOptions{})
				run := newSourceRunner(t, rig).start(t)
				if err := keepCopyOf(t, rig, run, row.sources...); err != nil {
					t.Errorf("keep the copy: %v", err)
				}
				requireCopied(t, "a public deployment", run, row.copied...)
			})
		}
	}
}

// TestACopyWithAReservedKeyIsRefusedWhereARowCanBeHidden: a copy never loses a key, so one that is stored before the words
// of a pull request are read would stay hidden from its own project after them.
func TestACopyWithAReservedKeyIsRefusedWhereARowCanBeHidden(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hide func(*testing.T, *privateProjectRig)
	}{
		{"a project is private", func(t *testing.T, rig *privateProjectRig) { rig.makePrivate(t) }},
		{"a person is limited", func(t *testing.T, rig *privateProjectRig) {
			seedMember(t, rig.database, rig.deps, "carol@example.com", "restricted", brokerTestProject)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{})
			run := newSourceRunner(t, rig).start(t)
			row.hide(t, rig)

			for _, key := range reservedKeys {
				err := keepCopyOf(t, rig, run, brokerTestProject, key)
				var refused *goingUnfilledSources
				if !errors.As(err, &refused) {
					t.Errorf("a copy with the key %s answers %v, want a refusal that says to try again", key, err)
				}
				requireCopied(t, "after the refusal of the key "+key, run)
			}

			if err := keepCopyOf(t, rig, run, brokerTestProject); err != nil {
				t.Errorf("once the source has lost its reserved key the copy is refused: %v", err)
			}
			requireCopied(t, "once the source has lost its reserved key", run, brokerTestProject)
		})
	}
}
