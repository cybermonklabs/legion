package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type pointerRaceWrite struct {
	what, method, path string
	body               map[string]any
	hold               *lockstep.Hold
	written            string
	args               []any
	before             int64
}

// A write of a document's text by a broker token that names BETA, whose text adds a need into the
// plan of an ALPHA issue of the same tree: the sight gate reads the caller's viewer at the request's
// admission, on the pool (requestViewerOf); the write then takes the issue's owner lock (the edit
// of a document and the upload of a new one) or the dependency lock of its parent's project (a
// create with a spec), and under it refs.BlockTargets reads the viewer again (access.Resolve,
// through refuseBlockPointers), the read that decides, so a need whose target's project turned
// private while the write waited is refused as one no document holds, and nothing is written. The
// process creates the issue-tree needs its manifest stages (pmdoc.CreateStagedForTest), so a need
// the caller sees is taken.
//
//nolint:paralleltest // it makes the process create the elements its manifest stages (pmdoc.CreateStagedForTest) while its subtests run beside each other under it.
func TestADocumentTextWriteIsRefusedWhenItsPointersTargetTurnsPrivateBetweenItsTwoReads(t *testing.T) {
	testcleanup.Add(t, pmdoc.CreateStagedForTest())
	for _, write := range []struct {
		name    string
		code    string
		prepare func(t *testing.T, rig scopedRig, root, need string) pointerRaceWrite
	}{
		{"a document's new version", "INVALID_OP", func(t *testing.T, rig scopedRig, root, need string) pointerRaceWrite {
			writer := pointerRaceChild(t, rig, "BETA", root, "BETA's plan that gains a need")
			plan := uploadDocument(t, rig.handler, "/api/v1/issues/"+writer, "plan.md", "Notes.\n").Artifact.ID
			return pointerRaceWrite{
				what:    "the edit of " + writer + "'s plan",
				method:  http.MethodPost,
				path:    "/api/v1/issues/" + writer + "/artifacts/plan-md/edits",
				body:    map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": pointerRaceNeed(need)}}},
				hold:    lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: writer + "'s owner lock"}, store.IssueOwner(writer)),
				written: `select count(*) from artifact_versions where artifact_id = $1`,
				args:    []any{plan},
				before:  1,
			}
		}},
		{"a new document's upload", "INVALID_MARKDOWN", func(t *testing.T, rig scopedRig, root, need string) pointerRaceWrite {
			writer := pointerRaceChild(t, rig, "BETA", root, "BETA's issue that gets a plan")
			return pointerRaceWrite{
				what:    "the upload of " + writer + "'s plan",
				method:  http.MethodPost,
				path:    "/api/v2/issues/" + writer + "/artifacts",
				body:    map[string]any{"name": "plan.md", "content": pointerRaceNeed(need)},
				hold:    lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: writer + "'s owner lock"}, store.IssueOwner(writer)),
				written: `select count(*) from artifacts where issue_key = $1 and name = 'plan.md'`,
				args:    []any{writer},
			}
		}},
		{"an issue create's spec", "INVALID_MARKDOWN", func(t *testing.T, rig scopedRig, root, need string) pointerRaceWrite {
			const title = "BETA's issue whose spec needs ALPHA's build"
			return pointerRaceWrite{
				what:    "the create under " + root,
				method:  http.MethodPost,
				path:    "/api/v1/issues",
				body:    map[string]any{"project": "BETA", "title": title, "parent": root, "spec": pointerRaceNeed(need), "force": true},
				hold:    holdDependencyLock(t, rig, "BETA"),
				written: `select count(*) from issues where title = $1`,
				args:    []any{title},
			}
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			rig := newScopedRigOn(t, testServerOptions{settle: time.Hour})
			root := rig.issueIn(t, "BETA", "The tree's root")
			target := pointerRaceChild(t, rig, "ALPHA", root, "ALPHA's part of the tree")
			uploadDocument(t, rig.handler, "/api/v1/issues/"+target, "plan.md", ":::plan_task{#build}\nBuild the part.\n:::\n")
			need := "dispatch://" + target + "/artifact/plan-md#b-build"
			race := write.prepare(t, rig, root, need)
			answered, backend := rig.asBeta(t, race.method, race.path, race.body)
			requireQueuedBehind(t, race.hold, backend, answered, race.what)
			makePrivate(t, race.hold.Tx, "ALPHA")
			expectRefusal(t, race.what+", whose need's target turned private under "+race.hold.Name,
				awaitAnswer(t, answered, race.what), http.StatusBadRequest, write.code, `"needs"`, need, "no document holds")
			if wrote := countRows(t, rig.database, race.written, race.args...); wrote != race.before {
				t.Fatalf("%s was refused and left %d rows of %q, want %d", race.what, wrote, race.written, race.before)
			}
		})
	}
}

func pointerRaceChild(t *testing.T, rig scopedRig, project, root, title string) string {
	t.Helper()
	return createdIssue(t, "create "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "parent": root, "spec": "# Spec", "force": true,
	})).Key
}

func pointerRaceNeed(need string) string {
	return ":::plan_task{#uses-build needs=\"" + need + "\"}\nUse the build.\n:::\n"
}
