# Notes for the release workflow

The derivations and the history of `.github/workflows/release.yaml`, which points into this file.
Each `# why:` line of that workflow names the section below that holds the derivation or the
record its step, its job or its key rests on, and the sections stand in the order their comment
blocks stood in the workflow file. A value's own arithmetic stays beside the value, and a comment
inside a `run:` body stays beside its command, in the workflow file, or in the script its step
runs.
In the text moved here, "this workflow" refers to `.github/workflows/release.yaml`.

## What the push paths name beside the packages

Beside the packages' own manifests and directories, the push trigger's paths name five groups of
files, each with the comment that stood above it in this workflow:

- The tools module, the one module go.work uses outside the other paths here (packages/envoy/**
  holds packages/envoy/infra): its go.mod and go.sum take part in the versions legion builds with
  (tools/go.mod and tools/go.sum).
- The two plugins' shared prepack, which stages each one's skills and writes its notices
  (scripts/pi-plugin-prepack.sh).
- The notices each artifact ships: the bundles', the Go binaries' and the worker image's, and
  the Go archives' target list (scripts/third-party-notices.ts, scripts/go-third-party-notices.sh,
  scripts/assemble-third-party-notices.sh and .github/go-release-targets.json).
- The daemon API contract's two scripts: legion_build's stamp, pi_legion_build's number, and
  the worker image, which reads both (worker_image below; scripts/daemon-contract-order.sh and
  scripts/daemon-contract.sh).
- The worker image's remaining inputs (worker_image below; .omp-pin, .bun-version, .dockerignore
  and .github/workflows/worker-image.yaml).

## Why the workflow level permissions block is empty, and the stages a release waits for

Every job declares its own permissions; nothing runs under this
workflow-level default, so it stays empty rather than becoming an unreviewed grant to a job
added later with no block of its own.

Each package is built by a build job of its own and published by the one publish job. A build job
versions, installs, packs, builds and tests: it runs the dependencies' code and every third-party
module it links, so it holds no write scope and no secret, uploads what it made as an artifact,
and ends in a tripwire (`release-push.sh no-credential`) that fails when a credential is reachable
from it anyway. Each build job's names job, between it and publish, checks what that build hands
publish for private names with the deployment's term list, which no build job holds: the changelog
entries publish writes into the release's body, and claude_envoy_names the two plugins' packed
builds too.
A names job runs no dependency code, and publish runs a package's release only when its names job
succeeded. The publish job holds the credentials and runs no dependency code: only
release-push.sh, git, gh, jq, sha256sum, npm (view, and publish of a handed tarball) and the
pinned actions its steps use (actions/checkout, actions/setup-node, actions/download-artifact, actions/attest-build-provenance), with no cache restored (`cache-mode: none`) and the deploy key in the env
of the steps that push. release-push.sh handed checks what each build job handed over before
anything acts on it.

So a release waits for a runner five times: for the four build jobs together; for their names
jobs and the legion Dispatch-floor proof; for publish beside worker_image's build; for
worker_image_attest's attestation; and for
worker_image_release. Each stage holds what the one before it may not: publish cannot run in a
job that built what it publishes, a names job holds the term list no build job may, the image
build needs the plugin pair legion_build decides, and the attestation, which holds id-token and
attestations: write, cannot run in the job that ran the Dockerfile.

worker_image_release waits for worker_image_attest, then verifies the digest's attestation
before naming the image ("What names the worker image on the legion release", below).

Every job condition downstream of a skippable job uses `always()` and explicitly tests the result of every job whose outputs it reads.
The admitted results depend on the downstream contract; see [What names the worker image on the legion release](#what-names-the-worker-image-on-the-legion-release).
GitHub gives an `if:`
that calls no status function an implicit `success()`, false whenever any job upstream through
`needs`, at any distance, was skipped (actions/runner#491), so a condition reading a build's
`skip` output without `always()` never decides anything once some plugin job upstream skipped:
that is what skipped legion's publish job in the first run on the build/publish split (run
38822866387) while legion_build had cut a version. `always()` turns that gating off, so each such
condition tests the result of every job whose outputs it reads, else a skipped or failed job is
read through its empty outputs. check-release-credentials.sh rule 5 pins it.

## Why a run a newer one replaces loses nothing

Only one run at a time by design, and a pending run GitHub replaces with a newer one loses
nothing: each build releases every commit in its package's paths since that package's last tag,
not this run's commit alone, so the next run releases every commit a replaced run would have.

## What the version argument lists are, and the Envoy plugin's own

Each package's version arguments, after its tag prefix: the one list its build job's version
step passes to `release-push.sh version`, and that legion_build passes for the two Oh My Pi
plugins too, to decide the plugin pair it links. A step expands one unquoted on purpose: it is
the argument list, split on its spaces. release-bump.sh reads a --patch-path only when it is
also one of the paths after --.

The Envoy Oh My Pi plugin. The seed before the first pi-envoy-v* tag is the version line this
package continues, @sjawhar/pi-legion-envoy, which it was split from: its own name on npm holds
only a placeholder 0.0.0 until its first publish, so reading it would restart the line at 0.x.
scripts/pi-plugin-prepack.sh copies this plugin's skills into dist/skills, which every
Oh My Pi session loads as the plugin's skills, so a commit there releases whatever its type. Its
notices generator, the prepack itself with the module it runs to list the packages a tarball
bundles whole (scripts/bundled-dependencies.ts), and patches/ (the bundle inlines nats.js with
patches/nats@2.29.3.patch applied) are shipped build inputs too, so they get the same patch
release.

## The Legion plugin's version arguments

The Legion Oh My Pi plugin, seeded as the Envoy one is. scripts/pi-plugin-prepack.sh copies
into dist/skills each Legion skill a row of the role skill table names
(packages/pi-shared/src/role-skills.json), which a Legion pane's prompts load, so a commit
there releases whatever its type. The community skill packages the tarball
bundles whole are pinned in packages/pi-legion/package.json. Its notices generator, the prepack
itself with the module it runs to list those bundled packages (scripts/bundled-dependencies.ts),
and patches/ (the bundle inlines nats.js through envoy-client, with its patch applied) are
shipped build inputs too, so they get the same patch release.

## The Claude plugin's version arguments and the list they come from

The Claude Code plugin, @sjawhar/claude-envoy. Its build runs from
packages/claude-envoy/scripts/build-inputs.txt, the one statement of what can change this
plugin's bundles and its generated legion/ plugin, so the paths of `CLAUDE_ENVOY_VERSION_ARGS` are that list's, in this
order: this package, the workspace packages its bundles inline, pi-legion's agents and all of
skills/ (scripts/build.ts copies each role's Legion skills into legion/roles/<role>/legion/skills,
and this package's skills/ links into skills/), the notices generator and patches/ (the bundles
inline nats.js with patches/nats@2.29.3.patch applied). The community
skills each role's plugin copies come from the releases this package's manifest pins. Everything
after packages/claude-envoy/ is content the plugin ships rather than documentation, so a docs:
commit there still releases: each is a --patch-path. Before the first claude-envoy-v* tag,
nothing but npm's 0.0.0 placeholder had been published under this name, so --first-npm seeded
the line at 0.0.0 and the first release bumped from the whole history. Since that tag, the
newest claude-envoy-v* tag is the previous release and --first-npm is not read.

## The Go legion's version arguments and the command that prints its envoy packages

The Go `legion`. The binary embeds its prompts (`internal/prompts/roles`), so a docs:
commit there still releases. The notices scripts and the target list are runtime inputs of the
release archives and worker image, so any change to one needs a new tag rather than a CI-only
rebuild. The envoy packages of `LEGION_VERSION_ARGS` are every package `go list -deps ./cmd/legion` reaches
through the module's `replace` on ../envoy, public and internal, so a change to any of them
changes the binary and must release one, and the envoy module's own go.mod and go.sum decide
which versions of their dependencies it links. The build runs in the workspace the root go.work
binds (`go env GOWORK` in packages/daemon names it, and release.yaml sets no GOWORK), so its go,
godebug, use and replace lines set what the binary builds with: one `godebug` line added to it
changed the binary's default GODEBUG and its bytes. go.work and go.work.sum are in the list for
that. The list is written here by hand; this is the command that prints its envoy packages, to be
run from packages/daemon, once for each target .github/go-release-targets.json lists (a file a
build constraint keeps to one target links its imports into that target's binary alone), whenever
what the binary links moves:
  CGO_ENABLED=0 GOOS=<os> GOARCH=<arch> go list -deps ./cmd/legion | grep '^github.com/sjawhar/envoy' |
    sed 's#^github.com/sjawhar/envoy#packages/envoy#' | sort
Two checks cover the paths the daemon build reads. packages/daemon/cmd/legion/release_list_test.go
(TestTheReleaseListNamesWhatLegionIsBuiltFrom, in daemon-go) runs that command for each target
and fails naming each package the list misses, with the targets that link it, or that no target
links any longer. It fails too naming each module file the build reads that no listed path
covers: the go.mod of each first-party module it links, and go.work. ci.yaml's lint job holds the
list to what the release builds legion from (.github/scripts/check-legion-release-paths.sh) on
every change from which Bazel reaches the targets of its go_notices step gate (the `lint/go-notices`
pattern set in `.github/ci/configurations.json`), and runs it after the go-notices restore of the module
cache: it reads the step that
expands LEGION_VERSION_ARGS as GitHub Actions runs it, the paths release-push.sh parses out of it,
and the files git reads them as, so it also holds go.work, the release scripts and the target list,
which no `go list` names. The check's header says which program it asks each question of, and
what it fails on.

The list also includes `tools/moves/cmd/` and `tools/moves/internal/`, beside the `tools/go.mod` and `tools/go.sum` it holds because the root go.work uses `./tools`.
The worker image compiles `legion-carry` from those paths and those module files, though the daemon binary does not link it.
A tools-only fix must release a new legion version so `worker_image_release` names its image on a release and the pin route can deliver it.
No check verifies that `LEGION_VERSION_ARGS` covers the carry's source files.
When the carry build gains an input, add it to that list by hand.
`.github/ci-notes/ci-job-worker-image.md`, "Why the worker image reads the tools module", records the exclusions, what is not an input, the checks of the image target and release push paths, and the carry's dependency and embed reading.

## Why GOPROXY falls through to direct

A `|` between proxy entries makes a go command fall through to the next source after ANY error,
where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
proxy.golang.org reset a download mid-stream and turned a Go lane red on a module whose hash
go.sum already holds (sjawhar/legion#2512); with `|direct` the command fetches the same bytes
straight from the source and checks them against go.sum, so this is a second path, not a weaker
check.

## Why the ref job, and not github.ref, decides main

The jobs that release, publish or deploy run only on main, and one bash test decides what main is:
`[ "$GITHUB_REF" = refs/heads/main ]`. release.yaml runs it as the first step of each build job
and of publish, before the checkout. Off main every build job fails there, so no publish step
that waits on a build runs; the worker-image jobs wait on legion_build's success. The other
workflows run it in a `ref` job,
whose verdict each such job reads as `needs.ref.outputs.main == 'true'`. An `if:` cannot make
that test itself. GitHub compares
strings in an expression ignoring case (docs.github.com, "Evaluate expressions in workflows and
actions", Operators), and `startsWith`, `endsWith` and `contains` do too, so
`github.ref == 'refs/heads/main'` is also true on a branch named `Main` or `MAIN`.

GitHub keeps such a branch beside `main` as a branch of its own, no ruleset of this repository
covers it, and a workflow_dispatch runs on it: measured on a scratch repository on 2026-11-21,
where a job behind that `if:` ran in a push run and in a dispatched run on `Main` while `main`
stood at another commit. GitHub itself compares the ref exactly elsewhere, measured the same day:
`on.push.branches: [main]` starts no run on a push to `Main`, so only a dispatch reaches these
jobs; two branches whose names differ only in case get two concurrency groups from a group keyed
on `github.ref`, and two Actions cache scopes; and `gh attestation verify` refused an archive
attested on main when asked for `refs/heads/Main`, so a deployment's check, which asks for
`refs/heads/main`, refuses an attestation made on `Main`. The npm publishes and the GitHub
releases and tags check nothing of the kind; the listener's `latest` step alone also checks that
its commit is on main. The `github.ref` comparisons that stay, in cache conditions
(setup-bun's `no-cache`, `.github/workflows/worker-image.yaml#cache-to`, the `restore-keys` lines)
still take `Main` for main. On `Main`, `no-cache` and
`cache-to` write only `Main`'s own cache scope, and the `restore-keys` lines write nothing and only
restore less.

`github.ref_protected` would answer only while the rulesets protect `main` and no branch named
`Main`, which a settings change outside this tree can alter. A `ref` job holds no permission
and checks nothing out, so it runs no code of this repository, and its `timeout-minutes` of 5
bounds a lost runner only. It is a job of its own, since a job's outputs are read when the job ends,
after every step of it. release-envoy-listener.yaml, release-envoy-infra.yaml, docs-pages.yaml and
dispatch-grant-backfill.yaml keep their `ref` job.

## What legion_build releases and why it holds no credential

The Go `legion`: linux and darwin archives of the binary, which embeds its role prompts, with
its THIRD_PARTY_NOTICES, on a legion-v* tag of the commit the run checked out. Nothing is
committed: a Go module carries no version file, so the tag alone records the version, and
`legion version` names it. Only main releases one: a workflow_dispatch from another branch fails
this job.

Each of the four build jobs (`legion_build`, `pi_envoy_build`, `pi_legion_build` and
`claude_envoy_build`) declares `contents: read` alone: it is for the checkout, and nothing in
any build job writes to the repository, a registry or a release.

legion_build versions, builds and smoke-tests the archives and hands them to publish as an
artifact. It runs the module's code and every third-party module it links, so it holds no write
scope and no secret: whatever that code does to this VM (a planted binary on the path, an
environment variable for later steps, the runner's memory) never meets the deploy key, the write
token or the OIDC token, which publish holds on a VM of its own.

## Why legion_build reads the tags before setup-go

First, before setup-go: no dependency code has run and no cache has been restored when the
tags are read. release-push.sh version releases again a tag an earlier attempt pushed for
this commit (`tagged`, which refuses a tag that is not legion-vX.Y.Z; publish's "legion: Tag
release" accepts its own tag at this commit and its "legion: Create GitHub release" reuses a
published release and publishes a draft one), and otherwise bumps from the newest legion-v*
tag over the paths $LEGION_VERSION_ARGS names (the workflow's `env:` says why each is there).

## Why legion_build resolves the plugin pair before setup-go

Also before setup-go, so no dependency code has run yet either: the plugin pair this legion
links, which the smoke test checks and the worker image installs. For each Oh My Pi plugin
it is the version that plugin's build job releases in this run, decided from the same tags
and the same arguments as that job's own version step, or, when the plugin has nothing to
release, the version of its newest tag, which npm carries: a release commits nothing, so
the committed manifest records no release and the tags alone say what was published. The
workflow's one concurrency group keeps one run of main at a time, so no other run moves a
tag between this step and the plugins' build jobs. publish's "legion: Check the linked
plugin pair" refuses to release this legion unless npm then carries exactly this pair.

## How legion_build stamps the contract order

The checkout fetches every commit and tag, without the file versions of older commits, so
`daemon-contract-order.sh --stamp HEAD` can read main's merge order before dependency code runs:
fetch-depth 0 fetches every branch into refs/remotes/origin, so refs/remotes/origin/main, the main
the script reads, is there, and the stamp is read before setup-go, as the tags are. The build
links that stamp into the archive; .github/scripts/release-build-legion.sh refuses to build
without one and says why.
The smoke test checks the version, commit and linked plugins, then holds `legion version
--contracts` line by line to the stamp: `contract` L plus the stamp's count of ids, L the
greatest number of packages/contracts/fixtures/daemon-api/released-contracts.json; `order
stamped`, even with no entries (the stamp `v1:`); and each id of the stamp in its order, the
k-th numbered L + k and followed by its slug. An unstamped archive reports `order id`, so it
fails the smoke test even where its ids fall in the stamp's order.

## What the legion build writes and why it is static

CGO_ENABLED=0: a static binary, as the worker image builds it, so a linux archive runs on any
distribution. One archive per target .github/go-release-targets.json lists (the pull
request's notices check reads the same list), each holding one top-level directory,
`legion-<os>-<arch>`, with `legion` and THIRD_PARTY_NOTICES in it: mise's github backend
strips that one directory, leaving the binary. THIRD_PARTY_NOTICES is the license of every
Go module that target's binary compiles in (scripts/go-third-party-notices.sh, run with the
build's own GOOS, GOARCH and CGO_ENABLED), and fails the build when one cannot be determined.
publish writes SHA256SUMS over the archives it accepts.

## What legion_names checks

legion_names uses .github/actions/private-names-release-notes on the rendered changelog if
legion_build produced one. It has its own job so the term list never reaches the build.
The publish steps for Legion require it to succeed. pi_envoy_names and pi_legion_names run the
same check over the changelog entries pi_envoy_build and pi_legion_build rendered, and
publish's steps for each of those packages require its names job to succeed.

## What pi_envoy_build hands to publish

The Envoy Oh My Pi plugin, @sjawhar/pi-envoy. pi_envoy_build versions it, installs the
workspace and packs it (the dependencies' code, so no write scope and no secret), and hands the
tarball to publish, which publishes those bytes to npm, tags the release and creates the
GitHub release. Nothing is committed: the tag records the version.

## Why only main publishes a plugin

Only main publishes: a workflow_dispatch from another branch fails this job and publish, so
no branch build ever reaches npm or moves `latest` (CONTRIBUTING.md, "Deploys come only from
main"). A workflow_dispatch on main runs it as a push does.

## Why pi_envoy_build reads the tags before setup-bun, and what a re-run releases

First, before setup-bun: no dependency code has run and no cache has been restored when the
tags are read. A re-run after publish's "pi-envoy: Push tag" pushed the tag checks out this
same commit with that tag on it, where the range would be empty and skip the release it
never finished; release-push.sh version releases that tag again instead (`tagged`), and
every publish step is safe to repeat: npm reuses a published version, `release-push.sh
release` reuses a published release and publishes a draft one, and `tag` accepts its own
tag on this commit. Otherwise it bumps from the newest pi-envoy-v* tag over the paths
$PI_ENVOY_VERSION_ARGS names (the workflow's `env:` says why each is there).

## What the Envoy plugin's changelog step renders

This release's own changelog entries, which publish writes into the GitHub release's body.
A fragment stays under packages/pi-envoy/.changes/unreleased/ after the release that ships
it, so fold-notes renders the ones this release's own commits first added, which are the
ones its tag will hold. A release no fragment belongs to renders no file, and the `notes`
line fold-notes prints says which of the two it was, since publish cannot look into the
artifact before it downloads it. legion_build's step of the same name renders legion's the same
way: the fragments under packages/daemon/.changes/unreleased/ that this release's own commits
first added, and the same `notes` line says whether there were any.

## Why the packed tarball's repository url is checked in the build jobs

Read repository.url back out of the tarball the publish job will hand npm, not out of the
working tree: npm refuses a publish with provenance whose url is not the publishing
repository's, and this catches that here rather than in the job holding the credentials.
pi_legion_build's step of the same name is pi_envoy_build's check, over that package's
tarball: the packed manifest, which is what npm verifies the provenance against, must name the
publishing repository. Before that, pi_legion_build rewrites its manifest's repository.url as
pi_envoy_build does, for the reason .github/scripts/release-pi-envoy-manifest-repository.sh
gives; this job's tree is discarded, so the committed manifest keeps its repository.

## Why pi_legion_build reads the tags before setup-bun

First, before setup-bun, as pi_envoy_build's version step is, and releasing again a tag
an earlier attempt pushed for this commit as that step does, over the paths
$PI_LEGION_VERSION_ARGS names (the workflow's `env:` says why each is there).

## Why pi_legion_build writes the contract number

The committed manifest declares no contract number: the pack writes the one of this tree
(scripts/daemon-contract.sh), which the prepack's bundle inlines with the rest of the
manifest, as it writes the version.

## What the Legion plugin's changelog step renders

This release's own changelog entries, as in pi_envoy_build and for the reasons given
there: the fragments this release's own commits first added, and the `notes` line
fold-notes prints says whether there were any.

## What claude_envoy_build packs and why it builds the plugin first

The Claude Code plugin, @sjawhar/claude-envoy, built and published as the two Oh My Pi plugins
are. The difference is what it packs: the plugin's own tree carries no built file, so this job
builds dist/ and legion/ with packages/claude-envoy/scripts/verify-build.sh — the one
statement of what the published plugin must hold, which ci.yaml runs on every pull request —
puts that checked build into the checkout and packs it with the rest of the package.
It also packs the Codex CLI plugin, @sjawhar/codex-envoy, from that same checked
dist/ and at the same version: the two hosts' plugin rules cannot both hold in one package
(packages/claude-envoy/scripts/build.ts, CODEX_SOURCES), so the Codex one is a package of its
own, built from the same source and released with this one.
.claude-plugin/marketplace.json names this package as an `npm` source with the range
`>=1.0.0`, so Claude Code installs the newest release and never the 0.0.0 placeholder that
`latest` points at until the first one.

## Why claude_envoy_build reads the tags before setup-bun

First, before setup-bun, as pi_envoy_build's version step is, and releasing again a tag
an earlier attempt pushed for this commit as that step does, over the paths
$CLAUDE_ENVOY_VERSION_ARGS names (the workflow's `env:` says why each is there).

## What the Claude plugin's changelog step renders

This release's own changelog entries, as in pi_envoy_build and for the reasons given
there: the fragments this release's own commits first added, and the `notes` line
fold-notes prints says whether there were any.

## What the Claude plugin's build and pack step checks

What it builds and checks: packages/claude-envoy/scripts/verify-build.sh, which builds the
plugin twice into scratch directories outside the checkout, compares the two byte for
byte and packs it into the tar `release-push.sh check-built` then checks member by member.
The private-name check of the build is claude_envoy_names's, below.

## Where the Claude plugin's checked build is put

What it writes: release-push.sh extract-built. The package tracks neither directory, so
this is what puts the checked build where `bun pm pack` finds it.

## What the Claude plugin's pack step puts in the tarball

package.json's "files" decides what is packed, not git, so the build's two directories go
in even though .gitignore names them. The pack runs the package's prepack and postpack
(packages/claude-envoy/scripts/pack-skills.sh): `skills/<name>` is a link into the
repository's skills/, which bun packs as nothing at all, so the prepack replaces each
link with the skill's files and the postpack puts the links back.

## What the Codex plugin's build and pack step builds

The Codex plugin's package, built from the checked dist/ the "Pack plugin" step packed rather than
bundled again, with the manifests and skills of this tree (scripts/build.ts --codex-out).
It is written outside the checkout, as every build here is.

## What claude_envoy_names checks, and why it is a job of its own

The private-name checks of what claude_envoy_build hands publish: the plugin it packed, over
the tarball publish will hand npm (its dist/ and legion/, the very bytes verify-build.sh tarred
and extract-built put into the package before the pack), and the changelog entries it rendered,
as legion_names says, and, in its last step, the Codex plugin's whole tarball. A job of its own,
because the check reads the deployment's term list
(PRIVATE_NAME_TERMS) and no build job holds it: this one checks out the .github cone and runs
.github/actions/private-names-packed-plugin, which downloads each tarball, lays out the files it
checks at their repository path under a directory of its own, and runs the check with
that directory as the scan root, and .github/actions/private-names-release-notes when the
release rendered entries, and no dependency code (.github/scripts/check-release-credentials.sh
reads the actions' steps). The check fails a push's run without the list. publish needs this
job, and its claude-envoy steps run only when it succeeded.

## Why the jobs that read a secret run on the release Environment

DEPLOY_KEY and PRIVATE_NAME_TERMS are secrets of the `release` GitHub Environment, not of the repository, and the Environment's branch policy admits runs from main alone.
A push or a dispatched run of any other branch runs that branch's own workflow files, and a pull request's jobs run its own, so a repository secret could be printed by any change that edits a workflow before a person reviews it; an Environment secret reaches a job only when the run is on main, whose workflow files came through review and the merge queue.
Each names and publish job that reads a stored secret names `environment: release` itself, with `deployment: false`.
The names jobs call the scanner action from their own steps: an Environment secret resolves to an empty string in a reusable workflow if the caller does not pass it.
The Environment and its branch policy are repository settings.

## What the publish job runs, and why one job publishes all four packages

Publishes what the four build jobs made, in one job for all four packages, so their release
waits for a runner once: pi-envoy, pi-legion, claude-envoy, then legion, which links the two
Oh My Pi plugins and so goes only once both are on npm. It runs no bun, no node, no Go,
nothing a build job made and no scripts/
program, only release-push.sh, git, gh, jq, sha256sum, npm (view, and publish of a handed
tarball) and the pinned actions its steps use (actions/checkout, actions/setup-node, actions/download-artifact, actions/attest-build-provenance), so the scopes and the deploy key it holds never meet the
code the build jobs ran. release-push.sh itself also runs yq and jq to read the floor pin and validate an existing floor asset, curl, tar and one binary of its own:
the gitleaks release it fetches and holds to a pinned sha256, which runs this repository's
private-name rules (.github/private-names.toml, from this checkout)
over every write this job's steps make to a public repository and refuses the write when they match. That
binary reads what is about to be published and nothing else, and it is a pinned upstream
release, not code from a build job.
The first protected write downloads the archive to the job's runner temp directory, through
.github/scripts/ci-retry.sh's retry_fetch: five attempts, each bounded at 60 s, and any failure,
a connection reset included, starts the next.
Later writes in that job copy and verify those same pinned archive bytes before running the scan.
No archive comes from another job or an Actions cache.
If the script cannot read the archive or verify its pinned digest, it refuses the write.
It runs on main even when nothing releases: its pair_ok output decides
whether worker_image_attest attests the image, and each step decides for its own package.
Its outputs are pair_ok, whether pi-envoy and pi-legion each published or had nothing to release
in this run, and version and tag, the legion release this run made, empty unless legion released
in this run.

A package's first step runs when its build released and its names job succeeded, and each later
step when the one before it in the same package succeeded (`steps.<id>.outcome`, under
`!cancelled()`). So a private name in a package's changelog entries, or a failed step, stops
the rest of its own package and no other: one package's failure never holds back another
whose build released (legion, which links the two Oh My Pi plugins, waits for both, and
codex-envoy waits for claude_envoy_names too, as below). Each
package starts from the run's commit (`git checkout --force --detach
"$GITHUB_SHA"` and `git clean -ffdx`, in its hand-over check), and nothing of a release is
committed: `release-push.sh tag` tags $GITHUB_SHA itself, which main already holds, and
`tagged` finds a tag only on HEAD. So no package's steps move main, and a re-run of this job
reads the same tags its first attempt pushed.

The checkout fetches every tag for release-push.sh and for legion's existing-tag check, and
leaves no credential in the checkout: the deploy key reaches the push steps alone. Each
downloaded artifact (tarball and rendered changelog entries) goes under $RUNNER_TEMP, outside
the checkout, so no package's reset of the checkout removes it and no git command sees it.
Each npm publish is handed the build job's .tgz directly, never a repack here, so no package
script (prepack) runs in this job.

## Why the publish job holds each of its scopes

contents: write creates the GitHub releases (`release-push.sh release`, in each "Create GitHub release" step); id-token: write
is the OIDC token npm trusted publishing exchanges for the publish credential (the registry
records `trustedPublisher: github` for each plugin; no NPM_TOKEN is set), which also signs npm
provenance (`npm publish --provenance`) and is the Sigstore signing certificate's token for
the legion archives' provenance attestation, which attestations: write stores. The tag pushes
use the deploy key, held only by the env of each plugin's "Push tag" step and of legion's
"Tag release", which pushes its own tag, not any scope.

## What the Envoy plugin's hand-over check refuses

pi_envoy_build chooses the tarball's bytes, and hands over only it and the version. This
step puts the checkout back on the run's commit, then names the tarball itself, from that
version and the committed manifest's name (Bun names a scoped tarball
sjawhar-pi-legion-1.2.3.tgz); release-push.sh handed refuses a version that is not X.Y.Z and
an artifact that is not exactly that one regular file, and prints the tag. The "pi-envoy: Publish to npm" and "pi-envoy: Create GitHub release" steps
take the name's stem and spell the `.tgz` themselves, so each reads as the publish of a
tarball (check-release-credentials.sh allows `npm publish` of nothing else).

## Why the deploy key reaches the Envoy plugin's tag push alone

The deploy key reaches this step alone of this package's. release-push.sh push-tag writes
it to a directory of its own, pushes over SSH to GitHub's pinned host keys, and removes the
key again. The tag goes before the release, the "pi-envoy: Create GitHub release" step, which verifies it on GitHub; the tag is
all this package puts in the repository.

## How the Envoy plugin's changelog reaches the release body

pi_envoy_build's entries become the release body's one "## Changelog" section, below the
notes `release-push.sh release` generated for it. release-section replaces a section that
heading already holds, and says there why the write is a replace and not an append. The
artifact holds the one file fold-notes wrote, under the name the build job gave it.

## Why the Claude plugin is not part of the plugin pair

claude-envoy: what claude_envoy_build packed, published as the two Oh My Pi plugins, pi-envoy and pi-legion,
are. It is not part of the plugin pair the "Check the plugin pair npm carries" step decides: that pair is the two Oh My Pi plugins the
Go `legion` links and the worker image installs, and neither the binary nor the image
reads this one, which Claude Code installs for itself from the marketplace. So a run whose
steps for this plugin fail still releases legion, in the steps after them. This job does
need claude_envoy_build, as it needs every build job, so a legion release waits for that
build to finish, whatever it decided; and it needs claude_envoy_names, whose private-name
check of the packed plugin must pass before the plugin is published.

## What the publish job does with the Codex plugin

codex-envoy: the Codex CLI plugin claude_envoy_build packed beside claude-envoy, from the
same build and at the same version, published to npm on its own name and tagged with
claude-envoy's tag alone. npm's trusted publishing cannot create a package, so until an
owner of the @sjawhar scope has published the name once by hand and named this workflow
its trusted publisher, this step says so and publishes nothing; any other failure of the
registry read is an error. Like claude-envoy's steps, none of these gates the legion
release, the "legion:" steps. Its first step, the Codex tarball's download, waits for
claude_envoy_names and for the outcome of that job's Codex scan step, so a Claude finding stops
both packages and a Codex finding the Codex package alone.

## What the plugin pair check decides

The plugin pair npm carries for this run, which legion links and the worker image installs:
for each Oh My Pi plugin, the version its build released when "Create GitHub release", the
step that publishes its package, succeeded, or, when its build had nothing to release, the
version of its newest tag, which npm carries: a release commits nothing, so the committed
manifest records no release and the tags alone say what was published. ok=true only when
both plugins are in one of those states; otherwise legion is not released and
worker_image_attest does not attest the image on main, so neither links a plugin version
npm lacks.

In that step, pair_released <build result> <skip> <release outcome> <released version>: succeeds when npm
carries a version of the package for this run, and sets `released` to the version its release
published, or to nothing when it released nothing in this run; it fails when its release did
not publish, and the package's member is then nothing. This step's own dispatch is which of
the three a run is in; release-push.sh pair-version <tag prefix> turns that answer into a
version, reading the newest tag for a package that released nothing in this run. Each
pair-version call is written where its version is resolved rather than inside the function,
so both read as runs this step waits for (dispatch://INFRA-1545, round 37).

## Why legion is released only once both plugins are on npm

legion: what legion_build built and smoke-tested, once legion_names found no private name in
its changelog entries. It goes only once both plugins it links are on npm, and this first
step refuses archives that link any pair but the one npm now carries: the binary installs
that pair from npm on a stale-plugin relaunch.

## The Dispatch floor gates only the legion release

`legion_floor` calls `.github/workflows/ci-job-plugin-pack.yaml` with `job: dispatch-floor` when `legion_build` has a release to publish.
The checkout and daemon driver are the release run's exact commit, not a previous pull request's head or a recorded CI verdict.
This call runs the positive named proof only.
CI also runs its old-daemon control.
The proof uses GitHub's current `job.check_run_id` and server, repository and run contexts to keep its exact job URL.
The numeric ID is required.
There is no jobs-list API read or guessed job ID.
`legion_floor` declares only `contents: read` and passes no `ci-ok-changes`, so the job's ci-ok report step skips.
The release call needs no new token scope, secret or write grant.

The `publish` job still runs under `always()` and each plugin keeps its own existing conditions.
Only `legion_pair` requires `legion_floor.result == 'success'`.
The proof hands over only its successful job URL through the reusable workflow's `job` output.
The archives then follow their existing hand-over, tag, attestation and release chain.
After the GitHub release is published, its step runs `release-push.sh dispatch-floor <tag> <job-url>` to write `dispatch-floor.json`.
When first uploaded, the file records that release commit's pin and the proof-job output.
The step uploads it through the `add-asset` command.
The yq read completes before jq runs, so a failed pin read stops publication even if it printed partial output.
Its three flat string fields are `tag`, `commit` and `job`; the first two come from `.github/dispatch-floor.yaml`, and the last is the exact successful proof job URL retained from its first publication.
It is metadata, not a new attestation subject.
The helper never overwrites an asset of that name.
On `add-asset` exit 3, it downloads the existing asset and requires its flat `tag` and `commit` strings to equal the current pin, and its `job` string to be a canonical `https://github.com/<repository>/actions/runs/<numeric>/job/<numeric>` URL for `GITHUB_REPOSITORY`.
A matching record succeeds and keeps the first asset's bytes and proof URL, even when a whole-run rerun supplies a different successful proof job URL.
Another pin, invalid JSON or proof metadata, a failed download or any other upload error fails without replacement.

`.github/scripts/workflow-expressions.test.sh` holds this gate in pull-request CI, where no publisher can run.
It reads `publish`'s committed conditions as data and evaluates them for a floor result of success, failure, cancelled and skipped, with every other prerequisite eligible.
Only success admits `legion_pair`, the steps after it, `publish`'s `version` and `tag` outputs, and `worker_image_release`.
A copy of the workflow without the floor term must fail the same refusal check.
The first release that holds a change shows its `dispatch-floor.json`; no release is run to make the floor fail.

The pin file forbids raising the floor until the production pin mover enforces `dispatch-floor.json`.
Changing that file is a patch input of the legion release, not a second version selector.

## What legion's hand-over check refuses, and where SHA256SUMS is written

legion_build chooses the archives' bytes, and hands over only them and the version. This
step puts the checkout back on the run's commit, then names the archives itself, from that
version and that commit's target list, which it reads through `release-push.sh legion-targets`;
release-push.sh handed refuses a version that is not X.Y.Z and an artifact that is not exactly
those archives, each a regular file, and prints the tag. SHA256SUMS is then written over them,
and the tag and the explicit lists go to the steps after it, from "legion: Tag release" on.

The step runs release-push.sh twice, as `legion-targets` and as `handed` (main's #5206 added the
first), so its arithmetic charge is 111 minutes, the whole minute above 2 x 3325 = 6650 s
(#the-release-jobs-budgets), fitted inside the job with STEP_TIMEOUT_MINUTES equal to the step's key.

## Why the deploy key reaches legion's tag step alone

The only legion step that holds the deploy key. release-push.sh push-tag writes it to a
directory of its own, pushes the tag over SSH to GitHub's pinned host keys, and removes the
key again. The tag names $GITHUB_SHA, the commit legion_build built, which is what every
package of this job checks out and tags.

## What the archives' attestation is for and how a consumer verifies it

Build provenance for the archives a mise pin installs, which the "legion: Create GitHub release" step uploads
exactly, so a downloaded asset is checked against a run of this workflow on main rather than
against SHA256SUMS, which sits in the same mutable release. `--repo` alone accepts an
archive any workflow of this repository attested, so the check pins the signer as
docs/kubernetes.md ("Pin by digest, never by tag") does:
  gh attestation verify `legion-<os>-<arch>.tar.gz` --repo cybermonklabs/legion \
    --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release.yaml@refs/heads/main \
    --source-ref refs/heads/main --deny-self-hosted-runners
and adds `--source-digest <the legion-v<version> tag's commit>` to pin the commit as well.
It runs after "legion: Tag release", so a run whose tag step refuses (the tag already names
another commit) leaves no attestation for archives no release carries.

## What legion's GitHub release step does on a re-run

`.github/scripts/release-push.sh#release)`: creates the release, reuses a published one, or publishes a draft an
earlier attempt left, with the files the "legion: Check build's archives and write SHA256SUMS" step listed. Its
version and tag are the job's outputs, which worker_image_release names the worker image on.

## What the worker image build is given and what it pushes

The worker image of this run's commit. This first call of worker-image.yaml builds it with the
plugin pair legion_build decided, labels it with the legion version legion_build decided (`legion_version`; empty when
legion_build has nothing to release, which leaves the label `sha-<short>`) and pushes its
sha- tag only (`skip_attest`): worker_image_attest attests a digest this call built and pushed,
and worker_image_release tags it with that version and names it on the legion release once
publish released it and its attestation verifies. Where the tag already exists, the call keeps
or replaces its image under the rule in
.github/ci-notes/ci-job-worker-image.md#why-the-build-keeps-the-image-its-commits-tag-already-names.

## Why the worker image call declares every scope worker-image.yaml names

No `secrets:`: the called workflow reads the cache secrets only in the Bazel steps of ci.yaml's
calls, which pass the three cache secrets by name and which this call skips, and otherwise
reads only GITHUB_TOKEN, which it receives automatically; `inherit` would hand every secret the
run can read to a job that runs a PR-authored Dockerfile. This job's permissions must cover
every scope `.github/workflows/worker-image.yaml#permissions:` blocks declare, even for the
`attest` job this call skips: its workflow-level
block, which applies to the build (packages: write, actions: read and checks: write for the
ci-ok report its build receives on ci.yaml's merge-group and daily calls,
.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-and-the-daily-full-run, id-token:
write for the Bazel cache of those calls' Bazel steps,
.github/ci-notes/ci-caches.md#the-remote-cache, and attestations:
read for its kept step's read of the image's attestations on a release build), and the block its `attest` job
declares for itself (id-token and attestations: write, for the image's GitHub attestation).
worker_image_release needs contents: write for `gh release edit`, which writes the release note.
It needs packages: write for the legion version tag on ghcr.io.

## Why the image attestation is a second call of worker-image.yaml

The worker image's GitHub attestation: a second call of worker-image.yaml, whose attest job
attests the digest worker_image gave (`attest_digest`; its build job then skips). It stays in
worker-image.yaml, whose file the consumers' `gh attestation verify --cert-identity` names
(docs/kubernetes.md, "Pin by digest, never by tag"), and it holds id-token and attestations:
write, so it cannot run in the job that ran the Dockerfile. It waits on publish so an image
worker_image built is attested on main only once both plugins it links are on npm: on main it
attests only when publish's pair_ok says so of the pair legion_build decided, which that image
links. That condition is the `skip_attest` input rather than this job's `if:`, because
check-image-trigger-paths.sh reads the `if:` of a job calling worker-image.yaml as an image gate
and refuses one that tests another job's outputs or the ref.
The call also sets `skip_attest` when worker_image's `kept` output is `true`: it attests nothing when the build call kept an image.
When the build call kept an image, the attest-only call's build and attest jobs both skip, so the call reports `skipped`.
worker_image_release admits that result only together with worker_image's `kept=true`, then verifies the kept digest before tagging or naming it.
The rule is in .github/ci-notes/ci-job-worker-image.md#why-the-build-keeps-the-image-its-commits-tag-already-names.

This call needs the same scopes as worker_image.
The grant must cover every permissions block in worker-image.yaml, including the build job that this call skips.

## Why the attest call is handed the image repository

The image repository the attestation names. worker-image.yaml derives it from
$GITHUB_REPOSITORY in its build job, which this call skips (attest_digest), and its attest
job holds id-token and attestations: write, so it runs no script to derive it for itself.
The build-only call, the worker_image job, reported the pushed or kept image's repository as its `image` output, so
this call hands that value back: both calls name one image, whatever the repository is
called.

## What names the worker image on the legion release

Names the worker image on the legion release this run made: tags the image's digest with the
legion version on ghcr.io, so a version tag still means "released", and writes the digest
reference into the release notes. It runs when legion released in this run, even when a later
package in publish failed, and only when worker_image succeeded and worker_image_attest either
succeeded or reported `skipped` together with worker_image's `kept=true`.
Its `if:` uses `always()`, so a job skipped upstream does not skip it, and tests the allowed results of each job it needs.
A failed or cancelled worker_image_attest call names no version, even with `kept=true`.
A skipped call without `kept=true` also names no version.
The section "Why the workflow level permissions block is empty, and the stages a release waits for" describes those prerequisite checks.

An admitted call is no proof that an attestation exists: a `skipped` call admitted with `kept=true`
ran no attest job, since `skip_attest` skipped it.
The job's "Verify the image's attestation" step refuses a digest without a passing attestation, whether the call attested nothing because it kept the image or because its plugin pair did not publish.
After the registry login and before the steps that tag and name the image, it runs the consumers' `gh attestation verify`
(docs/kubernetes.md, "Pin by digest, never by tag") over the digest worker_image gave: the
attestation must name worker-image.yaml at `refs/heads/main` as its signer, `refs/heads/main` as
its source ref and this run's commit as its source digest, from a GitHub-hosted runner. A digest
with no such attestation fails that step, and the steps after it, which carry no `if:`, do not
run, so no version tag and no release section names it. `attestations: read` is the scope that
read takes. release-push.test.sh reads the job's `needs`, its `if:` and its steps out of this
workflow and runs the verify step against a stub gh.

It runs no build and no dependency code, only the runner's own `docker buildx imagetools`,
release-push.sh, gh and the pinned login action, so the scopes it holds never meet the
Dockerfile worker_image ran.
The job restores no cache because it holds a credential.

## Why worker_image_release checks the run's commit out

For release-push.sh, which the last step runs: nothing else checks this job out, and that
step would exit 127. The run's commit by sha, the commit the release this names was built
from; no credential is left in the checkout.

## Why the version tag is a carbon copy of the manifest the build pushed

The runner's own docker buildx runs imagetools, so this job sets up no BuildKit builder.
--prefer-index=false makes the tag a carbon copy of the single manifest the build pushed,
where the default would wrap it in a new index of another digest; the read-back in this step's `run:` (`docker buildx imagetools inspect`) fails
the job unless the tag names exactly the digest the release note and the attestation name.

## What the release's worker image section holds

The release's body gets one "## Worker image" section, naming the digest the version tag
points at now. release-section replaces a section that heading already holds, which is what
a whole-run rerun of this image needs, and says there why the write is a replace.

## The release jobs' budgets

Every job keeps `main`'s limit (R7 of `dispatch://INFRA-4858/spec`;
`.github/ci-budgets.md#the-budgets-note`): `legion_build` 15 minutes, `pi_envoy_build` 10 minutes,
`pi_legion_build` 10 minutes, `claude_envoy_build` 15 minutes, `publish` 10 minutes, and
`worker_image_release` 10 minutes. `publish` and `worker_image_release` set `JOB_TIMEOUT_MINUTES`
equal to `timeout-minutes` so `gh-read.sh`'s wait stays within the job's limit.

The conservative charge for one run of `release-push.sh` counts each of its seven syntactic
`leak_guard` call sites once: 7 x 475 = 3325 s.
This is a budget charge, not seven observed network fetches: `leak_engine` memoization can
reuse the engine.

Each retried step carries its own retry arithmetic fitted inside its job's limit less the job's
other measured work: a step running `release-push.sh` once has retry arithmetic of
`7 x 475 = 3325 s -> 56 min`, one running it twice has `2 x 3325 = 6650 s -> 111 min`, the
plugin-version step (four calls) has `4 x 3325 = 13300 s -> 222 min`, `Build legion` has
`427 + 1075 + 3325 = 4827 s -> 81 min` (`#the-legion-build-step-and-its-notices-script`),
`install-changie` has `1708 s -> 29 min`, `setup-bun` has `3416 s -> 57 min`, and the workspace
install has `5 x (180 + 5) + 150 = 1075 s -> 18 min`. Each step takes its limit by the step rule of
`.github/ci-budgets.md#the-budgets-note` (the term that decides it is noted beside each step's
limit in `.github/workflows/release.yaml`). In `legion_build`, which keeps `main`'s 15-minute
limit, the longest measured run (777 s) leaves 2 minutes for most of the seven retried steps, so
six take their floors: 3 minutes for the version read, the plugin-version read, the changie
install, the changelog and the tripwire, and 13 for `Build legion`. The module download, which no
run has measured, takes the most that fits, 2 minutes. The workspace install takes its floor in
`pi_legion_build`, 8 minutes, and in `pi_envoy_build` its floor capped at that job's 10 minutes.

The "Check the plugin pair npm carries" step of `publish` writes its `pair-version` calls outside
the `pair_released` function so both read as runs the step waits for; the body stays inline there,
as `.github/scripts/check-release-credentials.sh` requires of a job holding a credential.
publish and worker_image_release hold a credential, and the credentialed publish jobs of the
three release workflows are an exception of R2 of dispatch://INFRA-1545, so no step of either
retries anything. They carry these keys because their steps run release-push.sh, which the build
jobs run too and which therefore keeps its one retried fetch, the leak engine's in `leak_guard`:
each step that runs the script carries the conservative charge for `leak_guard`'s seven
syntactic call sites, 3325 s a run, so it carries a `timeout-minutes` of its own, its job a key a
comment prices, and no run of the script sits inside a shell function, where its runs cannot be counted. The
10 minutes and the bare steps these two jobs carry on main hold none of it, in any of their
release-push.sh steps or either key, and main's `pair_member` runs the script inside a shell
function.

Every step of this workflow that runs release-push.sh, or release-plugin-versions.sh, which runs
it, sets STEP_TIMEOUT_MINUTES to its own `timeout-minutes` in its `env:`, whichever of the
script's commands it runs: `restart`, `release` and `release-section` make their GitHub calls
through .github/scripts/gh-read.sh's gh_wait_reset, which waits out a spent API budget only
within the nearer of the job's limit and the step's, and .github/scripts/check-workflow-files.sh
refuses a step with a limit of its own that reaches gh-read.sh and passes none
(dispatch://INFRA-1545, round 55). Those entries carry no comment in the workflow, which stands
close to that check's 64,000-byte limit; this paragraph is theirs.

## The legion build step and its notices script

`Build legion`, in legion_build, runs .github/scripts/release-build-legion.sh, which runs
scripts/go-third-party-notices.sh once for each target of .github/go-release-targets.json. That
script installs go-licenses through .github/scripts/ci-retry.sh at the 180 s module bound,
5 x (180 + 5) + 150 = 1075 s, and only where its `$tool` is not already executable; the tool's
directory is named by the go-licenses version and the host's Go version, not by the GOOS or
GOARCH the packages target, so every call after the first finds that build and fetches nothing,
and the step waits for one ladder. Before it builds anything, release-build-legion.sh also runs
`release-push.sh legion-targets` (main's #5206) for the list of targets, so the step carries that
script's whole arithmetic, as .github/ci-budgets.md#the-budgets-note prices a step whose `run:`
reaches a script: the conservative charge for `leak_guard`'s seven syntactic call sites,
7 x 475 = 3325 s, as every other step that runs release-push.sh carries it
(#the-release-jobs-budgets). The budget is derived by hand: those charges beside the step's
measured duration, which holds the cross-builds and the notices, 427 s at most over the 11 runs
of the step in the 30 successful runs of this workflow
created from 2026-11-20T12:23Z to 2026-11-21T08:25Z (job 136642681904 of run 44839077231; the
other runs released no legion and skipped it). `427 + 1075 + 3325 = 4827 s -> 81 min` is the
step's own retry arithmetic, cut inside `legion_build`'s 15-minute `main` limit.

## Why legion_build downloads its Go modules before the build

The modules this job's build compiles, downloaded once and retried, so the build itself reads the
module cache and never the proxy (dispatch://INFRA-1545, R1 and its D1: the retried unit is the
download, never the build). Five bounded attempts through .github/scripts/ci-retry.sh, the last
starting 150 s after the first. 180 s per attempt: a cold `go mod download` of packages/daemon -
an empty module cache, this repository at this commit - measured 81 s on 2026-11-07, and the
slowest cold run measured anywhere in this repository is packages/envoy/infra's 113 s, so the
bound is 1.6 times that slowest measurement. It can be that tight where a tarball fetch's could
not: an attempt the bound kills leaves what it fetched in the module cache, and the next attempt
resumes from there. The go-daemon cache the step before it restores makes the common run far
shorter. 5 x (180 + 5) + 150 = 1075 s -> 18 min.
