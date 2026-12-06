package textcheck

import (
	"strings"
	"testing"
)

// Twelve cases of the operator guides each hold a few sentences that say what the code does, and
// the sentences they replaced gone from their text. Each text is read as prose (onOneLine, every
// marker), so a line break or a comment's `#` decides nothing. Each case names the code its
// sentences state:
//   - a role's model: a role of `roles` that names a `model` is launched on it, and any other role
//     on `@default` (daemon's workerSpawnSpec sets SpawnSpec.Model, sandbox's agentArgv);
//   - the daemon's controller: `controller: daemon` launches a pane of its own window under tmux
//     too (runtime/tmux's controllerWindow);
//   - a review bot's red: a CI settlement moves no phase and tells the worker of the issue's
//     phase, the owning architect and, before merging, the implementer, and nobody in
//     awaiting_children or a lingering tree (workflow's tellChecks); the implementer resolves the
//     bot threads the reviewer names, or with no reviewer each it fixed or declined
//     (roles/core/implementer.md), and the reviewer answers each bot thread
//     (roles/core/reviewer.md);
//   - a role's gh leases: every directory of a role's bundle holds the role's own App lease, and
//     only a controller's bundle holds read leases (appauth's GitHubCredential, mintBundle);
//   - a renamed repository's leases: a rename's old owner's directory holds the serving owner's
//     lease only where the App is not installed on that old owner, and the bundle's pairs route
//     the moved repository to the serving owner's directory (appauth's bundleDirs, cmd/legion's
//     ghConfigDirFor);
//   - a merged issue's wait: the merge moves it to verifying, whose Dispatch status is testing, and
//     it closes when its checks pass and nothing beneath it is in the workflow (workflow's
//     closeMerged, phaseStatus);
//   - a resumed session's model: every pod launch names `--model` (sandbox's agentArgv), and the
//     pinned Oh My Pi restores a saved model only for a launch that names none;
//   - the roles the boot gate refuses: an unset `smol` or `slow` takes the `default` role's model,
//     and a missing `default` is refused nowhere (probe.mjs's agentModels);
//   - a merged child's pod: a merged child that closes while its production check is still to
//     open or open keeps its pod past the close, each look's end suspends it, the next look's wake
//     makes it again and the check's close ends it (workflow's leave, endLookPending, closeCheck);
//   - a wake of a suspended agent: it starts a released one, and a retro after a close starts its
//     agent and the closed root's architect (workflow's retroWake);
//   - a repository with no webhook App: the daemon's own read of the issue's pull request brings in
//     an opened pull request, a head, its mergeability and a deciding review, and never a merge or
//     a CI settlement (daemon's readIssuePullRequest);
//   - drift that drains: an owner an issue pod lacks and a role's overlays open no update round,
//     and the issue's next pod carries them (runtime's DriftGhOwner, DriftRoleOverlays).
func TestTheOperatorGuidesSayWhatTheCodeDoes(t *testing.T) {
	const (
		runningLegion = "docs/site/src/content/docs/legion/running-legion.md"
		concepts      = "docs/site/src/content/docs/legion/concepts.md"
		usingLegion   = "docs/site/src/content/docs/legion/using-legion.md"
		kubernetes    = "docs/kubernetes.md"
		routeReadme   = "deploy/kubernetes/operator-route/README.md"
		daemonDesign  = ".dispatch/architecture/daemon.md"
	)
	type text struct {
		path       string
		want, gone []string
	}
	for _, tc := range []struct {
		name  string
		texts []text
	}{
		{
			name: "a role of roles that names a model runs on it",
			texts: []text{
				{path: runningLegion, want: []string{
					"A role of `roles` that names a `model` runs on that `model` in `legion.yaml`, in place of the `default` line.",
				}},
				{path: routeReadme, want: []string{
					"A role of `roles` that names a `model` runs on that `model` in `legion.yaml`, in place of the `default` line (`docs/deployment.md`, \"Roles the deployment defines\").",
				}},
				{
					path: kubernetes,
					want: []string{
						"A role of `roles` that names a `model` runs on that `model` in `legion.yaml`, in place of the `default` line.",
					},
					gone: []string{
						"A role of `roles` that names a `model` runs on it, and its line under `modelRoles` does not apply to it.",
						"and no line under `modelRoles` applies to it.",
					},
				},
			},
		},
		{
			name: "the daemon launches the controller under tmux too",
			texts: []text{
				{
					path: concepts,
					want: []string{"Under `controller: daemon` the daemon launches it and relaunches it when it dies, as a pod in the cluster or a pane under tmux."},
					gone: []string{"Under `controller: daemon` (Kubernetes only)"},
				},
				{
					path: runningLegion,
					want: []string{"Under `controller: daemon` the daemon launches it and keeps it running: as a pod in the cluster, or as a pane under `runtime: tmux`."},
					gone: []string{"or in the cluster, as a pod the daemon launches and keeps running (`controller: daemon`)."},
				},
				{
					path: "docs/site/src/content/docs/legion/troubleshooting.md",
					want: []string{"The daemon runs its own controller, as a pod in the cluster or a pane under tmux; reach it through Dispatch instead."},
					gone: []string{"The daemon runs its own controller as a pod;"},
				},
			},
		},
		{
			name: "an owner a pod lacks and a role's overlays drain, and no round opens for them",
			texts: []text{{
				path: runningLegion,
				want: []string{
					"each live issue pod keeps running without that directory: an owner the pod lacks is drift that drains, which opens no update round",
					"A mount added for it opens no update round and replaces no issue pod: a role's overlays are drift that drains",
				},
				gone: []string{
					"the daemon opens one update round over each live issue pod",
					"every live issue pod of the deployment is replaced",
				},
			}},
		},
		{
			name: "a review bot's red moves no phase",
			texts: []text{{
				path: runningLegion,
				want: []string{
					"A review bot's red is now CI like any other, and it moves no phase.",
					"The daemon names it to the worker of the issue's phase, to the architect that owns the issue and, before `merging`, to the implementer; in `awaiting_children`, or in a tree that lingers, it tells nobody.",
					"Where the task has a review step, the implementer resolves the threads the reviewer names as accepted; otherwise, each thread it fixed or declined.",
					"Where the task has a review step, the reviewer also answers each bot thread, and a finding it cannot accept becomes its own.",
				},
				gone: []string{
					"it sends the work back to the implementer",
					"which answers and resolves the bot's threads and pushes",
					"the reviewer adjudicates nothing of it and re-runs nothing",
				},
			}},
		},
		{
			name: "every directory of a role's bundle holds the role's own lease",
			texts: []text{{
				path: daemonDesign,
				want: []string{
					"Each directory of a role's bundle holds the lease of the role's App on the owner it is named for, with the role's permissions.",
					"A controller's bundle holds the read lease of the same owners.",
				},
				gone: []string{
					"every other owner the role's App is installed on keeps one read lease on its own installation",
					"the write lease for the role's own repository stands in two directories and no others",
				},
			}},
		},
		{
			name: "a resolving rename routes the moved repository and leaves each installed owner its own lease",
			texts: []text{{
				path: daemonDesign,
				want: []string{
					"A resolving pair changes where the moved repository is answered from.",
					"Where the role's App is not installed on the recorded owner, that owner's directory holds the lease of the owner serving the repository.",
					"Where the App is installed on both owners, each directory holds its own owner's lease.",
				},
				gone: []string{"the directory named for the recorded owner and the directory of the owner that serves that repository now hold one lease"},
			}},
		},
		{
			name: "a merged issue waits in verifying, with the status testing, until its checks and its tree let it close",
			texts: []text{{
				path: usingLegion,
				want: []string{
					"Once GitHub reports the pull request merged, the issue moves to `verifying`, with the status `testing`, and holds no slot.",
					"So a root with work still running beneath it waits there until the rest of its tree is done, and no child's finished work is cut off.",
				},
				gone: []string{
					"through the wait between its merge and its close",
					"A root whose tree is still running waits in `retro` until the last of it is done",
					"A root whose tree still runs stays here after its merge too, in the phase `merging`, until its close.",
					"A root whose tree still runs waits in the status `retro`, its phase `merging`",
				},
			}},
		},
		{
			name: "a resumed session runs the model its launch names",
			texts: []text{
				{
					path: routeReadme,
					want: []string{
						"An older model can leave all three once no role and no fallback chain names it.",
						"A resumed session does not need it, since each launch names its model with `--model`.",
					},
					gone: []string{"a resumed session restores its own model"},
				},
				{
					path: kubernetes,
					want: []string{
						"A resumed Oh My Pi session runs the model its launch names, not the one it last used.",
						"that drops a model a session last used fails none of its resumes.",
					},
					gone: []string{
						"A resumed session also restores the model it last used",
						"Keep the route unchanged across the copy below",
					},
				},
			},
		},
		{
			name: "the boot gate refuses an agent's unset role and no missing default",
			texts: []text{{
				path: runningLegion,
				want: []string{
					"The task agents Legion's prompts dispatch take the models of `review`, `oracle`, `deep`, `smol` and `slow`.",
					"The daemon refuses to boot when one of those roles has no model, or its model's key does not work.",
					"`smol` and `slow` left unset take the `default` role's model, which the daemon accepts.",
					"Nothing refuses a missing `default`. An Oh My Pi session whose role names no model then starts, silently, on one of Oh My Pi's built-in models.",
				},
				gone: []string{
					"and the rest the example names): the daemon refuses to boot when an agent's role has no model",
					"rather than let it run silently on another model",
				},
			}},
		},
		{
			name: "a merged child's pod goes and comes back with its production check's looks",
			texts: []text{
				{
					path: concepts,
					want: []string{"Where a merged child closes while its production check is still to open or open, the pod and its disk go when each look of the check ends, the next look's wake makes them again, and the check's close takes them for good; a retro after the close holds the pod until it ends."},
					gone: []string{"and the disk goes with it; a root's close", "the pod and its disk go when the check's first look ends.", "Where the close is the child's merge"},
				},
				{
					path: kubernetes,
					want: []string{"A spared claim holds the pod, so the effect is queued later: each look of the check that ends pending queues it, the check's close queues it again"},
					gone: []string{"that effect is queued only when the check's first look ends"},
				},
			},
		},
		{
			name: "a wake starts a released agent and the two a retro after a close needs",
			texts: []text{{
				path: kubernetes,
				want: []string{"a wake starts again only one suspended as `released` ([Idle release](#idle-release)), and, through a retro after a close, the agent of that retro and a closed tree root's architect that the close suspended"},
				gone: []string{"No wake acts on an agent that the daemon, the operator or the controller suspended"},
			}},
		},
		{
			name: "the daemon's own read of a pull request brings in no merge and no CI settlement",
			texts: []text{{
				path: "docs/site/src/content/docs/legion/troubleshooting.md",
				want: []string{
					"still brings in an opened pull request, a new head, the head's mergeability and merge state, and a deciding review.",
					"Nothing brings in a merge or a CI settlement, so an issue that waits on one of those does not move.",
				},
				gone: []string{"and nothing brings its pull requests' changes in, so its issues stand still"},
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, text := range tc.texts {
				prose := onOneLine(shippedText(t, text.path), true)
				for _, phrase := range text.want {
					if !strings.Contains(prose, phrase) {
						t.Errorf("%s omits %q", text.path, phrase)
					}
				}
				for _, phrase := range text.gone {
					if strings.Contains(prose, phrase) {
						t.Errorf("%s still says %q", text.path, phrase)
					}
				}
			}
		})
	}
}
