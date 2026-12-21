# Notes for the release workflow

The derivations and the history of `.github/workflows/release.yaml`, which points into this file.
Each `# why:` line of that workflow names the section below that holds the derivation or the
record its step, its job or its key rests on, and the sections stand in the order their comment
blocks stood in the workflow file. A value's own arithmetic stays beside the value, and a comment
inside a `run:` body stays beside its command, in the workflow file, or in the script its step
runs.
In the text moved here, "this workflow" refers to `.github/workflows/release.yaml`.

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
entries publish writes into the release's body and, for each plugin, the packed tarball publish
hands npm.
The Pi tarballs hold public upstream text that the check's committed rules mistake for private
names, so `check-private-names.sh` lets two audited units of it pass, keyed by their packed paths,
and nothing else. The first is the NATS client's property in `packages/pi-envoy/dist/envoy.js`,
once, and only while it stands in the 62 bytes the client compiles to; a version stamp elsewhere
in that bundle does not matter. The second is the listed matches of the company's capitalized
word in six files of the compound-engineering package that pi-legion bundles, only while each
file's whole bytes are the audited ones. A Bun or NATS change to those 62 bytes, or a
compound-engineering update that changes one of the six files, fails that package's names job
until a person approves a new inventory in the script. Neither unit excuses a term of the list.
A names job runs no dependency code, and publish runs a package's release only when its names job
succeeded. The publish job holds the credentials and runs no dependency code: only
release-push.sh, git, gh, jq, sha256sum, npm (view, and publish of a handed tarball) and the
pinned actions its steps use (actions/checkout, actions/setup-node, actions/download-artifact, actions/attest-build-provenance), with no cache restored (`cache-mode: none`) and the deploy key in the env
of the steps that push. release-push.sh handed checks what each build job handed over before
anything acts on it.

So a release waits for a runner six times before its image is named: for the four build jobs
together; for their names jobs; for publish beside worker_image's build; for legion_tag's read of
the release publish made; for worker_image_attest's attestation; and for worker_image_release. The
run then waits for a seventh, worker_image_named, which releases and names nothing. Each stage
holds what the one before it may not: publish cannot run in a
job that built what it publishes, a names job holds the term list no build job may, the image
build needs the plugin pair legion_build decides, and the attestation, which holds id-token and
attestations: write, cannot run in the job that ran the Dockerfile.

legion_tag reads from GitHub whether this run's commit has a published legion release, so the jobs
after it need no output of publish ("What legion_tag reads and why it is a job of its own", below).
worker_image_release waits for worker_image_attest, then verifies the digest's attestation
before naming the image on the release legion_tag found ("What names the worker image on the legion release", below).
worker_image_named comes last and holds up no release, only the run's end: it reads the same world
and fails a run whose legion release has no worker image the worker-pin route takes ("What fails a run whose legion release names no worker image", below).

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
commit there still releases: each is a --patch-path. Nothing has been published under this
name, so --first-npm seeds the line at npm's 0.0.0 and the first release bumps from the whole
history.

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
(TestTheReleaseListNamesWhatLegionIsBuiltFrom, a test of the daemon's Bazel targets) runs that
command for each target and fails naming each package the list misses, with the targets that link
it, or that no target links any longer. It fails too naming each module file the build reads that
no listed path covers: the go.mod of each first-party module it links, and go.work. The Bazel test
`//.github/scripts:check_legion_release_paths` holds the list to what the release builds legion
from (.github/scripts/check-legion-release-paths.sh), in a test leg wherever a change reaches its
data, which hold legion's Go, the release scripts and release.yaml: it reads the step that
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
release, the version of the newest tag of that plugin this run's commit reaches, which npm
carries: a release commits nothing, so the committed manifest records no release and the tags
alone say what was published. Only the tags the commit reaches count (`git for-each-ref
--merged=HEAD`): a plugin tagged on a later commit was released after this commit, so a re-run of
an older release pairs with what its first attempt paired with, and a release never pairs with a
plugin tagged after its own commit. A tag that main's history does not reach, such as one on an
abandoned branch, is no release of main either, so at main's tip this reads the newest tag main
holds. The workflow's one concurrency group keeps one run of main at a time, so no other
run moves a tag between this step and the plugins' build jobs. publish's "legion: Check the
linked plugin pair" refuses to release this legion unless npm then carries exactly this pair.

## How legion_build stamps the contract order

The checkout fetches every commit and tag, without the file versions of older commits, so `daemon-contract-order.sh --stamp HEAD` can read main's
merge order before dependency code runs. The build links that stamp into the archive.
The smoke test checks the version, commit and linked plugins, then checks the contract
count and every entry's number and slug against the stamp. An unstamped archive reports
`order id`; the smoke test requires `order stamped`, even with no entries.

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
The publish steps for Legion require it to succeed.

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
artifact before it downloads it.

## Why pi_legion_build reads the tags before setup-bun

First, before setup-bun, as pi_envoy_build's version step is, and releasing again a tag
an earlier attempt pushed for this commit as that step does, over the paths
$PI_LEGION_VERSION_ARGS names (the workflow's `env:` says why each is there).

## What the Legion plugin's changelog step renders

This release's own changelog entries, as in pi_envoy_build and for the reasons given
there: the fragments this release's own commits first added, and the `notes` line
fold-notes prints says whether there were any.

## What claude_envoy_build packs and why it builds the plugin first

The Claude Code plugin, @sjawhar/claude-envoy, built and published as the two Oh My Pi plugins
are. The difference is what it packs: the plugin's own tree carries no built file, so this job
builds dist/ and legion/ with packages/claude-envoy/scripts/verify-build.sh — the one
statement of what the published plugin must hold, which a test leg of ci.yaml runs wherever a change reaches it —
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
code the build jobs ran. release-push.sh itself also runs curl, tar and one binary of its own:
the gitleaks release it fetches and holds to a pinned sha256, which runs this repository's
private-name rules (.github/private-names.toml, from this checkout)
over every write this job's steps make to a public repository and refuses the write when they match. That
binary reads what is about to be published and nothing else, and it is a pinned upstream
release, not code from a build job.
The first protected write downloads the archive to the job's runner temp directory, with up to three retries.
Later writes in that job copy and verify those same pinned archive bytes before running the scan.
No archive comes from another job or an Actions cache.
If the script cannot read the archive or verify its pinned digest, it refuses the write.
It runs on main even when nothing releases: its pair_ok output decides
whether worker_image_attest attests the image, and each step decides for its own package.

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
version of the newest tag of it this run's commit reaches, which npm carries ("Why legion_build
resolves the plugin pair before setup-go", above, says why only those tags): a release commits
nothing, so the committed manifest records no release and the tags alone say what was published. ok=true only when
both plugins are in one of those states; otherwise legion is not released and
worker_image_attest does not attest the image on main, so neither links a plugin version
npm lacks. publish's `pair_ok` output, which lets worker_image_attest attest a new image, is true
only where, beside that, "legion: Check the linked plugin pair" passed, or legion_build had nothing
of legion to release: an earlier attempt of the run can have released legion, which legion_tag hands
on to worker_image_release, and an image whose pair this attempt did not check, whether its check
failed, was skipped or was cancelled, must not be attested and named on it.

## Why legion is released only once both plugins are on npm

legion: what legion_build built and smoke-tested, once legion_names found no private name in
its changelog entries. It goes only once both plugins it links are on npm, and this first
step refuses archives that link any pair but the one npm now carries: the binary installs
that pair from npm on a stale-plugin relaunch.

## What legion's hand-over check refuses, and where SHA256SUMS is written

legion_build chooses the archives' bytes, and hands over only them and the version. This
step puts the checkout back on the run's commit, then names the archives itself, from that
version and that commit's target list, which it reads through `release-push.sh legion-targets`;
release-push.sh handed refuses a version that is not X.Y.Z and an artifact that is not exactly
those archives, each a regular file, and prints the tag. SHA256SUMS is then written over them,
and the tag and the explicit lists go to the steps after it, from "legion: Tag release" on.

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
earlier attempt left, with the files the "legion: Check build's archives and write SHA256SUMS" step listed. It
writes no output: whether the release exists is legion_tag's to read, after publish, from GitHub
("What legion_tag reads and why it is a job of its own", below).

## What legion_tag reads and why it is a job of its own

legion_tag runs after publish whatever publish ended as, and reads, through
`.github/scripts/release-push.sh released`, whether GitHub holds a published legion release of
this run's commit. It reads the world, not a job's output: it lists the repository's `legion-v*`
tags, peeled, takes the one whose object is this commit, and asks GitHub's REST route for that
tag's release, a route that answers a published release alone and gives a 404 for a draft or none.
Every one of those reads answers yes, answers no, or answers nothing, and an answer of nothing
fails the job rather than reading as "nothing released":

- A published release gives the outputs `published=true`, `tag` and `version`, which worker_image_release names the image on, and a 404 gives `published=false`.

- A tag list git refused, a line of it that is no `<object> refs/tags/<name>`, a list whose one parse failed, two legion tags of one commit, and a tag that is no `legion-v<X.Y.Z>` each fail the job: the parse that sorts the lines fails the read on its own failure, so no failure is taken for "this commit has none".

- The list is one, of every tag of the repository, filtered here rather than by the remote, so no second list can disagree with it. This repository releases legion under `legion-v` tags, so a list with no `legion-v` tag, empty or not, fails the job: it has enumerated nothing this reader can use.

- The release read takes the status field of the response's status line, not gh's words: a status that is neither 200 nor 404, and a response with no status line, each fail the job, so a failure whose message happens to name a 404 is not read as "not published". A 200 must answer with this tag's published release: a body that is no release object, that names another tag, or whose `draft` is not there as the boolean false, fails the job too.

Reading the tags, not a version a job decided, ties the release to the commit: a release of
another commit, whose tag a later version took, is no answer about this one. Reading GitHub, not
publish, finds the release whatever stopped publish: a release step that failed, or was stopped at
its limit, after GitHub took the release, and a publish cancelled whole, leave the release
standing, and on a re-run legion_tag finds the release an earlier attempt made.

A job GitHub cancels keeps every output a step of it had already written, and loses only those of
a step that never ran. In a private sandbox copy of these jobs (sjawhar/legion-smoke, which only
its owner reads), a publish cancelled at its limit after it had written `pair_ok` and created the
release handed `pair_ok=true` on, legion_tag found the release, worker_image_attest attested and
worker_image_release named the image, while the run itself ended cancelled (run 50047152447,
attempt 1). A publish cancelled before its pair step, which is how a re-run can lose that output,
handed nothing on: worker_image_attest and worker_image_release skipped, and the release of that
commit kept no image (run 50047157709, attempt 1), which is the case worker_image_named fails.
In release.yaml `pair_ok` is an expression over the plugin pair step and the linked-pair check, and
legion's release step runs only after that check passed, so an attempt cancelled before it leaves
`pair_ok` false and releases nothing of its own; where an earlier attempt released, that release
gets no image from this one, which worker_image_named fails, and a re-run names one.
legion_tag holds `contents: read` for a sparse checkout of .github/scripts, runs only git and gh,
and ends with the no-credential tripwire.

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

No `secrets:`: the called workflow reads only GITHUB_TOKEN, which it receives automatically;
`inherit` would hand every secret the run can read to a job that runs a PR-authored Dockerfile.
This job's permissions must cover every scope `.github/workflows/worker-image.yaml#permissions:`
blocks declare, even for the `attest` job this call skips: its workflow-level block, which
applies to the build (contents: read, packages: write, and attestations: read for its kept
step's read of the image's attestations on a release build), and the block its `attest` job
declares for itself (id-token and attestations: write, for the image's GitHub attestation).
The call grants actions: read and checks: write as well, which worker-image.yaml declared for the
ci-ok report its build ran while ci.yaml called it, and declares no longer: GitHub refuses a caller
that grants less than the called workflow declares, never one that grants more.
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

Names the worker image on the legion release legion_tag found published: tags the image's digest
with the legion version on ghcr.io, so a version tag still means "released", and writes the digest
reference into the release notes. It runs whenever legion_tag found the release, whatever publish
ended as, a cancel among them, and only when worker_image succeeded and worker_image_attest either
succeeded or reported `skipped` together with worker_image's `kept=true`.
Its `if:` uses `always()`, so a job skipped upstream does not skip it, and tests the allowed results of each job it needs.
A failed or cancelled worker_image_attest call names no version, even with `kept=true`.
A skipped call without `kept=true` also names no version.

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

`release-push.sh version-tag` then reads the image's own `org.opencontainers.image.version` label
from the registry and tags nothing unless it is the version of the release it would be named on.
The attestation proves which workflow built the digest and from which commit, not which version it
was built for or which plugin pair it links, and the version label is written from the same input
as the pair (`.github/ci-notes/ci-job-worker-image.md`, "Why a release build refuses an empty
plugin version"). So an image a dispatch of worker-image.yaml built for this commit, which links
the checkout's own plugin manifests and carries a `sha-` label, is refused here even where a job
output chose it. Its `org.opencontainers.image.revision` label must be the run's commit too, as
worker_image_named checks it. A label the registry cannot answer, or that buildx answers with no
JSON object, fails the step too: the release keeps no image rather than one whose version is unknown.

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
where the default would wrap it in a new index of another digest. `release-push.sh version-tag`
points the version tag and the commit's `sha-` tag at that digest, then reads the version tag back
with `docker buildx imagetools inspect` and fails the job unless it names exactly the digest the
release note and the attestation name. It reads back the version tag alone: only this step writes
a version tag, while a dispatch of worker-image.yaml at the same commit may move the commit's tag
at any time (.github/ci-notes/ci-job-worker-image.md, "Why the build is grouped by commit and never
cancelled").

## What the release's worker image section holds

The release's body gets one "## Worker image" section, naming the digest the version tag
points at now. release-section replaces a section that heading already holds, which is what
a whole-run rerun of this image needs, and says there why the write is a replace. The section
it replaces starts at a flush-left ATX level-two line GitHub reads as that heading (closing `#`s
and runs of blanks apart; an indented one can sit inside a list item) and runs to the next
flush-left heading of level 1 or 2, an ATX `#` or `##` line or a setext one underlined with `=` or
`-` under flush-left plain text (a dash line under a list item is a rule, not a heading). A
footnote definition or a link reference definition inside it is kept whole (a label over several
lines, a destination or title on lines of their own), unless the new content writes the same
lines: neither renders where it stands, and both are the body's, used elsewhere in it. Before it edits, it has
GitHub's Markdown API render the body as it would save it, the body as it is, and the new body
with a probe heading after it, and refuses unless GitHub would show the section once at the top
level; every top-level block outside the section the same, and in the same order, before and
after, each link and image in it pointing where it pointed; every footnote the notes outside the
section refer to still shown after (new content may add its own, and drop those only its old
content referred to); and the probe too. A body already holding exactly the section is left alone
only once GitHub's render of it shows the section, so notes that hide it are refused, not
reported as written. So a raw reading that misjudges where the section ends can only refuse, never take
something away. Where something earlier in the notes hides the section, its error names an edit
on GitHub and a re-run of the failed jobs; where GitHub would show it twice, the notes hold the
heading in a spelling the edit does not replace (indented, a setext heading, a raw `<h2>`), and
its error names rewriting it on GitHub and a re-run of every job;
where the edit would change a block outside the section or take away a footnote, its error names
the first difference and an edit on GitHub with a re-run of the failed jobs; where the content
itself leaves a block open that would hide what follows, as a changelog fragment's unclosed
comment would, nothing is written and a re-run refuses it again, so its error says to add the
section to the release's notes on GitHub by hand with the block closed, and to fix the source for
the next release.

One shape of notes release-section mishandles is a known limit rather than a check, because worker_image_release never writes it and nobody editing a release on GitHub plausibly does: a link definition written inside a quote in the section, which release-section drops with the section, so a footnote that links by that label can point at a later definition after the edit.

## What fails a run whose legion release names no worker image

worker_image_named fails the run when GitHub holds a published legion release of this run's commit and the worker-pin route cannot take that release's worker image.
Legion releases before its image is named, and even when the image's jobs fail ("What names the worker image on the legion release", above), so a release can be left with no worker image: in release run 49812466460 (https://github.com/cybermonklabs/legion/actions/runs/49812466460) the image build hung past its job's 30-minute timeout after publish had released legion-v30.0.3, worker_image_release skipped, the run ended cancelled, and nothing read that as a failure.

The worker-pin route, as agent-infra#12740 makes it, takes the highest tag `X.Y.Z` of `ghcr.io/cybermonklabs/legion-worker` (Renovate's docker datasource), and pins it only where the image's linux/amd64 `org.opencontainers.image.revision` label is a commit on legion's main and its attestation verifies as signed by worker-image.yaml at `refs/heads/main` of cybermonklabs/legion, built from that commit.
It reads no release notes and no `sha-` tag, so this job reads neither: it checks that rule on the release's own version tag.
`.github/worker-image-route.json` states the rule once: the image, the versions the route takes, the repository, workflow and ref the attestation must name, and the revision label.
agent-infra keeps a copy of the same bytes, and a test there fails where its own copies of the rule differ from it.
release-push.test.sh holds this repository to the rule, reading files alone: release.yaml's verify step signs for its workflow at its ref and takes its ref as the source ref, `repo-paths.sh worker_image` of its repository is its image, and worker-image.yaml's build writes the built commit into its revision label.
The route checks two facts at pin time that this job does not, because both hold by construction when release.yaml runs, so a check of them here could never fail on a real release: legion-pins (agent-infra's `legion-pins/pins/check.go`) requires the revision label's commit to be on main still, by GitHub's compare, and the attestation's certificate to name cybermonklabs/legion's repository id. release.yaml releases only commits of main, and main cannot be rewritten, so the release's commit stays on main; the repository's id changes only where the repository is deleted and created again.

The job runs after legion_build, publish, legion_tag and the three image jobs, worker_image, worker_image_attest and worker_image_release, so it reads the world they left; its `if:` is `always()`, so it runs whatever they ended as, cancelled included, unless a person's cancel of the run keeps GitHub from starting it (below).
It holds `contents: read` for a sparse checkout of .github/scripts, which in cone mode, actions/checkout's default, also holds each file directly under .github, the route's rule among them, and `attestations: read` for the verify of the image's attestation; a step runs .github/scripts/worker-image-named.sh, and the no-credential tripwire comes last, as for every job that runs a script of the checkout. Where the checkout itself fails, a step that needs no checkout fails the job with the read that could not happen, the commit and the re-run of the failed jobs, since no script is there to say it.
The script reads no result and no output of another job, and nothing of the release's notes. It reads, through `release-push.sh released`, the release of this run's commit, then the route's rule from the checkout, then the registry and GitHub for the image under that release's version tag. Every read answers yes, answers no, or answers nothing, and an answer of nothing fails the run with that read named. Each of the four reads that leave the runner, the release, the tag's digest, that digest's labels and its attestation, is sent TERM at 55 seconds and KILL 5 seconds later, its answer read from a file rather than a pipe so no process it left behind holds the step, so the four end within 4 of the step's 5 minutes, and a read that stalls fails the step with the read, the commit and the re-run named, rather than with the runner's timeout line, which names neither:

- GitHub holds no published legion release of this commit: the step passes. legion_build had nothing to release, or a job before this one failed and nothing released, and that job's own failure says why.

- The route's rule cannot be read, or gives one of the four fields the script uses, `versions`, `workflow`, `ref` and `revision_label`, as anything but a non-empty string of one line: the step fails, naming that read and the re-run of the failed jobs.

- The release's version does not match the rule's `versions`, read as a regular expression by jq, which reads that pattern as Renovate does: the step fails, naming the version and the pattern, and reads no image. The route never takes an image of that version, and a re-run releases the same version, so the error names no re-run: release a version the route takes, or change the rule here and in agent-infra together.

- The registry holds no `<worker image>:<version>` (`repo-paths.sh worker_image`), which buildx says with the last line `ERROR: <image>:<version>: not found`: the step fails, naming the tag and the re-run of every job.

- The image's `org.opencontainers.image.version` label and the label the rule names as `revision_label`, which worker-image.yaml's build writes, are not the release's version and this commit, compared as the JSON strings they are, so a label with a newline after the version is not the version: the step fails, naming the labels and the re-run of every job. They are read by the digest the tag gave, so the tag cannot move between the reads. A tag names some image; only these labels say it is this release's, so another release's image, or another commit's, under this release's tag fails. worker_image's keep step and `release-push.sh version-tag` compare both labels the same exact way, so neither keeps nor tags an image this step rejects.

- `gh attestation verify` of that digest does not pass under the terms worker_image_release verifies before it names the image, with the rule's workflow and ref: this repository, this commit as the source digest, the workflow at the ref as the signer, the ref as the source ref, and a GitHub-hosted runner. The step fails, naming the tag, the digest and the signer, since the route would refuse the image. gh's failure does not tell an attestation that does not pass from a GitHub that did not answer, so the error names a re-run of the failed jobs once GitHub answers, and, where the verify fails again, a re-run of every job, which builds and attests the image again.

- The registry holds the tag with this release's labels and an attestation that verifies: the step passes, naming the release, the tag, the digest, the version, the commit and the signer.

- A read that answered nothing fails the step, naming the read: a tag list git refused, whose line is no `<object> refs/tags/<name>`, whose parser failed, or that holds tags and no `legion-v` tag; a release GitHub answered neither 200 nor 404 for, or whose 200 holds no release object, another tag, or no `draft: false`; the route's rule, above; a read of the version tag that failed for any reason but "not found", or whose answer is no `sha256:<64 hex>`; image labels the registry did not answer or answered with no JSON at all (an image with no labels is not this release's image, and fails as one); and any read that did not end within its bound, the attestation's verify included. legion_tag fails on the same release read with the same words, and this job's error beside it names the repair.

Each error names the commit, the release once it is known, and its repair. A read that answered nothing names a re-run of the failed jobs, `gh run rerun <run id> --failed`, which runs this job again and reads again; where the read then answers that the release has no image the route takes, that error names the other repair. A release with no image the route takes names a re-run of every job of the run, `gh run rerun <run id>`: a re-run of the failed jobs keeps the outputs of every job that succeeded, so where one of those is the cause it would repair nothing, and this step reads nothing that tells the two apart ("What repairs a legion release that names no worker image", below). An attestation that does not verify names both, in that order, and a version the route does not take names none.

Whether this job's failure turns the run red depends on how the run's other jobs ended: .github/ci-notes/ci-job-worker-image.md, "Why every build step has a timeout below the job's", says why, and how every job before this one ends a hang in a step as a failure.
A job of the run can still end cancelled: by a person's cancel, after which this job runs only if GitHub still starts it, or by a stall in GitHub's own setup or completion of a job beyond the headroom its limit leaves, which no step's limit covers. A release's image build waits in its commit's group behind any publishing dispatch of that commit, and `queue: max` keeps it there rather than letting a later dispatch replace it (.github/ci-notes/ci-job-worker-image.md, "Why the build is grouped by commit and never cancelled"). Neither leaves the run green: GitHub ends it cancelled, which no one reads as a pass, and this job's own check run carries the reason wherever it ran.
`queue: max` holds 100 waiting builds a group, and GitHub cancels the 101st: a release build that arrives at a full queue ends cancelled, and this job then fails, naming the version tag the registry does not hold.
A re-run started from outside the run can also wait in this workflow's concurrency group and be replaced there ("What repairs a legion release that names no worker image", below).

release-push.test.sh reads the job's `if:`, `needs`, `env:` and steps, legion_tag and worker_image_release's gate out of this workflow, and runs the script, legion_tag's read and `release-push.sh version-tag` against a stub git, gh and docker over each of these cases, the rule's cases with the script beside a rule of their own.

## What repairs a legion release that names no worker image

Re-run every job of the run, `gh run rerun <run id>` or "Re-run all jobs" on the run's page, which is the re-run worker_image_named's error names.
A re-run of the failed jobs, `--failed`, repairs the common case, where the image's jobs are the ones that failed; it keeps the outputs of every job that succeeded, so where a job that succeeded reported nothing the jobs after it need it repairs nothing, and the run's own record does not say which happened.
GitHub runs again each job a re-run of every job names, and legion_build and publish release the same version again, each step safe to repeat (docs/kubernetes/how-it-is-built--and-the-iteration-rule.md); legion_tag reads that release again, and worker_image_release names the image on it.

Release run 48877922588 is the record of the case this section is for: GitHub stopped its build at the timeout on 2026-12-11, and its second attempt, a re-run of the failed jobs, built the image again in 14.45 minutes, attested it and named it on legion-v27.6.0, which repaired that release.
A private sandbox copy of these jobs showed the same for a build stopped at its timeout and for one failed by a post step's limit, and, for a publish cancelled after it released, the re-run ran publish again, each of whose steps is safe to repeat ("What legion's GitHub release step does on a re-run", above); each second attempt ended in success (runs 49866949182, 49874274264 and 49866948948 of sjawhar/legion-smoke, which only its owner reads).

What the re-run's worker_image does follows .github/ci-notes/ci-job-worker-image.md, "Why the build keeps the image its commit's tag already names": a release build keeps the image its version tag already names, which only worker_image_release writes, on an attested digest with this release's version and this commit's revision labels; else the image the commit's tag names where an earlier attempt of this release built and attested it with those labels; else it builds again, pushing the commit's tag alone, and worker_image_release then moves the version tag onto the new digest once its attestation verifies. So an image whose labels worker_image_named rejects is never the one a re-run keeps.
Where worker_image succeeded and only worker_image_attest or worker_image_release failed, worker_image keeps its result and outputs, and the failed job and the jobs after it run again.

A re-run waits in this workflow's concurrency group as a new run does, so a newer run can replace it before it starts: the second attempt of run 48552171438 ended cancelled with no job run, one second before the next push's run was created.
The newer run releases its own commit and builds and names that commit's image, so the release the replaced re-run was for keeps no image; re-run it again once the group holds no waiting run where that release still needs one.
The same rule cuts the other way: a re-run that enters the group while a newer push's run waits there replaces that run, whose commit is then released only with the next push. So look at the group before you re-run: where a run waits in it, re-run once that run has started.
