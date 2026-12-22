#!/usr/bin/env bash
# Tests for `release-push.sh version`, the one version step every build job
# calls: the tag an earlier attempt pushed, the bump release-bump.sh computes
# since the newest tag, the npm fallback for a first release, --expect and the
# refusals; for `release-push.sh version-paths`, which prints the paths of the
# same arguments, and refuses what `version` refuses; for
# `release-push.sh tagged`, which finds the tag an earlier
# attempt pushed and refuses one whose name is not <prefix>X.Y.Z; for
# `release-push.sh tag`, which makes the release tag on $GITHUB_SHA, commits
# nothing and pushes nothing; for `release-push.sh pair-version`, which prints
# a plugin's released version or its newest tag's and refuses a released
# version that is not X.Y.Z; for
# `release-push.sh release`, which makes a GitHub release carry the run's
# assets; for `release-push.sh add-asset`, which puts one new asset on a
# published release and never over an asset it holds; for
# `release-push.sh release-section`, which writes one section into
# a release's body, replacing the one that heading already holds and editing
# nothing when the body already holds it; for `release-push.sh restart`, which
# leaves a lost version's commit to a later unfinished run or starts a run for
# it, bounded, against a stub gh;
# for `release-push.sh push-tag`, which pushes a tag with the deploy
# key;
# for `release-push.sh check-built`, which refuses a build no release may
# publish, without a checkout or a credential; for
# `release-push.sh extract-built`, which replaces a checkout's two built
# directories with a checked build and refuses a bad one untouched; for
# `release-push.sh handed`, which checks the version and the files a build job
# hands a publish job and prints the release tag; for `release-push.sh
# hand-over`, through release.yaml's four "Check the hand-over" steps, which
# put the checkout back on the run's commit, name the tarball and print the
# steps' outputs; for `release-push.sh plugin-pair`, through release.yaml's
# plugin pair step; for `release-push.sh legion-targets`, with release.yaml's
# legion archive check (`release-push.sh legion-assets`) and
# go-release-notices.sh run over what it prints and refuses; for `release-push.sh
# no-credential`, the build job's tripwire; for `release-push.sh fold-notes`,
# `fold-check` and `fold-orphans`, the changelog fragments; for
# release.yaml's worker_image_release step, which needs the checkout this
# change gives its job, and its gate: it names a version only once the image's
# attestation verifies; and for the steps that write an image and read it
# back (the two version tag steps and release-envoy-listener.yaml's index
# step), which read again while the registry does not show it yet.
#
# The `tagged`, `version` and `tag` cases each build a bare origin holding one
# seed commit (packages/pkg at 1.0.0, a bun.lock whose workspace entries hold
# packages/pkg at 1.0.0 and packages/other at 2.0.0, plus a README) and two
# clones, a and b. The `tagged` cases put the tags release runs leave on that
# commit, on a descendant of it and on a child that changes the manifest and
# the lockfile alone, and read them from several checkouts; only a tag on the
# checkout itself is its release. The `version` cases run the version step
# from each checkout, with a stub `npm` first on PATH for the first-release
# fallback, and read what `tag` leaves for a re-run and for the next commit.
# The `tag` cases run it with $GITHUB_SHA naming the clone's HEAD and check
# that the tag names that commit and nothing else moves: no commit is added,
# the manifests and the lockfile keep their blobs, the work tree stays clean
# and origin ends without the tag. A tag already on that commit, one another
# clone pushed for it since the checkout, one on another commit, a version
# that is not X.Y.Z and a $GITHUB_SHA that is not 40 lower-case hex are each
# checked too. The publish-job case runs `tag` and `push-tag` for two packages
# from one clone, as release.yaml's publish job does, each from the run's
# commit, then a re-run of both, with no commit added to either clone and
# origin's main left where it was. The pair-version cases run over a
# repository whose manifest holds an older version than its newest tag: a
# released version wins, a released version that is not X.Y.Z is refused
# rather than falling through, a package that released nothing takes its
# newest tag, and a newest tag that is no release prints nothing.
# The `release` cases run against a stub `gh` first on PATH, which answers the
# GraphQL release lookup for a release that does not exist, is a draft or is
# published, can fail an upload, an edit or a create, and logs every call it gets. The
# `add-asset` cases drive that stub too: a draft and a missing release (the
# REST tag route's 404) are refused after that read alone, a read that fails
# otherwise is a failed lookup, and an asset name the release holds, refused
# by gh's own read or by GitHub's already_exists, exits 3, with --clobber
# passed to gh by none of them. The
# `release-section` cases drive that stub too: it answers `gh release view
# --json body` with the body each case leaves it and keeps what an edit's
# --notes-file held, so each case reads the body release-section would write,
# byte for byte, over bodies holding that section nowhere, in the middle, at
# the end, before another heading and already as it would be written, and over
# a content or a heading it must refuse. The `aws-provider-decision` cases run
# against a stub gh of their own, whose REST tag route answers a 404 or a
# published release held in a directory, over a tag another clone pushed: no
# tag builds, a tag on this commit whose release is not published, or is
# published short of a file, finishes, the same tag from another commit
# refuses, a complete release recording this identity does nothing, a record
# of another identity refuses, and a SHA256SUMS that does not hold the record
# or a file, a record with no identity, a failed lookup and malformed
# arguments each refuse. The `release-gaps` cases drive that stub too, whose
# upload refuses a name the release holds as gh does without --clobber, and
# put what it names on the release with `add-asset`: no published release
# uploads every file and a SHA256SUMS over them; a published one gets the
# files it lacks alone, refused where the published SHA256SUMS does not list
# a rebuilt file with its digest, and a SHA256SUMS of the published files' own
# digests where it has none; an upload over a held name exits 3 with the
# published file unchanged. The `aws-provider-notes` cases tag a repository's
# commits as release runs do and read the section each release gets, the
# consumer contract copied from README.md with its patterns made concrete, and
# pipe one through release-section; a README.md without the contract's heading
# or with nothing under it refuses. The
# provider's version form, X.Y.Z-infra8591.N, is read by `tagged`, `tag` and
# `handed` under envoy-infra-aws-v alone, each malformed form refused. The
# `push-tag` cases push to a local bare origin through a URL rewrite. The cases that reach
# github.com itself, with the pinned host keys and with a copy of the script whose pinned key
# GitHub does not hold, and the comparison of the pinned keys with `gh api meta`, are
# release-push-host-keys.test.sh's, a target of their own that reads the network, so this harness
# reads none and its result is reused until one of its inputs changes.
# The `release`, `add-asset`, `release-section` and `push-tag` cases all reach a write the
# script under test guards with this repository's own private-name rules, so
# every case here fills the seam that guard leaves, $RELEASE_PUSH_LEAK_ENGINE,
# with a stand-in engine of its own and none reaches the network. One case
# drives each of the eight guarded writes twice, with a stand-in that finds the
# invented private internal host the case plants in what that write publishes and with
# one that finds nothing: refused, the write never happens and the stub gh logs
# no call for it; passing, it happens as it always did. One more case reads a
# refusal and holds it to naming the write and carrying neither what matched
# nor the class that matched it, and two drive the rule file itself, absent and
# unparseable, each of which refuses the write as a setup failure of its own.
# The `check-built` cases pack a tar as a build job packs it (`tar -cf … -C
# <tree> dist legion`) from a tree each one may doctor, holding the rebuilt plugins
# under legion/roles/<role>/, and run it from an empty directory outside any repository
# with an empty TMPDIR, checking it writes nothing there or beside the tars.
# A rebuilt-only tar passes. Each refusal — a symlink, hard link, '..', absolute path,
# member outside dist/ and legion/, invalid character, retired root plugin member,
# executable member, missing bundle, manifest or agent, nonexistent tar and a
# second argument — is named. The `extract-built` case runs it from inside a checkout
# whose two directories, which nothing tracks, carry a file the build lacks:
# on a refused tar nothing changes, and on a good one the directories become
# exactly the tar's files. The `handed` cases fill a directory with the
# archives a release ships, change one thing as a compromised build job could,
# and run `handed` on it. The step cases read each step's own run: text out of
# release.yaml and run it under `bash -e` from a fixture checkout holding a
# copy of the script, with the environment the publish job gives it. The
# hand-over steps get one package's tarball directory: each gives its tag, its
# name and its stem as the outputs; a checkout an earlier step left dirty is put
# back on the run's commit first, git's lines kept out of the outputs; a version
# that is not X.Y.Z and a GITHUB_SHA that is not 40 lower-case hex are refused
# before the checkout moves; and a tarball of another version or package, a
# second file, no tarball, a manifest the commit lacks and a missing argument
# are refused, with no output. The legion archive check's outputs and
# SHA256SUMS are read whole, from a clean and a dirty checkout, with the same
# refusals of the version and the arguments. The plugin pair step runs over a
# repository holding one tag of each plugin, for each build result, skip output
# and release outcome a plugin can reach it with. The `no-credential`
# cases run it under `env -i` with a throwaway HOME, plant one credential at a
# time, and check it is named but never shown. The `fold-notes` cases build one
# repository holding a released package, with fragments added before, between
# and after hand-made release tags of both shapes (one on a child of the built
# commit, one on the built commit itself, and a name off <prefix>X.Y.Z), and
# check it out at each release's own commit, as that release's build job has
# it: each release renders the entries its own commits added and no others, a
# release whose commits a lower tag already holds renders no file, and a
# fragment renamed with git mv or named with a glob character keeps the release
# that first shipped it. Stdout holds the `notes=` line alone, which each build
# job appends to $GITHUB_OUTPUT. An entry that is no .yaml file is refused by
# name, by fold-notes and `fold-check` alike, and `fold-check` with no changie
# on PATH refuses once, naming the tool. The `fold-check` cases render the
# shipped packages/pi-legion/.changie.yaml's own fragments and a kind it does
# not list, which it names with what changie said. The cases that render print
# a SKIP line where changie is not on PATH; the refusals above need none, and
# run with a stub changie that fails if anything reaches it.
# Only a listing git made counts as no fragment: a package directory holding
# no .changie.yaml is refused by fold-check and fold-notes, alone and as a
# wrong line of a list, while a package with a .changie.yaml and no fragment
# passes; a copy of the tree with no repository, read with a fragment planted
# and without, is refused by fold-check, fold-orphans and fold-notes; and stub
# git, sort and mktemp first on PATH fail each read fold-check, fold-orphans,
# fold-notes and `version` make, one at a time, each refused by name and never
# taken for an empty answer or a changie refusal, then fail none, where each
# command runs as without them. A .changie.yaml whose read fails, or whose blob
# git cannot read, is refused as that read, never as a directory that is no
# package; and `version` reads npm's own error code from its JSON answer,
# whatever its log lines show.
#
# Run from anywhere: .github/scripts/release-push.test.sh
# CI runs it as //.github/scripts:release_push_test, in a test leg of ci.yaml.
set -euo pipefail
# Hermetic: the developer's global/system git config (commit.gpgsign,
# core.hooksPath, rerere, rebase.*) must not reach the seed repos or the script
# under test. Needs git >= 2.32.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
# Nor may the Oh My Pi session it runs in, if any: CI runs it in no session,
# and a session's tools act on the variables that name one (a commit made with
# OMP_SESSION_ID set can carry a session trailer, which a test reading a
# commit's exact subject would read as part of the message).
unset OMP_SESSION_ID PI_SESSION_FILE

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
release_push="$script_dir/release-push.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The leak guard's engine seam. .github/scripts/release-push.sh runs this
# repository's private-name rules over what each write to GitHub publishes,
# through the gitleaks it fetches unless $RELEASE_PUSH_LEAK_ENGINE names an
# engine to run instead. The archive-reuse cases package this stand-in in a
# fixture archive. The other cases run it directly. It reads the flags the
# lane passes and exits 1 when the rule file is missing or holds no `title =`
# line, as gitleaks exits 1 when it
# cannot load its configuration, and otherwise exits the --exit-code value when
# standard input holds $LEAK_REFUSE and 0 when it does not. It writes a line of
# its own on stderr when it refuses, which no refusal of the lane's may repeat.
# $leak_refuse is what the harness puts in LEAK_REFUSE for the next run; empty,
# which is how every case but the leak-guard ones leaves it, passes everything.
mkdir -p "$work/bin"
cat > "$work/bin/leak-engine" <<'ENGINE'
#!/usr/bin/env bash
config='' code=1
while [ $# -gt 0 ]; do
  case $1 in
    --config) config=$2; shift 2 ;;
    --exit-code) code=$2; shift 2 ;;
    *) shift ;;
  esac
done
material=$(cat)
grep -q '^title = ' "$config" 2> /dev/null || exit 1
if [ -n "${LEAK_REFUSE:-}" ] && [[ $material == *"$LEAK_REFUSE"* ]]; then
  echo "the stand-in engine found something" >&2
  exit "$code"
fi
exit 0
ENGINE
chmod +x "$work/bin/leak-engine"
export RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-engine"
leak_refuse=''
# A private internal host the rule file refuses, invented and spelled in
# pieces so no line of this file carries it whole, as
# check-private-names.test.sh spells its own fixtures. The refusing cases plant
# it in what a write publishes.
leak_internal="internal"
leak_host="quartz-lantern.$leak_internal.marble-otter"
leak_rules_file="$script_dir/../private-names.toml"
leak_rules_into() {
  mkdir -p "$1/.github"
  cp "$leak_rules_file" "$1/.github/private-names.toml"
}

identity() {
  git -C "$1" config user.name "release test"
  git -C "$1" config user.email "release-test@example.com"
}

# seed_lock <file>: a bun.lock as `bun install` writes one, with a workspace
# entry for packages/other at 2.0.0 and packages/pkg at 1.0.0.
seed_lock() {
  cat > "$1" <<'LOCK'
{
  "lockfileVersion": 1,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "seed",
    },
    "packages/other": {
      "name": "other",
      "version": "2.0.0",
    },
    "packages/pkg": {
      "name": "pkg",
      "version": "1.0.0",
    },
  }
}
LOCK
}

setup() {
  local dir=$1
  mkdir -p "$dir/seed/packages/pkg"
  git init -q -b main "$dir/seed"
  identity "$dir/seed"
  printf '{\n  "name": "pkg",\n  "version": "1.0.0"\n}\n' > "$dir/seed/packages/pkg/package.json"
  seed_lock "$dir/seed/bun.lock"
  printf 'seed line\n' > "$dir/seed/README.md"
  git -C "$dir/seed" add -A
  git -C "$dir/seed" commit -q -m "seed"
  git clone -q --bare "$dir/seed" "$dir/origin.git"
  git clone -q "$dir/origin.git" "$dir/a"
  git clone -q "$dir/origin.git" "$dir/b"
  identity "$dir/a"
  identity "$dir/b"
}

change() {
  local clone=$1 path=$2 subject=$3
  mkdir -p "$(dirname "$clone/$path")"
  printf '%s\n' "$subject" >> "$clone/$path"
  git -C "$clone" add "$path"
  git -C "$clone" commit -q -m "$subject"
}

# The deploy key push-tag pushes with. The script under test writes it under
# TMPDIR; each case gives it a fresh one and checks it is left empty.
ssh-keygen -q -t ed25519 -N '' -C release-push-test -f "$work/deploy"

# The origin's pre-receive hook lists what lies under TMPDIR while the push runs. With
# PUSH_NEED_KEY, which deploy_run sets, it exits 1 when no owner-only key file is there, as GitHub
# refuses ssh -i on a missing key; a push to this local path reads no key otherwise. With
# PUSH_REJECT it refuses every push.
record_hook() {
  cat > "$1/hooks/pre-receive" <<'HOOK'
#!/usr/bin/env bash
find "$TMPDIR" -type f -printf '%m %f\n' | sort > "$PUSH_SEEN"
[ -z "${PUSH_NEED_KEY:-}" ] || grep -qx '600 key' "$PUSH_SEEN" || exit 1
[ -z "${PUSH_REJECT:-}" ]
HOOK
  chmod +x "$1/hooks/pre-receive"
}

deploy_run() {
  local clone=$1 dir vars=()
  dir=$(dirname "$clone")
  shift
  while [ "$1" != -- ]; do
    vars+=("$1")
    shift
  done
  shift
  rm -rf "$dir/tmp" && mkdir "$dir/tmp"
  : > "$dir/seen"
  set +e
  out=$(cd "$clone" && env TMPDIR="$dir/tmp" PUSH_SEEN="$dir/seen" PUSH_NEED_KEY=1 \
    GITHUB_REPOSITORY=example/repo DEPLOY_KEY="$(<"$work/deploy")" GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0="url.$dir/origin.git.insteadOf" GIT_CONFIG_VALUE_0="git@github.com:example/repo.git" \
    "${vars[@]}" "$release_push" "$@" 2>&1)
  rc=$?
  set -e
  seen=$(<"$dir/seen")
  left=$(find "$dir/tmp" -mindepth 1 | wc -l)
}

tagged() {
  local clone=$1
  shift
  set +e
  out=$(cd "$clone" && "$release_push" tagged "$@" 2>"$work/tagged.err")
  rc=$?
  set -e
  err=$(<"$work/tagged.err")
}

echo "Case 9: tagged finds the tag an earlier attempt pushed for this checkout, and only that"
setup "$work/c9"
clone="$work/c9/a"
seed=$(git -C "$clone" rev-parse HEAD)
tagged "$clone" pkg-v
check "no tag: exits 0" "$(is "$rc" 0)"
check "no tag: prints nothing" "$(is "$out" "")"
# What one release run leaves: its tag on the commit it released, which is the commit the run
# checked out, since `tag` tags $GITHUB_SHA and commits nothing.
git -C "$clone" tag pkg-v1.0.1
tagged "$clone" pkg-v
check "the tag on HEAD: printed" "$(is "$rc $out" "0 pkg-v1.0.1")"
git -C "$clone" tag other-v2.0.1
tagged "$clone" other-v
check "each prefix finds its own package's tag" "$(is "$out" other-v2.0.1)"
tagged "$clone" pkg-v
check "another package's tag on the same commit changes nothing" "$(is "$out" pkg-v1.0.1)"
git -C "$clone" tag pkg-v1.0.2
tagged "$clone" pkg-v
check "two tags of the prefix on HEAD: the newer version" "$(is "$out" pkg-v1.0.2)"
git -C "$clone" tag -d pkg-v1.0.2 >/dev/null
change "$clone" packages/pkg/index.js "fix: later change"
later=$(git -C "$clone" rev-parse HEAD)
git -C "$clone" tag pkg-v1.1.0
git -C "$clone" checkout -q --detach "$seed"
tagged "$clone" pkg-v
check "a later release on a descendant is not this checkout's" "$(is "$out" pkg-v1.0.1)"
git -C "$clone" checkout -q --detach "$later"
tagged "$clone" pkg-v
check "the later run's checkout finds its own tag" "$(is "$out" pkg-v1.1.0)"
git -C "$clone" checkout -q --detach "$seed"
jq '.version = "1.0.3"' "$clone/packages/pkg/package.json" > "$clone/tmp.json" \
  && mv "$clone/tmp.json" "$clone/packages/pkg/package.json"
sed -i '/^    "packages\/pkg": {$/,/^    },$/ s/^      "version": "[^"]*",$/      "version": "1.0.3",/' "$clone/bun.lock"
git -C "$clone" commit -q -am "chore: release pkg v1.0.3 [skip ci]"
git -C "$clone" tag pkg-v1.0.3
git -C "$clone" checkout -q --detach "$seed"
tagged "$clone" pkg-v
check "a tag on a child of HEAD that changes the manifest and the lockfile alone is skipped" "$(is "$out" pkg-v1.0.1)"

echo
echo "Case 10: tagged refuses a release tag whose name is not <prefix>X.Y.Z"
setup "$work/c10"
clone="$work/c10/a"
seed=$(git -C "$clone" rev-parse HEAD)
# shellcheck disable=SC2016 # literal $(…): git accepts it in a tag name
git -C "$clone" tag 'pkg-v1.0.1$(id>pwned)'
tagged "$clone" pkg-v
check "a command substitution on HEAD: exits 1" "$(is "$rc" 1)"
check "a command substitution on HEAD: prints no tag" "$(is "$out" "")"
check "a command substitution on HEAD: the error names the tag" "$(contains "$err" '^::error::release-push.sh tagged: pkg-v1\.0\.1.*id.*pwned.*, the release tag for this checkout, is not pkg-vX\.Y\.Z; refusing it$')"
check "a command substitution on HEAD: nothing in it ran" "$([ ! -e "$clone/pwned" ] && echo true || echo false)"
# shellcheck disable=SC2016 # literal $(…), the tag's name
git -C "$clone" tag -d 'pkg-v1.0.1$(id>pwned)' >/dev/null
git -C "$clone" tag pkg-v1.0.0-rc.1
tagged "$clone" pkg-v
check "a pre-release on HEAD: exits 1" "$(is "$rc" 1)"
check "a pre-release on HEAD: prints no tag" "$(is "$out" "")"
check "a pre-release on HEAD: the error names the tag" "$(contains "$err" '^::error::release-push.sh tagged: pkg-v1\.0\.0-rc\.1, the release tag for this checkout, is not pkg-vX\.Y\.Z; refusing it$')"
git -C "$clone" tag -d pkg-v1.0.0-rc.1 >/dev/null
# A leading zero, which release-bump.sh's arithmetic would read as octal.
for name in pkg-v1.010.0 pkg-v01.0.0; do
  git -C "$clone" tag "$name"
  tagged "$clone" pkg-v
  check "a leading zero on HEAD ($name): exits 1" "$(is "$rc" 1)"
  check "a leading zero on HEAD ($name): prints no tag" "$(is "$out" "")"
  check "a leading zero on HEAD ($name): the error names the tag" "$(contains "$err" "^::error::release-push.sh tagged: ${name//./\\.}, the release tag for this checkout, is not pkg-vX\.Y\.Z; refusing it$")"
  git -C "$clone" tag -d "$name" >/dev/null
done
git -C "$clone" tag pkg-v1.0.0
tagged "$clone" pkg-v
check "a zero field is plain: pkg-v1.0.0 on HEAD, printed" "$(is "$rc $out" "0 pkg-v1.0.0")"
git -C "$clone" tag -d pkg-v1.0.0 >/dev/null
# Git refuses a tag name holding a space or a newline, and ignores a ref file
# forged with one, so `tagged` is never handed either.
for name in 'pkg-v1.0.2 x' $'pkg-v1.0.2\nx'; do
  printf -v shown '%q' "$name"
  check "git refuses to create the tag $shown" "$(git -C "$clone" tag "$name" 2>/dev/null && echo false || echo true)"
  printf '%s\n' "$seed" > "$clone/.git/refs/tags/$name"
done
tagged "$clone" pkg-v
check "forged refs with a space and a newline: exits 0" "$(is "$rc" 0)"
check "forged refs with a space and a newline: prints no tag" "$(is "$out" "")"
check "forged refs with a space and a newline: git ignores both" "$(is "$(printf '%s\n' "$err" | { grep -c '^warning: ignoring ref with broken name refs/tags/pkg-v1\.0\.2' || true; })" 2)"

echo
echo "Case 10b: version releases the tag an earlier attempt pushed, else the bump since the newest tag"
# The stub npm, first on PATH. It logs each call to $NPM_TEST_DIR/npm-calls as
# one line, each argument in brackets, and answers as npm does with --json: the
# version as a JSON string on stdout, or a failure as a JSON object whose
# .error.code names it, on stdout whatever its log lines on stderr show.
# $NPM_TEST_FAIL picks the failure: 404 (a package npm does not have), 404-silent
# (the same under loglevel=silent, no log line), 404-color (the same with colour
# forced on stderr), network (a registry it cannot reach), and bare (no output).
mkdir -p "$work/bin"
cat > "$work/bin/npm" <<'NPM'
#!/usr/bin/env bash
{ printf '[%s]' "$@"; printf '\n'; } >> "$NPM_TEST_DIR/npm-calls"
json=false
for arg in "$@"; do [ "$arg" != --json ] || json=true; done
answer() { ! "$json" || printf '{\n  "error": {\n    "code": "%s",\n    "summary": "%s"\n  }\n}\n' "$1" "$2"; }
case ${NPM_TEST_FAIL:-} in
  '') if "$json"; then printf '"%s"\n' "$NPM_TEST_VERSION"; else echo "$NPM_TEST_VERSION"; fi ;;
  404)
    answer E404 'Not Found - GET https://registry.npmjs.org/@example%2fpkg - Not found'
    printf 'npm error code E404\nnpm error 404 Not Found - GET https://registry.npmjs.org/@example%%2fpkg - Not found\n' >&2
    exit 1 ;;
  404-silent)
    answer E404 'Not Found - GET https://registry.npmjs.org/@example%2fpkg - Not found'
    exit 1 ;;
  404-color)
    answer E404 'Not Found - GET https://registry.npmjs.org/@example%2fpkg - Not found'
    printf '\033[1mnpm\033[22m \033[31merror\033[39m \033[94mcode\033[39m E404\n' >&2
    exit 1 ;;
  network)
    answer ECONNREFUSED 'FetchError: request to https://registry.npmjs.org/@example%2fpkg failed'
    printf 'npm error code ECONNREFUSED\nnpm error FetchError: request to https://registry.npmjs.org/@example%%2fpkg failed\n' >&2
    exit 1 ;;
  *) exit 1 ;;
esac
NPM
chmod +x "$work/bin/npm"
# version_run <clone> <arg>...: runs `release-push.sh version <arg>...` from
# <clone>, with the job summary at $work/version.summary and the stub npm's log
# emptied first; leaves its exit code in rc, its stdout (the output lines) in
# out, its stderr in err, the summary in summary_md and npm's calls in npm_calls.
version_run() {
  local clone=$1
  shift
  : > "$work/version.summary"
  : > "$work/npm-calls"
  set +e
  out=$(cd "$clone" && GITHUB_STEP_SUMMARY="$work/version.summary" NPM_TEST_DIR="$work" \
    PATH="$work/bin:$PATH" "$release_push" version "$@" 2>"$work/version.err")
  rc=$?
  set -e
  err=$(<"$work/version.err")
  summary_md=$(<"$work/version.summary")
  npm_calls=$(<"$work/npm-calls")
}
outputs() { printf 'version=%s\ntag=%s\nskip=%s' "$@"; }
setup "$work/v"
clone="$work/v/a"
seed=$(git -C "$clone" rev-parse HEAD)
git -C "$clone" tag pkg-v1.0.0
version_run "$clone" pkg-v -- packages/pkg/
check "a tag on HEAD: exits 0" "$(is "$rc" 0)"
check "a tag on HEAD: prints its version, the tag and skip=false, nothing else" "$(is "$out" "$(outputs 1.0.0 pkg-v1.0.0 false)")"
check "a tag on HEAD: says it was already pushed" "$(contains "$err" '^Releasing pkg-v1\.0\.0, already pushed for this checkout$')"
vb="$work/v/b"
vb_sha=$(git -C "$vb" rev-parse HEAD)
set +e
(cd "$vb" && GITHUB_SHA="$vb_sha" "$release_push" tag 1.0.1 pkg-v1.0.1) >/dev/null 2>&1
rc=$?
set -e
check "tag on this checkout: exits 0" "$(is "$rc" 0)"
check "tag on this checkout: committed nothing, leaving the work tree as it was" \
  "$(is "$(git -C "$vb" rev-parse HEAD)|$(git -C "$vb" status --porcelain)" "$vb_sha|")"
version_run "$vb" pkg-v -- packages/pkg/
check "the tag tag made on HEAD: its version, the tag and skip=false" "$(is "$rc $out" "0 $(outputs 1.0.1 pkg-v1.0.1 false)")"
check "the tag tag made on HEAD: says it was already pushed" "$(contains "$err" '^Releasing pkg-v1\.0\.1, already pushed for this checkout$')"
change "$vb" packages/pkg/index.js "fix: a bug after the release"
version_run "$vb" pkg-v -- packages/pkg/
check "a commit after the tag: the next version from the tag alone" "$(is "$rc $out" "0 $(outputs 1.0.2 pkg-v1.0.2 false)")"
check "a commit after the tag: logs the bump from that tag" "$(contains "$err" '^Bumping pkg-v1\.0\.1 -> pkg-v1\.0\.2$')"
change "$clone" packages/pkg/index.js "feat: add an export"
feat=$(git -C "$clone" rev-parse HEAD)
version_run "$clone" pkg-v -- packages/pkg/
check "a feat: commit since the tag: exits 0" "$(is "$rc" 0)"
check "a feat: commit since the tag: bumps minor" "$(is "$out" "$(outputs 1.1.0 pkg-v1.1.0 false)")"
check "a feat: commit since the tag: logs the bump" "$(contains "$err" '^Bumping pkg-v1\.0\.0 -> pkg-v1\.1\.0$')"
git -C "$clone" checkout -q --detach pkg-v1.0.0
change "$clone" packages/pkg/index.js "fix: a bug"
fix=$(git -C "$clone" rev-parse HEAD)
version_run "$clone" pkg-v -- packages/pkg/
check "a fix: commit since the tag: bumps patch" "$(is "$rc $out" "0 $(outputs 1.0.1 pkg-v1.0.1 false)")"
git -C "$clone" checkout -q --detach pkg-v1.0.0
change "$clone" packages/pkg/README.md "docs: explain it"
docs=$(git -C "$clone" rev-parse HEAD)
version_run "$clone" pkg-v -- packages/pkg/
check "a docs: commit alone: exits 0, skipping, with an empty version and tag" "$(is "$rc $out" "0 $(outputs '' '' true)")"
check "a docs: commit alone: the notice names the tag" "$(contains "$err" '^::notice title=No release published::No version-bumping commits since pkg-v1\.0\.0$')"
check "a docs: commit alone: the job summary says the same" "$(is "$summary_md" '**No release published** — No version-bumping commits since pkg-v1.0.0')"
git -C "$clone" checkout -q --detach pkg-v1.0.0
change "$clone" README.md "feat: elsewhere in the repository"
version_run "$clone" pkg-v -- packages/pkg/
check "a commit outside the paths: exits 0, skipping" "$(is "$rc $out" "0 $(outputs '' '' true)")"
check "a commit outside the paths: says so plainly" "$(contains "$err" "^No commits in the release's paths since pkg-v1\.0\.0$")"
check "a commit outside the paths: no notice, no job summary" "$(is "$(contains "$err" '::notice')|$summary_md" 'false|')"
git -C "$clone" checkout -q --detach pkg-v1.0.0
change "$clone" docs/guide.md "docs: a guide the package ships"
version_run "$clone" pkg-v --patch-path docs/ -- packages/pkg/ docs/
check "a docs: commit on a --patch-path: bumps patch" "$(is "$rc $out" "0 $(outputs 1.0.1 pkg-v1.0.1 false)")"
git clone -q "$work/v/origin.git" "$work/v/c"
identity "$work/v/c"
change "$work/v/c" packages/pkg/index.js "fix: a bug"
NPM_TEST_VERSION=2.3.4 version_run "$work/v/c" pkg-v --first-npm @example/pkg -- packages/pkg/
check "no tag, --first-npm: exits 0" "$(is "$rc" 0)"
check "no tag, --first-npm: bumps npm's version over the whole history" "$(is "$out" "$(outputs 2.3.5 pkg-v2.3.5 false)")"
check "no tag, --first-npm: asked npm for the package's version, as JSON" "$(is "$npm_calls" '[view][--json][@example/pkg][version]')"
check "no tag, --first-npm: logs the bump from npm's version" "$(contains "$err" '^Bumping v2\.3\.4 -> pkg-v2\.3\.5$')"
# npm has no such package whatever its log lines say: its JSON code is E404 with them, with none
# under loglevel=silent, and with them coloured.
for fail in 404 404-silent 404-color; do
  NPM_TEST_FAIL=$fail version_run "$work/v/c" pkg-v --first-npm @example/pkg -- packages/pkg/
  check "no tag, npm has no such package ($fail): starts from 0.0.0" "$(is "$rc $out" "0 $(outputs 0.0.1 pkg-v0.0.1 false)")"
done
NPM_TEST_FAIL=network version_run "$work/v/c" pkg-v --first-npm @example/pkg -- packages/pkg/
check "no tag, npm unreachable: exits 1 printing nothing, never a line from 0.0.0" "$(is "$rc|$out" "1|")"
check "no tag, npm unreachable: the error names npm's own code, then its output" \
  "$(is "$(contains "$err" '^::error::release-push\.sh version: npm view @example/pkg failed with ECONNREFUSED, not E404, so the version npm carries is unknown')|$(contains "$err" '"code": "ECONNREFUSED"')" "true|true")"
NPM_TEST_FAIL=bare version_run "$work/v/c" pkg-v --first-npm @example/pkg -- packages/pkg/
check "no tag, npm failing with no output: exits 1 printing nothing, saying npm gave no code" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push\.sh version: npm view @example/pkg failed with no error code in its JSON answer, not E404')" "1||true")"
# Without jq on PATH nothing can read npm's JSON answer, so npm is never asked: the refusal names
# the missing tool, never a bad answer from npm, whether npm would have given a version or E404.
# $work/no-jq holds a link to each command on PATH but jq. The control runs that PATH with a link
# to jq beside it and releases, so jq is the one command it lacks that this path runs.
mkdir -p "$work/no-jq" "$work/jq-only"
IFS=: read -ra path_dirs <<<"$PATH"
for path_dir in "${path_dirs[@]}"; do
  [[ $path_dir == /* ]] || continue
  for path_tool in "$path_dir"/*; do
    tool_name=${path_tool##*/}
    if [ "$tool_name" != jq ] && [ -x "$path_tool" ] && [ ! -d "$path_tool" ] && [ ! -L "$work/no-jq/$tool_name" ]; then
      ln -s "$path_tool" "$work/no-jq/$tool_name"
    fi
  done
done
# jq is linked by its real path: `command -v jq` answers a relative path where a relative PATH entry
# holds jq, and a link to it from $work/jq-only would point at nothing, failing the control.
jq_path=$(realpath "$(command -v jq)")
ln -s "$jq_path" "$work/jq-only/jq"
check "no jq on PATH: the PATH under test finds git and no jq" \
  "$(is "$(PATH="$work/no-jq" command -v git >/dev/null && echo git)|$(PATH="$work/no-jq" command -v jq || echo none)" "git|none")"
NPM_TEST_VERSION=2.3.4 PATH="$work/no-jq:$work/jq-only" version_run "$work/v/c" pkg-v --first-npm @example/pkg -- packages/pkg/
check "no jq on PATH, control: the same PATH with jq beside it bumps npm's version" \
  "$(is "$rc|$out" "0|$(outputs 2.3.5 pkg-v2.3.5 false)")"
for fail in '' 404; do
  NPM_TEST_FAIL=$fail NPM_TEST_VERSION=2.3.4 PATH="$work/no-jq" version_run "$work/v/c" pkg-v --first-npm @example/pkg -- packages/pkg/
  check "no tag, --first-npm, no jq on PATH (npm answering ${fail:-a version}): exits 1 printing nothing, naming jq" \
    "$(is "$rc|$out|$(contains "$err" '^::error::release-push\.sh version: jq is not on PATH, ')" "1||true")"
  check "no tag, --first-npm, no jq on PATH (npm answering ${fail:-a version}): npm is never asked, nor its answer blamed" \
    "$(is "$npm_calls|$(contains "$err" 'answered no version string')|$(contains "$err" 'no error code')" "|false|false")"
done
# @sjawhar/claude-envoy's own case, which release.yaml's claude_envoy_build runs: npm carries a
# 0.0.0 placeholder of the package, so npm answers and the fallback above is never reached, and
# no claude-envoy-v tag exists yet. The first release comes from the whole history of the paths,
# not from the newest commit alone: the fix: above and the feat: below are both in the range, so
# it bumps the minor rather than failing for the missing tag or skipping for an empty range.
change "$work/v/c" packages/pkg/index.js "feat: an export before the first release"
NPM_TEST_VERSION=0.0.0 version_run "$work/v/c" pkg-v --first-npm @example/pkg -- packages/pkg/
check "no tag, npm's 0.0.0 placeholder: exits 0" "$(is "$rc" 0)"
check "no tag, npm's 0.0.0 placeholder: the first release reads the whole history" \
  "$(is "$out" "$(outputs 0.1.0 pkg-v0.1.0 false)")"
check "no tag, npm's 0.0.0 placeholder: asked npm for the package's version, as JSON" "$(is "$npm_calls" '[view][--json][@example/pkg][version]')"
check "no tag, npm's 0.0.0 placeholder: logs the bump from the placeholder" "$(contains "$err" '^Bumping v0\.0\.0 -> pkg-v0\.1\.0$')"
version_run "$work/v/c" pkg-v -- packages/pkg/
check "no tag, no --first-npm: exits 1 printing nothing" "$(is "$rc|$out" "1|")"
check "no tag, no --first-npm: the error says a release line starts from a tag" \
  "$(contains "$err" "^::error::release-push.sh version: no pkg-v\* tag; a release line starts from a tag (push pkg-v0\.0\.0 on the first release's parent commit)$")"
# --expect: what the build job handed against what the tags give now. Another
# run that took the tag first leaves nothing on stdout, no ::error:: and one
# ::notice, and exits 3 when nothing of this checkout is left to release or 4
# when its commits still need a release.
git -C "$clone" checkout -q --detach "$fix"
version_run "$clone" pkg-v --expect 1.0.1 -- packages/pkg/
check "--expect, the tags agree: exits 0 with the three lines" "$(is "$rc $out" "0 $(outputs 1.0.1 pkg-v1.0.1 false)")"
git -C "$clone" checkout -q --detach "$feat"
version_run "$clone" pkg-v --expect 1.0.1 -- packages/pkg/
check "--expect, the tags give another version: exits 4 printing nothing" "$(is "$rc|$out" "4|")"
check "--expect, the tags give another version: the notice names both and says a new run must build them" \
  "$(contains "$err" '^::notice title=Version taken by another run::release-push\.sh version: the build job handed v1\.0\.1; the tags now give 1\.1\.0: another run took the tag first, and this checkout holds commits no release holds yet, so a new run must compute the version again and build them$')"
check "--expect, the tags give another version: no error, no bump logged" "$(is "$(contains "$err" '::error')|$(contains "$err" 'Bumping')" 'false|false')"
git -C "$clone" checkout -q --detach "$docs"
version_run "$clone" pkg-v --expect 1.0.1 -- packages/pkg/
check "--expect where there is nothing to release: exits 3 printing nothing" "$(is "$rc|$out" "3|")"
check "--expect where there is nothing to release: the notice says nothing is left" \
  "$(contains "$err" '^::notice title=Nothing left to release::release-push\.sh version: the build job handed v1\.0\.1; the tags now give nothing to release: another run took the tag first, and nothing of this checkout is left to release$')"
check "--expect where there is nothing to release: no error, no other notice, no job summary" \
  "$(is "$(contains "$err" '::error')|$(contains "$err" 'No release published')|$summary_md" 'false|false|')"
git -C "$clone" checkout -q --detach pkg-v1.0.0
change "$clone" packages/pkg/index.js "fix: the first bug"
first=$(git -C "$clone" rev-parse HEAD)
change "$clone" packages/pkg/index.js "fix: the second bug"
second=$(git -C "$clone" rev-parse HEAD)
git -C "$clone" tag pkg-v1.0.1 "$first"
version_run "$clone" pkg-v --expect 1.0.1 -- packages/pkg/
check "--expect, another run tagged an ancestor first: exits 4, the tags giving 1.0.2" \
  "$(is "$rc|$out|$(contains "$err" 'the tags now give 1\.0\.2: another run took the tag first, and this checkout holds commits no release holds yet')" '4||true')"
change "$clone" packages/pkg/index.js "feat: an export after the second fix"
version_run "$clone" pkg-v --expect 1.1.0 -- packages/pkg/
check "--expect, another run tagged an ancestor but the version handed is still next: exits 0 with the three lines" \
  "$(is "$rc $out" "0 $(outputs 1.1.0 pkg-v1.1.0 false)")"
git -C "$clone" tag -d pkg-v1.0.1 >/dev/null
git -C "$clone" tag pkg-v1.0.1 "$second"
git -C "$clone" checkout -q --detach "$first"
version_run "$clone" pkg-v --expect 1.0.1 -- packages/pkg/
check "--expect, another run tagged a descendant first: exits 3, nothing left to release" \
  "$(is "$rc|$out|$(contains "$err" 'the tags now give nothing to release: another run took the tag first, and nothing of this checkout is left to release')" '3||true')"
git -C "$clone" tag -d pkg-v1.0.1 >/dev/null
git -C "$clone" tag pkg-v1.0.2 "$first"
version_run "$clone" pkg-v --expect 1.0.1 -- packages/pkg/
check "--expect, another run tagged this checkout with another version: exits 3 printing nothing" "$(is "$rc|$out" '3|')"
check "--expect, another run tagged this checkout with another version: the notice names its tag" \
  "$(contains "$err" '^::notice title=Released by another run::release-push\.sh version: the build job handed v1\.0\.1; another run took the tag first and released this checkout as pkg-v1\.0\.2$')"
version_run "$clone" pkg-v --expect 1.0.2 -- packages/pkg/
check "--expect, the tag on this checkout is the version handed: exits 0, releasing it again" \
  "$(is "$rc|$out|$(contains "$err" '^Releasing pkg-v1\.0\.2, already pushed for this checkout$')" "0|$(outputs 1.0.2 pkg-v1.0.2 false)|true")"
git -C "$clone" tag -d pkg-v1.0.2 >/dev/null
git -C "$clone" checkout -q --detach "$feat"
git -C "$clone" tag pkg-v1.0.0-rc.1 "$seed"
version_run "$clone" pkg-v -- packages/pkg/
check "a pre-release as the newest tag: exits 2 printing nothing" "$(is "$rc|$out" "2|")"
check "a pre-release as the newest tag: release-bump.sh's refusal names it" \
  "$(contains "$err" '^::error::release-bump.sh: previous version 1\.0\.0-rc\.1 (range pkg-v1\.0\.0-rc\.1\.\.HEAD) is not a plain X\.Y\.Z version; refusing it$')"
version_run "$clone" pkg-v --expect 1.0.1 -- packages/pkg/
check "a pre-release as the newest tag, with --expect: exits 2, never 3 or 4, and says nothing of another run" \
  "$(is "$rc|$out|$(contains "$err" '::notice title=')" '2||false')"
git -C "$clone" tag -d pkg-v1.0.0-rc.1 >/dev/null
# A release-bump.sh that fails with a status --expect's caller reads as another run's tag (GNU
# sed, which it pipes into, exits 4 on an I/O error) fails the version step with 1 instead.
mkdir -p "$work/bump4"
cp "$release_push" "$work/bump4/release-push.sh"
printf '%s\n' '#!/usr/bin/env bash' 'echo "sed: couldn'"'"'t flush stdout: No space left on device" >&2' 'exit 4' > "$work/bump4/release-bump.sh"
chmod +x "$work/bump4/release-bump.sh"
set +e
out=$(cd "$clone" && "$work/bump4/release-push.sh" version pkg-v --expect 1.0.1 -- packages/pkg/ 2>"$work/version.err")
rc=$?
set -e
check "a release-bump.sh that exits 4: version --expect exits 1, never 4, printing nothing" "$(is "$rc|$out" '1|')"
version_run "$clone" 'pkg v' -- packages/pkg/
check "a prefix with a space: exits 2 printing nothing" "$(is "$rc|$out" "2|")"
check "a prefix with a space: the error names it" "$(contains "$err" '^::error::release-push.sh version: tag prefix pkg\\ v holds more than letters, digits')"
# shellcheck disable=SC2016 # literal $(…), the prefix under test
version_run "$clone" 'pkg-v$(id>pwned)' -- packages/pkg/
check "a prefix with a command substitution: exits 2 printing nothing" "$(is "$rc|$out" "2|")"
check "a prefix with a command substitution: the error names it" "$(contains "$err" '^::error::release-push.sh version: tag prefix pkg-v.*id.*pwned.* holds more than')"
check "a prefix with a command substitution: nothing in it ran" "$([ ! -e "$clone/pwned" ] && echo true || echo false)"
version_run "$clone" pkg-v --expect abc -- packages/pkg/
check "--expect abc: exits 2 printing nothing" "$(is "$rc|$out" "2|")"
check "--expect abc: the error names it" "$(contains "$err" '^::error::release-push.sh version: --expect abc is not X\.Y\.Z')"
version_run "$clone" pkg-v --bogus -- packages/pkg/
check "an unknown option: exits 2 printing nothing, with the usage" "$(is "$rc|$out|$(contains "$err" '^::error::release-push.sh version: unknown option --bogus; usage: release-push.sh version ')" "2||true")"

echo
echo "Case 10b2: version-paths prints the paths version reads, after the options version takes"
# version_paths_run <arg>...: runs `release-push.sh version-paths <arg>...` from $work, which is
# no repository, since the command reads none; leaves its exit code in rc, its stdout with each
# NUL shown as a | in out, and its stderr in err.
version_paths_run() {
  set +e
  (cd "$work" && "$release_push" version-paths "$@" >"$work/version-paths.out" 2>"$work/version-paths.err")
  rc=$?
  set -e
  out=$(tr '\0' '|' <"$work/version-paths.out")
  err=$(<"$work/version-paths.err")
}
version_paths_run pkg-v --first-npm @example/pkg --expect 1.0.1 --patch-path docs/ -- packages/pkg/ 'a path' docs/ '*'
check "paths: exits 0, saying nothing on stderr" "$(is "$rc|$err" '0|')"
check "paths: prints each word after --, each ended by a NUL, and none of the options" "$(is "$out" 'packages/pkg/|a path|docs/|*|')"
version_paths_run pkg-v --patch-path docs/ --
check "no word after --: exits 0 printing nothing, not even a NUL" \
  "$(is "$rc|$([ -s "$work/version-paths.out" ] && echo printed || echo empty)" '0|empty')"
version_paths_run pkg-v --bogus -- packages/pkg/
check "an unknown option: exits 2 printing nothing, with the usage, as version refuses it" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push.sh version-paths: unknown option --bogus; usage: release-push.sh version-paths ')" "2||true")"
version_paths_run pkg-v packages/pkg/
check "a path with no -- before it: exits 2 printing nothing, an unknown option as version reads it" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push.sh version-paths: unknown option packages/pkg/; usage: ')" "2||true")"
version_paths_run pkg-v --patch-path
check "an option without its value: exits 2 printing nothing" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push.sh version-paths: --patch-path needs a value; usage: ')" "2||true")"
version_paths_run pkg-v --expect abc -- packages/pkg/
check "--expect abc: exits 2 printing nothing, as version refuses it" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push.sh version-paths: --expect abc is not X\.Y\.Z')" "2||true")"
version_paths_run 'pkg v' -- packages/pkg/
check "a prefix with a space: exits 2 printing nothing" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push.sh version-paths: tag prefix pkg\\ v holds more than letters, digits')" "2||true")"
version_paths_run
check "no tag prefix: exits 2 printing nothing" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push.sh version-paths: a tag prefix is needed; usage: ')" "2||true")"

echo
echo "Case 10c: tag makes the release tag on \$GITHUB_SHA, committing nothing and pushing nothing"
# tag_run <clone> <version> <tag> [<sha>]: runs `release-push.sh tag <version> <tag>` from <clone>
# with $GITHUB_SHA naming <clone>'s HEAD, as the publish job runs it from the run's commit, or
# naming <sha> when one is given (the empty string for a $GITHUB_SHA set to nothing). Leaves its
# exit code in rc and its combined output in out.
tag_run() {
  local clone=$1 v=$2 tag=$3 sha=${4-}
  [ $# -ge 4 ] || sha=$(git -C "$clone" rev-parse HEAD)
  set +e
  out=$(cd "$clone" && env GITHUB_SHA="$sha" "$release_push" tag "$v" "$tag" 2>&1)
  rc=$?
  set -e
}
state() {
  git -C "$1" rev-parse HEAD
  git -C "$1" rev-list --count HEAD
  git -C "$1" ls-tree -r HEAD -- packages bun.lock
  git -C "$1" status --porcelain
}
setup "$work/t"
clone="$work/t/a"
mkdir -p "$clone/packages/other"
printf '{\n  "name": "other",\n  "version": "2.0.0"\n}\n' > "$clone/packages/other/package.json"
git -C "$clone" add -A
git -C "$clone" commit -q -m "feat: add other"
git -C "$clone" push -q origin main
run=$(git -C "$clone" rev-parse HEAD)
before=$(state "$clone")
tag_run "$clone" 1.0.1 pkg-v1.0.1
check "tags: exits 0" "$(is "$rc" 0)"
check "tags: the tag names \$GITHUB_SHA" "$(is "$(git -C "$clone" rev-list -n 1 pkg-v1.0.1)" "$run")"
check "tags: no commit is added and the manifests and the lockfile are untouched" "$(is "$(state "$clone")" "$before")"
check "tags: origin has no tag" "$(is "$(git -C "$work/t/origin.git" tag -l)" "")"
check "tags: origin/main is untouched" "$(is "$(git -C "$work/t/origin.git" rev-parse main)" "$run")"
tag_run "$clone" 1.0.1 pkg-v1.0.1
check "the tag already on this commit: exits 0, reusing it" \
  "$(is "$rc|$(contains "$out" '^Tag pkg-v1\.0\.1 already exists for version 1\.0\.1; reusing it$')" '0|true')"
check "the tag already on this commit: still no commit, and still nothing on origin" \
  "$(is "$(state "$clone")|$(git -C "$work/t/origin.git" tag -l)" "$before|")"
change "$clone" packages/pkg/index.js "fix: a later commit"
later=$(git -C "$clone" rev-parse HEAD)
before=$(state "$clone")
tag_run "$clone" 1.0.1 pkg-v1.0.1
check "the tag on another commit: exits 1" "$(is "$rc" 1)"
check "the tag on another commit: the error names both commits" \
  "$(contains "$out" "^::error::release-push\.sh tag: tag pkg-v1\.0\.1 already exists on $run, not $later, the commit this run releases$")"
check "the tag on another commit: the tag still names the commit it named" \
  "$(is "$(git -C "$clone" rev-list -n 1 pkg-v1.0.1)" "$run")"
check "the tag on another commit: nothing else is tagged and nothing is committed" \
  "$(is "$(git -C "$clone" tag -l)|$(state "$clone")" "pkg-v1.0.1|$before")"
for v in 1.0 1.0.1-rc.1 01.0.0; do
  tag_run "$clone" "$v" "pkg-v$v"
  check "a version that is not X.Y.Z ($v): exits 1" "$(is "$rc" 1)"
  check "a version that is not X.Y.Z ($v): the error names it" \
    "$(contains "$out" "^::error::release-push.sh tag: the release version ${v//./\\.} is not X\.Y\.Z")"
  check "a version that is not X.Y.Z ($v): nothing is tagged" "$(is "$(git -C "$clone" tag -l)" pkg-v1.0.1)"
done
for bad in '' not-a-sha "${run:0:12}" "${run^^}"; do
  printf -v shown '%q' "$bad"
  tag_run "$clone" 1.0.2 pkg-v1.0.2 "$bad"
  check "a \$GITHUB_SHA that is not 40 lower-case hex ($shown): exits 1" "$(is "$rc" 1)"
  check "a \$GITHUB_SHA that is not 40 lower-case hex ($shown): the error names it" \
    "$(contains "$out" '^::error::release-push.sh tag: GITHUB_SHA names the commit this run releases; ')"
  check "a \$GITHUB_SHA that is not 40 lower-case hex ($shown): nothing is tagged" "$(is "$(git -C "$clone" tag -l)" pkg-v1.0.1)"
done
set +e
out=$(cd "$clone" && env -u GITHUB_SHA "$release_push" tag 1.0.2 pkg-v1.0.2 2>&1)
rc=$?
set -e
check "an unset \$GITHUB_SHA: exits 1 naming it, with nothing tagged" \
  "$(is "$rc|$(contains "$out" '^::error::release-push.sh tag: GITHUB_SHA names the commit this run releases; ')|$(git -C "$clone" tag -l)" '1|true|pkg-v1.0.1')"
setup "$work/t2"
run=$(git -C "$work/t2/a" rev-parse HEAD)
git -C "$work/t2/b" tag pkg-v1.2.0
git -C "$work/t2/b" push -q origin pkg-v1.2.0
before=$(state "$work/t2/a")
tag_run "$work/t2/a" 1.2.0 pkg-v1.2.0
check "a tag another attempt pushed for this commit: fetched and reused" \
  "$(is "$rc|$(contains "$out" '^Tag pkg-v1\.2\.0 already exists for version 1\.2\.0; reusing it$')|$(state "$work/t2/a")" "0|true|$before")"
change "$work/t2/b" README.md "fix: another commit"
other=$(git -C "$work/t2/b" rev-parse HEAD)
git -C "$work/t2/b" tag pkg-v1.3.0
git -C "$work/t2/b" push -q origin pkg-v1.3.0
tag_run "$work/t2/a" 1.3.0 pkg-v1.3.0
check "a tag another run pushed for another commit: refused, naming both" \
  "$(is "$rc|$(contains "$out" "^::error::release-push\.sh tag: tag pkg-v1\.3\.0 already exists on $other, not $run, the commit this run releases$")" '1|true')"
check "a tag another run pushed for another commit: the clone made no tag of its own" \
  "$(is "$(git -C "$work/t2/a" tag -l)" "pkg-v1.2.0"$'\n'"pkg-v1.3.0")"
check "tag pushes nothing: origin holds only the tags the other clone pushed" \
  "$(is "$(git -C "$work/t2/origin.git" tag -l)" "pkg-v1.2.0"$'\n'"pkg-v1.3.0")"
# A clone that fetched only its own history, as release-envoy-listener.yaml's release jobs do,
# keeps the remote's refspec of every branch: tag fetches the tags alone, so a branch the clone
# never fetched stays unfetched while a newly pushed tag arrives.
git -C "$work/t2/b" push -q origin HEAD:refs/heads/side
git -C "$work/t2/b" tag pkg-v1.4.0
git -C "$work/t2/b" push -q origin pkg-v1.4.0
tag_run "$work/t2/a" 1.4.0 pkg-v1.4.0
check "tag fetches the tags and no branch: the new tag arrives, refused as another commit's, and origin/side is not fetched" \
  "$(is "$rc|$(git -C "$work/t2/a" rev-list -n 1 pkg-v1.4.0)|$(git -C "$work/t2/a" for-each-ref refs/remotes/origin/side)" "1|$other|")"

echo
echo "Case 10d: tagged and tag take X.Y.Z-infra8591.N under the AWS provider's prefix, and that prefix nothing else"
# The patched AWS provider plugin's own releases, envoy-infra-aws-v<version>, carry a build number N
# after the Pulumi AWS release they are built from. Each malformed provider version below is named
# by what is wrong with it.
provider_malformed=(
  "no build number=7.50.0"
  "no N=7.50.0-infra8591"
  "an N of 0=7.50.0-infra8591.0"
  "an N with a leading zero=7.50.0-infra8591.01"
  "a base with a leading zero=07.50.0-infra8591.1"
  "a base of two fields=7.50-infra8591.1"
  "another issue's base=7.50.0-infra8592.1"
  "an extra suffix=7.50.0-infra8591.1-rc.1"
  "an extra field=7.50.0-infra8591.1.2"
)
setup "$work/pv"
clone="$work/pv/a"
head_sha=$(git -C "$clone" rev-parse HEAD)
git -C "$clone" tag envoy-infra-aws-v7.50.0-infra8591.1
tagged "$clone" envoy-infra-aws-v
check "tagged: the provider's tag on HEAD is printed" "$(is "$rc $out" "0 envoy-infra-aws-v7.50.0-infra8591.1")"
tagged "$clone" envoy-infra-v
check "tagged: envoy-infra-v reads no envoy-infra-aws-v tag" "$(is "$rc|$out|$err" "0||")"
git -C "$clone" tag envoy-infra-aws-v7.50.0-infra8591.12
tagged "$clone" envoy-infra-aws-v
check "tagged: of two provider tags on HEAD, the higher build number" "$(is "$out" envoy-infra-aws-v7.50.0-infra8591.12)"
git -C "$clone" tag -d envoy-infra-aws-v7.50.0-infra8591.1 envoy-infra-aws-v7.50.0-infra8591.12 >/dev/null
for entry in "${provider_malformed[@]}"; do
  what=${entry%%=*} v=${entry#*=}
  git -C "$clone" tag "envoy-infra-aws-v$v"
  tagged "$clone" envoy-infra-aws-v
  check "tagged: a provider tag of $what on HEAD: refused, naming it and the form, with no tag printed" \
    "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh tagged: envoy-infra-aws-v${v//./\\.}, the release tag for this checkout, is not envoy-infra-aws-vX\.Y\.Z-infra8591\.N; refusing it$")" "1||true")"
  git -C "$clone" tag -d "envoy-infra-aws-v$v" >/dev/null
done
git -C "$clone" tag pkg-v7.50.0-infra8591.1
tagged "$clone" pkg-v
check "tagged: another prefix still refuses the provider's form as not X.Y.Z" \
  "$(is "$rc|$out|$(contains "$err" 'pkg-v7\.50\.0-infra8591\.1, the release tag for this checkout, is not pkg-vX\.Y\.Z; refusing it$')" "1||true")"
git -C "$clone" tag -d pkg-v7.50.0-infra8591.1 >/dev/null
tag_run "$clone" 7.50.0-infra8591.1 envoy-infra-aws-v7.50.0-infra8591.1
check "tag: makes the provider's tag on \$GITHUB_SHA" \
  "$(is "$rc|$(git -C "$clone" rev-list -n 1 envoy-infra-aws-v7.50.0-infra8591.1)" "0|$head_sha")"
tag_run "$clone" 7.50.0-infra8591.1 envoy-infra-aws-v7.50.0-infra8591.1
check "tag: reuses the provider's tag already on this commit" \
  "$(is "$rc|$(contains "$out" '^Tag envoy-infra-aws-v7\.50\.0-infra8591\.1 already exists for version 7\.50\.0-infra8591\.1; reusing it$')" '0|true')"
for entry in "${provider_malformed[@]}"; do
  what=${entry%%=*} v=${entry#*=}
  tag_run "$clone" "$v" "envoy-infra-aws-v$v"
  check "tag: a provider version of $what: refused, naming it and the form, with nothing tagged" \
    "$(is "$rc|$(contains "$out" "^::error::release-push\.sh tag: the release version ${v//./\\.} is not X\.Y\.Z-infra8591\.N, each field a number without leading zeros and N above 0; refusing it$")|$(git -C "$clone" tag -l)" \
      "1|true|envoy-infra-aws-v7.50.0-infra8591.1")"
done
tag_run "$clone" 7.50.0-infra8591.2 envoy-infra-aws-v7.50.0-infra8591.3
check "tag: a provider tag that is not envoy-infra-aws-v<version>: refused, with nothing tagged" \
  "$(is "$rc|$(contains "$out" '^::error::release-push\.sh tag: the tag envoy-infra-aws-v7\.50\.0-infra8591\.3 is not envoy-infra-aws-v7\.50\.0-infra8591\.2, the tag of version 7\.50\.0-infra8591\.2; refusing it$')|$(git -C "$clone" tag -l)" \
    "1|true|envoy-infra-aws-v7.50.0-infra8591.1")"
tag_run "$clone" 1.2.3 envoy-infra-aws-v1.2.3
check "tag: a plain X.Y.Z under the provider's prefix: refused" \
  "$(is "$rc|$(contains "$out" '^::error::release-push\.sh tag: the release version 1\.2\.3 is not X\.Y\.Z-infra8591\.N')" "1|true")"
tag_run "$clone" 7.50.0-infra8591.2 envoy-infra-v7.50.0-infra8591.2
check "tag: the provider's form under another prefix: refused as not X.Y.Z" \
  "$(is "$rc|$(contains "$out" '^::error::release-push\.sh tag: the release version 7\.50\.0-infra8591\.2 is not X\.Y\.Z, each field a number without leading zeros; refusing it$')" "1|true")"

echo
echo "Case: one publish job releases two packages from the run's commit"
# release.yaml's publish job releases its packages one after another from one checkout, each from
# the run's commit: `git checkout --force --detach "$GITHUB_SHA"` and `git clean -ffdx`, then
# `tag` and `push-tag`, here each through the script under test against a bare origin standing in
# for GitHub. The run's commit R holds a fix for each of two packages, pkg and other: each tag
# names R itself and no commit is made, so main's tip stays R, and a re-run finds each tag where
# the first attempt left it, adds no commit of its own and changes nothing on origin.
pj="$work/pj"
setup "$pj"
git -C "$pj/a" tag pkg-v1.0.0
mkdir -p "$pj/a/packages/other"
printf '{\n  "name": "other",\n  "version": "2.0.0"\n}\n' > "$pj/a/packages/other/package.json"
git -C "$pj/a" add -A
git -C "$pj/a" commit -q -m "feat: add other"
git -C "$pj/a" tag other-v2.0.0
change "$pj/a" packages/pkg/index.js "fix: a bug in pkg"
change "$pj/a" packages/other/index.js "fix: a bug in other"
run=$(git -C "$pj/a" rev-parse HEAD)
git -C "$pj/a" push -q --tags origin main
record_hook "$pj/origin.git"
from_run() {
  git -C "$1" checkout -q --force --detach "$run"
  git -C "$1" clean -q -ffdx
}
publish_package() {
  local clone=$1 v=$2 tag=$3
  failed='' pushed=0
  tag_run "$clone" "$v" "$tag" "$run"
  tag_out=$out
  [ "$rc" = 0 ] || { failed=tag; return 0; }
  deploy_run "$clone" -- push-tag "$tag"
  [ -z "$seen" ] || pushed=$((pushed + 1))
  [ "$rc" = 0 ] || failed=push-tag
}
publish_refs() { git -C "$pj/origin.git" for-each-ref --format='%(refname) %(objectname)'; }
o="$pj/origin.git"

git clone -q "$o" "$pj/job"
version_run "$pj/job" pkg-v -- packages/pkg/
check "the build of pkg: releases 1.0.1" "$(is "$rc $out" "0 $(outputs 1.0.1 pkg-v1.0.1 false)")"
version_run "$pj/job" other-v -- packages/other/
check "the build of other: releases 2.0.1" "$(is "$rc $out" "0 $(outputs 2.0.1 other-v2.0.1 false)")"
from_run "$pj/job"
before=$(state "$pj/job")
publish_package "$pj/job" 1.0.1 pkg-v1.0.1
check "first attempt, pkg: every step succeeds, its tag pushed" "$(is "$failed|$pushed" "|1")"
from_run "$pj/job"
publish_package "$pj/job" 2.0.1 other-v2.0.1
check "first attempt, other: every step succeeds, its tag pushed" "$(is "$failed|$pushed" "|1")"
check "first attempt: each tag on origin names the run's commit" \
  "$(is "$(git -C "$o" rev-list -n 1 pkg-v1.0.1) $(git -C "$o" rev-list -n 1 other-v2.0.1)" "$run $run")"
check "first attempt: origin's main is still the run's commit" "$(is "$(git -C "$o" rev-parse main)" "$run")"
check "first attempt: the clone added no commit, and left the manifests and the lockfile as they were" \
  "$(is "$(state "$pj/job")" "$before")"
check "first attempt: the pushes went through the deploy key" "$(is "$seen" "600 key"$'\n'"600 known_hosts")"
refs=$(publish_refs)

git clone -q "$o" "$pj/rerun"
git -C "$pj/rerun" checkout -q --detach "$run"
git -C "$pj/rerun" fetch -q --tags origin
version_run "$pj/rerun" pkg-v -- packages/pkg/
check "re-run, the build of pkg: releases pkg-v1.0.1 again" \
  "$(is "$rc|$out|$(contains "$err" '^Releasing pkg-v1\.0\.1, already pushed for this checkout$')" "0|$(outputs 1.0.1 pkg-v1.0.1 false)|true")"
version_run "$pj/rerun" other-v -- packages/other/
check "re-run, the build of other: releases other-v2.0.1 again" \
  "$(is "$rc|$out|$(contains "$err" '^Releasing other-v2\.0\.1, already pushed for this checkout$')" "0|$(outputs 2.0.1 other-v2.0.1 false)|true")"
from_run "$pj/rerun"
before=$(state "$pj/rerun")
publish_package "$pj/rerun" 1.0.1 pkg-v1.0.1
check "re-run, pkg: every step succeeds" "$(is "$failed" "")"
check "re-run, pkg: tag reuses its own tag" "$(contains "$tag_out" '^Tag pkg-v1\.0\.1 already exists for version 1\.0\.1; reusing it$')"
from_run "$pj/rerun"
publish_package "$pj/rerun" 2.0.1 other-v2.0.1
check "re-run, other: every step succeeds" "$(is "$failed" "")"
check "re-run, other: tag reuses its own tag" "$(contains "$tag_out" '^Tag other-v2\.0\.1 already exists for version 2\.0\.1; reusing it$')"
check "re-run: no commit is added to the clone" "$(is "$(state "$pj/rerun")" "$before")"
check "re-run: origin's main and tags are unchanged" "$(is "$(publish_refs)" "$refs")"

echo
echo "Case: pair-version prints a plugin's released version, else its newest tag's, and refuses a released version that is not X.Y.Z"
# A release commits nothing, so a package's committed manifest keeps whatever version was last
# written to it and the tags alone say what npm carries. release.yaml's two steps —
# legion_build's "Resolve plugin versions for the smoke test and worker image" and publish's
# "Check the plugin pair npm carries" — each work out what their own run released and hand that
# over; this command answers from the tags when they hand over nothing.
pm="$work/pair"
mkdir -p "$pm/packages/pi-envoy"
git init -q -b main "$pm"
identity "$pm"
printf '{\n  "name": "@sjawhar/pi-envoy",\n  "version": "0.9.0"\n}\n' > "$pm/packages/pi-envoy/package.json"
git -C "$pm" add -A
git -C "$pm" commit -q -m "seed"
git -C "$pm" tag pi-envoy-v1.9.0
git -C "$pm" tag pi-envoy-v1.10.0
pair_version() {
  set +e
  out=$(cd "$pm" && "$release_push" pair-version "$@" 2>"$work/pair.err")
  rc=$?
  set -e
  err=$(<"$work/pair.err")
}
pair_version pi-envoy-v 1.11.0
check "a released version: that version, not the newest tag's" "$(is "$rc|$out" "0|1.11.0")"
pair_version pi-envoy-v ''
check "a package that released nothing: the newest tag's version, not the manifest's older one" \
  "$(is "$rc|$out" "0|1.10.0")"
pair_version pi-envoy-v
check "no released version at all: the same newest tag's version" "$(is "$rc|$out" "0|1.10.0")"
# A released version that is not X.Y.Z is refused rather than falling through to the newest tag:
# the caller means a release it just made, and the fall-through would link the previous plugin
# with no word said. Only an empty value falls through, which is the two steps' "this run
# released nothing".
for bad in 1.11 v1.11.0 1.11.0-rc.1 01.11.0 ' '; do
  pair_version pi-envoy-v "$bad"
  printf -v shown '%q' "$bad"
  check "a released version that is not X.Y.Z ($shown): refused, printing nothing" \
    "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh pair-version: the released version .* is not X\.Y\.Z, each field a number without leading zeros; refusing it\$")" "1||true")"
done
# A newest tag whose name is no release, and no tag at all: each prints nothing, which the two
# steps' ::error::Could not resolve guards refuse.
git -C "$pm" tag -d pi-envoy-v1.10.0 >/dev/null
git -C "$pm" tag -d pi-envoy-v1.9.0 >/dev/null
git -C "$pm" tag pi-envoy-v1.9.0-rc.1
pair_version pi-envoy-v ''
check "the newest tag is no release: prints nothing" "$(is "$rc|$out" "0|")"
pair_version pi-envoy-v 1.11.0
check "the newest tag is no release, with a released version: that version" "$(is "$rc|$out" "0|1.11.0")"
git -C "$pm" tag -d pi-envoy-v1.9.0-rc.1 >/dev/null
pair_version pi-envoy-v ''
check "no tag of the prefix at all: prints nothing" "$(is "$rc|$out" "0|")"
pair_version
check "no tag prefix: refused, naming the usage" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push\.sh pair-version: usage: release-push\.sh pair-version <tag-prefix> \[<released version>\]$')" "1||true")"
pair_version pi-envoy-v 1.11.0 extra
check "an argument past the released version: refused, naming the usage" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push\.sh pair-version: usage')" "1||true")"

echo
echo "Case 11: release creates a missing release, publishes a draft, and reuses a published one"
# The stub gh, first on PATH. It logs each call to $GH_TEST_DIR/calls as one
# line, each argument in brackets, so an argument the script splits or joins
# shows up as a different log line. The REST tag route (`gh api
# repos/example/repo/releases/tags/<tag> --jq .draft`) answers a published
# release ($GH_TEST_DRAFT, else false, what its --jq prints) and a 404
# otherwise, as GitHub serves a published release alone there; with --jq
# '.assets[].name' it prints the names in $GH_TEST_ASSETS, the assets the
# published release holds, one a line; where $GH_TEST_FAIL is read it fails as
# a 502. The GraphQL release lookup (`gh api graphql
# ... -f tag=<tag> --jq ...`) answers for $GH_TEST_RELEASE what its --jq prints:
# none (GitHub answers a release that does not exist with null), draft or
# published (true or false), or odd (a value the lookup never prints), and is
# refused as GitHub refuses a GraphQL call where $GH_TEST_GRAPHQL_SPENT is set;
# `gh release view --json body -q .body` prints $GH_TEST_DIR/body.md, the
# release's body as the case left it, for the release-section cases below, or,
# where the case wrote $GH_TEST_DIR/views, answers its n-th read with the n-th
# line of that file (the last line again once they run out): `404` refuses the
# read as gh refuses a release GitHub does not show, and any other line names
# the file under $GH_TEST_DIR that read prints; and
# `--json name,body` prints $GH_TEST_DIR/name.md and that same body, the draft
# the lane reads back before it publishes it. An upload, edit or create fails
# when $GH_TEST_FAIL names it, and an upload fails with GitHub's refusal of an
# asset name taken since gh read the release (422, already_exists) where it is
# upload-taken. An upload without --clobber of a file named as one of
# $GH_TEST_ASSETS fails with gh 2.98.0's own refusal, which gh makes from its
# read of the release before it uploads anything. The file an
# edit's --notes-file names is copied to $GH_TEST_DIR/edited.md, the body that
# edit would write. Any other call fails as unexpected, so a call the command
# should not make shows up as an error. gh-read.sh's own read of the rate_limit
# route, which it makes after a command whose answer it cannot read exits 1, is
# answered apart, as its --jq filter reads a document with both budgets whole,
# or the graphql budget spent where $GH_TEST_GRAPHQL_SPENT is set, and logged
# to $GH_TEST_DIR/rate-calls.
mkdir -p "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
if [ "$1 $2" = "api rate_limit" ]; then
  printf '%s\n' "$*" >> "$GH_TEST_DIR/rate-calls"
  graphql=5000
  [ -z "${GH_TEST_GRAPHQL_SPENT:-}" ] || graphql=0
  jq -n --argjson graphql "$graphql" --argjson reset "$(($(date +%s) + 3600))" \
    '{resources: {core: {remaining: 5000, reset: $reset}, graphql: {remaining: $graphql, reset: $reset}}}' |
    jq -r "$4"
  exit 0
fi
{ printf '[%s]' "$@"; printf '\n'; } >> "$GH_TEST_DIR/calls"
case "$1 $2" in
  "api repos/example/repo/releases/tags/"*)
    if [ "${GH_TEST_FAIL:-}" = read ]; then
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    elif [ "$GH_TEST_RELEASE" != published ]; then
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    elif [[ " $* " == *" .assets[].name "* ]]; then
      [ -z "${GH_TEST_ASSETS:-}" ] || printf '%s\n' "$GH_TEST_ASSETS"
    else
      echo "${GH_TEST_DRAFT:-false}"
    fi ;;
  "api graphql")
    if [[ " $* " != *" -f tag="* ]]; then
      echo "a GraphQL call that is no release lookup: $*" >&2
      exit 3
    elif [ -n "${GH_TEST_GRAPHQL_SPENT:-}" ]; then
      echo '{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 1."}]}'
      echo "gh: API rate limit already exceeded for installation ID 1." >&2
      exit 1
    else
      case $GH_TEST_RELEASE in
        none) echo none ;;
        draft) echo true ;;
        published) echo false ;;
        odd) echo null ;;
        *) echo "unknown GH_TEST_RELEASE $GH_TEST_RELEASE" >&2; exit 3 ;;
      esac
    fi ;;
  "release view")
    if [[ " $* " == *" --json name,body "* ]]; then
      cat "$GH_TEST_DIR/name.md" "$GH_TEST_DIR/body.md"
    elif [[ " $* " == *" --json body -q .body "* ]]; then
      if [ -s "$GH_TEST_DIR/views" ]; then
        reads=$(grep -c '^\[release\]\[view\].*\[--json\]\[body\]' "$GH_TEST_DIR/calls")
        answers=$(wc -l < "$GH_TEST_DIR/views")
        answer=$(sed -n "$((reads < answers ? reads : answers))p" "$GH_TEST_DIR/views")
        if [ "$answer" = 404 ]; then
          echo "release not found" >&2
          exit 1
        fi
        cat "$GH_TEST_DIR/$answer"
      else
        cat "$GH_TEST_DIR/body.md"
      fi
    else
      echo "view without --json name,body or --json body: $*" >&2
      exit 3
    fi ;;
  "release upload" | "release edit" | "release create")
    if [ "$GH_TEST_FAIL" = "$2" ]; then
      echo "HTTP 502: the test failed this $2" >&2
      exit 1
    fi
    if [ "$GH_TEST_FAIL" = "$2-taken" ]; then
      echo "HTTP 422: Validation Failed (https://uploads.github.com/repos/example/repo/releases/1/assets)" >&2
      echo "ReleaseAsset.name already exists" >&2
      exit 1
    fi
    if [ "$2" = upload ] && [[ " $* " != *" --clobber "* ]]; then
      for arg in "${@:4}"; do
        [ "$arg" != --repo ] || break
        if grep -qxF -- "${arg##*/}" <<< "${GH_TEST_ASSETS:-}"; then
          echo "asset under the same name already exists: [${arg##*/}]" >&2
          exit 1
        fi
      done
    fi
    while [ $# -gt 1 ]; do
      [ "$1" != --notes-file ] || cp "$2" "$GH_TEST_DIR/edited.md"
      shift
    done ;;
  *) echo "unexpected gh call: $*" >&2; exit 3 ;;
esac
GH
chmod +x "$work/bin/gh"
release_run() {
  local state=$1 fail=$2
  shift 2
  : > "$work/calls"
  : > "$work/rate-calls"
  set +e
  out=$(cd "$work" && GITHUB_REPOSITORY=example/repo GH_TEST_DIR="$work" GH_TEST_RELEASE="$state" \
    GH_TEST_FAIL="$fail" GH_TEST_GRAPHQL_SPENT="${graphql_spent:-}" LEAK_REFUSE="$leak_refuse" \
    PATH="$work/bin:$PATH" "$release_push" release "$@" 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/calls")
}
argv() { printf '[%s]' "$@"; }
lookup_query='query($owner: String!, $name: String!, $tag: String!) { repository(owner: $owner, name: $name) { release(tagName: $tag) { isDraft } } }'
lookup_jq='.data.repository.release | if . == null then "none" else .isDraft end'
rest_view=$(argv api repos/example/repo/releases/tags/pkg-v1.0.1 --jq .draft)
view=$rest_view$'\n'$(argv api graphql -f "query=$lookup_query" -f owner=example -f name=repo -f tag=pkg-v1.0.1 --jq "$lookup_jq")
upload=$(argv release upload pkg-v1.0.1 a.tgz b.tgz --repo example/repo --clobber)
publish=$(argv release edit pkg-v1.0.1 --repo example/repo --draft=false)
# The assets these cases name, as the files they are: the leak guard lists an
# asset's members, and an asset it cannot list is a setup failure, not a pass.
# The draft the lane reads back before publishing is $work/name.md and
# $work/body.md, which the release-section cases below overwrite for their own.
mkdir -p "$work/asset-tree/dist"
printf 'built\n' > "$work/asset-tree/dist/index.js"
tar -czf "$work/a.tgz" -C "$work/asset-tree" dist
cp "$work/a.tgz" "$work/b.tgz"
printf 'Pkg v1.0.1\n' > "$work/name.md"
printf 'Pkg v1.0.1, built from the tag.\n' > "$work/body.md"
draft_view=$(argv release view pkg-v1.0.1 --repo example/repo --json name,body -q '.name, .body')
release_run none "" pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "none: exits 0" "$(is "$rc" 0)"
check "none: creates it from the pushed tag, with generated notes" "$(is "$calls" "$view"$'\n'"$(argv release create pkg-v1.0.1 a.tgz b.tgz --repo example/repo --title "Pkg v1.0.1" --generate-notes --verify-tag)")"
check "none: the title reaches gh as one argument" "$(contains "$calls" '\[--title\]\[Pkg v1\.0\.1\]\[')"
# A re-run of a published release while the graphql budget is spent (another job spent it): the
# REST tag route answers it on the core budget, so the release is reused with no GraphQL call and
# no rate_limit read. A GraphQL lookup alone was refused there and read the spent budget.
graphql_spent=yes
release_run published "" pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
graphql_spent=''
check "published, the graphql budget spent: reused after the REST read alone, with no rate_limit read" \
  "$(is "$rc|$calls|$(wc -l < "$work/rate-calls" | tr -d ' ')" "0|$rest_view|0")"
release_run none "" --notes "Fixed notes, in a few words." pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "none, --notes: creates it with those notes" "$(is "$calls" "$view"$'\n'"$(argv release create pkg-v1.0.1 a.tgz b.tgz --repo example/repo --title "Pkg v1.0.1" --notes "Fixed notes, in a few words." --verify-tag)")"
check "none, --notes: the notes reach gh as one argument" "$(contains "$calls" '\[--notes\]\[Fixed notes, in a few words\.\]\[')"
release_run draft "" pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "draft: exits 0" "$(is "$rc" 0)"
check "draft: uploads this run's assets over its own, reads the draft back, then publishes it" "$(is "$calls" "$view"$'\n'"$upload"$'\n'"$draft_view"$'\n'"$publish")"
check "draft: says it published the draft" "$(contains "$out" '^Published the draft release pkg-v1\.0\.1 with this run.s assets$')"
release_run published "" pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "published: exits 0" "$(is "$rc" 0)"
check "published: reuses it, touching nothing" "$(is "$calls" "$rest_view")"
check "published: says it reused it" "$(contains "$out" '^Release pkg-v1\.0\.1 already exists; reusing it$')"
release_run published "" --upload-to-published pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "published, --upload-to-published: exits 0" "$(is "$rc" 0)"
check "published, --upload-to-published: uploads this run's assets over its own, and edits nothing" "$(is "$calls" "$rest_view"$'\n'"$upload")"
release_run draft upload pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "draft, upload fails: exits 1" "$(is "$rc" 1)"
check "draft, upload fails: never publishes the draft" "$(is "$calls" "$view"$'\n'"$upload")"
check "draft, upload fails: says the draft is left unpublished" "$(contains "$out" "^::error::Uploading this run's assets to the draft release pkg-v1\.0\.1 failed; the draft is left unpublished\.$")"
release_run draft edit pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "draft, edit fails: exits 1" "$(is "$rc" 1)"
check "draft, edit fails: uploaded, read the draft back, then tried to publish" "$(is "$calls" "$view"$'\n'"$upload"$'\n'"$draft_view"$'\n'"$publish")"
check "draft, edit fails: says it is still a draft" "$(contains "$out" "^::error::Publishing the draft release pkg-v1\.0\.1 failed; it holds this run's assets and is still a draft\.$")"
release_run none create pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "none, create fails: exits non-zero" "$([ "$rc" != 0 ] && echo true || echo false)"
check "none, create fails: gh's own error is shown" "$(contains "$out" '^HTTP 502: the test failed this create$')"
release_run published upload --upload-to-published pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "published, --upload-to-published, upload fails: exits 1" "$(is "$rc" 1)"
check "published, --upload-to-published, upload fails: says so" "$(contains "$out" "^::error::Uploading this run's assets to the published release pkg-v1\.0\.1 failed\.$")"
release_run odd "" pkg-v1.0.1 "Pkg v1.0.1" a.tgz b.tgz
check "a view answer that is neither true nor false: exits 1, uploading and creating nothing" "$(is "$rc|$calls" "1|$view")"
check "a view answer that is neither true nor false: the error names it" "$(contains "$out" "^::error::GitHub's release lookup for pkg-v1\.0\.1 answered null for isDraft, not true or false$")"
release_run none "" pkg-v1.0.1 "Pkg v1.0.1"
check "no asset: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"
release_run none "" --draft pkg-v1.0.1 "Pkg v1.0.1" a.tgz
check "an unknown option: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"

echo
echo "Case 11, add-asset: one new asset on a published release, never over one it holds"
# The same stub gh. add_asset_run <state> <fail> <arg>... runs `release-push.sh add-asset <arg>...`
# with the published release holding the assets $held_assets names and answering $draft_field for
# draft, and keeps every call of every add-asset case in add_asset_calls, which no call may
# carry --clobber in.
add_asset_calls=''
add_asset_run() {
  local state=$1 fail=$2
  shift 2
  : > "$work/calls"
  : > "$work/rate-calls"
  set +e
  out=$(cd "$work" && GITHUB_REPOSITORY=example/repo GH_TEST_DIR="$work" GH_TEST_RELEASE="$state" \
    GH_TEST_FAIL="$fail" GH_TEST_ASSETS="${held_assets:-}" GH_TEST_DRAFT="${draft_field:-}" \
    LEAK_REFUSE="$leak_refuse" PATH="$work/bin:$PATH" "$release_push" add-asset "$@" 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/calls")
  add_asset_calls+=$calls$'\n'
}
printf '{"publish": {"allow": [], "deny": []}}\n' > "$work/grant.json"
names_view=$(argv api repos/example/repo/releases/tags/pkg-v1.0.1 --jq '.assets[].name')
grant_upload=$(argv release upload pkg-v1.0.1 grant.json --repo example/repo)
held_assets=$'SHA256SUMS\nlegion-envoy-amd64.tar.gz'
add_asset_run published "" pkg-v1.0.1 grant.json
check "published, lacking the name: exits 0" "$(is "$rc" 0)"
check "published, lacking the name: reads the release through the tag route, then uploads without --clobber, and nothing else" \
  "$(is "$calls" "$rest_view"$'\n'"$grant_upload")"
check "published, lacking the name: says it put the asset there" "$(contains "$out" '^Put grant\.json on the published release pkg-v1\.0\.1$')"
add_asset_run draft "" pkg-v1.0.1 grant.json
check "a draft (the tag route's 404): exits 1, after the read alone, uploading and publishing nothing" "$(is "$rc|$calls" "1|$rest_view")"
check "a draft: the error says it is no published release" \
  "$(contains "$out" '^::error::release-push\.sh add-asset: pkg-v1\.0\.1 is no published release, so nothing was put on it$')"
add_asset_run none "" pkg-v1.0.1 grant.json
check "no release (the tag route's 404): exits 1, after the read alone, creating nothing" "$(is "$rc|$calls" "1|$rest_view")"
check "no release: the error says it is no published release" \
  "$(contains "$out" '^::error::release-push\.sh add-asset: pkg-v1\.0\.1 is no published release, so nothing was put on it$')"
add_asset_run published read pkg-v1.0.1 grant.json
check "a read that fails as a 502: exits 1, after the read alone" "$(is "$rc|$calls" "1|$rest_view")"
check "a read that fails as a 502: gh's words, then a failed lookup, not a missing release" \
  "$(is "$(contains "$out" '^gh: Server Error (HTTP 502)$')|$(contains "$out" "^::error::release-push\.sh add-asset: GitHub's release lookup for pkg-v1\.0\.1 failed, as gh says above, so nothing was put on it$")|$(contains "$out" 'is no published release')" 'true|true|false')"
draft_field=true
add_asset_run published "" pkg-v1.0.1 grant.json
draft_field=''
check "a tag route that answers draft true: exits 1, after the read alone, naming the answer" \
  "$(is "$rc|$calls|$(contains "$out" "^::error::release-push\.sh add-asset: GitHub's release lookup for pkg-v1\.0\.1 answered true for draft, not false, so nothing was put on it$")" "1|$rest_view|true")"
held_assets=$'SHA256SUMS\ngrant.json'
add_asset_run published "" pkg-v1.0.1 grant.json
check "an asset of that name, which gh's own read finds: exits 3, the upload refused and the release read again" \
  "$(is "$rc|$calls" "3|$rest_view"$'\n'"$grant_upload"$'\n'"$names_view")"
check "an asset of that name: says it was not replaced, for the caller to compare" \
  "$(contains "$out" '^release-push\.sh add-asset: pkg-v1\.0\.1 holds an asset named grant\.json already, and it was not replaced; compare it with grant\.json$')"
add_asset_run published upload-taken pkg-v1.0.1 grant.json
check "an asset that took the name after gh's read, refused by GitHub (already_exists): exits 3, the release read again" \
  "$(is "$rc|$calls" "3|$rest_view"$'\n'"$grant_upload"$'\n'"$names_view")"
held_assets=SHA256SUMS
add_asset_run published upload pkg-v1.0.1 grant.json
check "an upload that fails otherwise (502), the name still free: exits 1, naming the failed upload" \
  "$(is "$rc|$calls|$(contains "$out" '^::error::release-push\.sh add-asset: uploading grant\.json to the published release pkg-v1\.0\.1 failed, as gh says above$')" "1|$rest_view"$'\n'"$grant_upload"$'\n'"$names_view|true")"
check "an upload that fails otherwise: gh's own error is shown" "$(contains "$out" '^HTTP 502: the test failed this upload$')"
held_assets=''
add_asset_run published "" pkg-v1.0.1
check "no asset: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"
add_asset_run published "" pkg-v1.0.1 grant.json other.json
check "two assets: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"
check "no add-asset case above passed --clobber to gh, and they did upload" \
  "$(is "$(contains "$add_asset_calls" '\[--clobber\]')|$(contains "$add_asset_calls" '^\[release\]\[upload\]')" 'false|true')"

echo
echo "Case 11a: release-section writes one section into the release's body, replacing the one it holds"
# The content a changelog step hands over: markdown of its own, with "###" headings and list
# items, which must reach the body unchanged.
entries="$work/section-entries.md"
printf '### Added\n\n- an entry\n- another entry\n\n### Fixed\n\n- a bug\n' > "$entries"
: > "$work/section-stdin.md"
# The sleep release-section's re-reads wait with, first on PATH: it waits for nothing and logs each
# wait to $work/sleeps, so a case reads the waits without taking them.
mkdir -p "$work/section-bin"
cat > "$work/section-bin/sleep" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$1" >> "$GH_TEST_DIR/sleeps"
SH
chmod +x "$work/section-bin/sleep"
# section_run <argument>...: release-section of pkg-v1.0.1 with those arguments, after
# `--after $section_after` where that is set, the body reads answering $section_views (the stub's
# views file, one line each) where that is set; leaves rc, out, calls, edited and sleeps.
section_run() {
  local args=(release-section)
  [ -z "${section_after:-}" ] || args+=(--after "$section_after" "${section_after_sha:-}")
  args+=(pkg-v1.0.1 "$@")
  rm -f "$work/edited.md" "$work/views"
  # shellcheck disable=SC2086 # $section_views is a list of file names, split on purpose
  [ -z "${section_views:-}" ] || printf '%s\n' $section_views > "$work/views"
  : > "$work/calls"
  : > "$work/sleeps"
  set +e
  out=$(cd "$work" && GITHUB_REPOSITORY=example/repo GH_TEST_DIR="$work" GH_TEST_RELEASE=published \
    GH_TEST_FAIL='' LEAK_REFUSE="$leak_refuse" PATH="$work/section-bin:$work/bin:$PATH" "$release_push" "${args[@]}" \
    < "$work/section-stdin.md" 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/calls")
  edited=''
  [ ! -e "$work/edited.md" ] || edited=$(<"$work/edited.md")
  sleeps=$(tr '\n' ' ' < "$work/sleeps")
  rm -f "$work/views"
}
edited_is() {
  { [ -z "$1" ] || printf '%s\n\n' "$1"; printf '%s\n\n' "$2"; cat "$3"; } > "$work/expected-body.md"
  cmp -s "$work/edited.md" "$work/expected-body.md" && echo true || echo false
}
body_view=$(argv release view pkg-v1.0.1 --repo example/repo --json body -q .body)
# The edit's --notes-file names a file under the command's own temporary directory, so the log
# line is read by its shape; one_edit: the body view and one edit, and nothing else.
notes_edit='^\[release\]\[edit\]\[pkg-v1\.0\.1\]\[--repo\]\[example/repo\]\[--notes-file\]\[/'
one_edit() { is "$(grep -c . <<<"$calls")|$(contains "$calls" "$notes_edit")" '2|true'; }
printf 'Pkg v1.0.1, built from the tag.\n\n## Worker image\n\n`ghcr.io/example/worker@sha256:a1`\n' > "$work/body.md"
kept=$(<"$work/body.md")
section_run '## Changelog' "$entries"
check "no such section: exits 0, viewing the body and editing it once" "$(is "$rc|$(one_edit)" '0|true')"
check "no such section: the section is appended, the body's other lines kept byte for byte" \
  "$(edited_is "$kept" '## Changelog' "$entries")"
check "no such section: says it wrote the section" \
  "$(contains "$out" '^Wrote the ## Changelog section into the body of release pkg-v1\.0\.1$')"
check "no such section: the content's own markdown goes through unchanged" \
  "$(is "$(contains "$edited" '^### Added$')|$(contains "$edited" '^- another entry$')|$(contains "$edited" '^### Fixed$')" 'true|true|true')"
printf 'Pkg v1.0.1, built from the tag.\n\n## Changelog\n\n### Added\n\n- an older entry\n\n## Worker image\n\n`ghcr.io/example/worker@sha256:a1`\n' > "$work/body.md"
section_run '## Changelog' "$entries"
check "a section already there: exits 0, viewing the body and editing it once" "$(is "$rc|$(one_edit)" '0|true')"
check "a section already there: replaced, the body's other lines in their order and the next heading kept" \
  "$(edited_is "$kept" '## Changelog' "$entries")"
check "a section already there: nothing of what it held is left" "$(is "$(contains "$edited" 'an older entry')" false)"
cp "$work/expected-body.md" "$work/body.md"
section_run '## Changelog' "$entries"
check "a body already holding it: exits 0, viewing the body and editing nothing" "$(is "$rc|$calls|$edited" "0|$body_view|")"
check "a body already holding it: says the release already holds it" \
  "$(contains "$out" '^Release pkg-v1\.0\.1 already holds this ## Changelog section$')"
printf '\n\n' >> "$work/body.md"
section_run '## Changelog' "$entries"
check "a body differing in trailing newlines alone: still edits nothing" "$(is "$rc|$calls" "0|$body_view")"
printf 'Lead sentence.\n\n## Changelog\n\n- an older entry\n' > "$work/body.md"
section_run '## Changelog' "$entries"
check "a section at the end of the body: replaced, the lead kept" \
  "$(is "$rc|$(edited_is 'Lead sentence.' '## Changelog' "$entries")" '0|true')"
printf 'Lead sentence.\n\n## Changelog\n\n- an older entry\n\n# Notes\n\nTail sentence.\n' > "$work/body.md"
section_run '## Changelog' "$entries"
check "a section followed by a heading of level one: that heading and what follows it survive" \
  "$(is "$rc|$(edited_is "$(printf 'Lead sentence.\n\n# Notes\n\nTail sentence.')" '## Changelog' "$entries")" '0|true')"
printf 'Pkg v1.0.1, built from the tag.\n' > "$work/body.md"
# shellcheck disable=SC2016 # literal Markdown backticks, no expansion wanted
printf '`%s`\n' 'ghcr.io/example/worker@sha256:b2' > "$work/section-stdin.md"
section_run '## Worker image' -
check "content on standard input: written under that heading" \
  "$(is "$rc|$(edited_is 'Pkg v1.0.1, built from the tag.' '## Worker image' "$work/section-stdin.md")" '0|true')"
# A content that is empty or missing, on either route: refused before the body is even read, so
# the caller's step fails instead of leaving a heading over nothing.
: > "$work/section-empty.md"
: > "$work/section-stdin.md"
section_run '## Changelog' "$work/section-empty.md"
check "an empty content file: exits 1, calling no gh" "$(is "$rc|$calls|$edited" '1||')"
check "an empty content file: the error names the file" \
  "$([[ $out == *"::error::release-push.sh release-section: nothing to write into the ## Changelog section of release pkg-v1.0.1: $work/section-empty.md holds no content"* ]] && echo true || echo false)"
section_run '## Changelog' "$work/section-missing.md"
check "a content file that is not there: exits 1, calling no gh, naming the file" \
  "$(is "$rc|$calls|$([[ $out == *"$work/section-missing.md holds no content"* ]] && echo true || echo false)" '1||true')"
section_run '## Worker image' -
check "empty standard input: exits 1, calling no gh, naming it" \
  "$(is "$rc|$calls|$([[ $out == *"release pkg-v1.0.1: standard input holds no content"* ]] && echo true || echo false)" '1||true')"
# A heading that is no level-two heading line: refused, since the awk that finds the section again
# would find nothing and a re-run would add a second copy. A newline or a carriage return inside it
# would make it two lines, neither of which the awk finds.
for heading in '### Changelog' '# Changelog' 'Changelog' '## ' '## Changelog ' '##Changelog' \
  $'## Changelog\nextra' $'## Change\rlog'; do
  printf -v shown '%q' "$heading"
  section_run "$heading" "$entries"
  check "a heading that is no level-two heading line ($shown): exits 2, calling no gh" "$(is "$rc|$calls|$edited" '2||')"
  check "a heading that is no level-two heading line ($shown): the error names it" \
    "$([[ $out == *"the heading $shown is not a level-two heading line ('## ' and a title); refusing it"* ]] && echo true || echo false)"
done
section_run '## Changelog'
check "a missing argument: exits 2, calling no gh, naming what is needed" \
  "$(is "$rc|$calls|$(contains "$out" 'a tag, a heading and a content file are needed; usage: release-push\.sh release-section \[--after <heading> <sha256>\] <tag> <heading> <content-file>$')" '2||true')"

echo
echo "Case 11a2: release-section reads the body again while GitHub does not show the release, or the --after section's content, yet"
# GitHub can answer a read of a release it has just created as no release, and a read of a body it
# has just edited with the body before the edit. A write over that older body would drop, or roll
# back, the section the edit wrote: worker_image_release writes "## Worker image" after the publish
# job wrote "## Changelog", and names that heading and its content's section-sha256 with --after.
# The stub's body reads answer the case's list in order (`404`, or the file a read prints); the
# stand-in sleep logs each wait.
printf 'Pkg v1.0.1, built from the tag.\n' > "$work/body-lead.md"
printf -- '- an entry\n' > "$work/changelog-entry.md"
printf 'Pkg v1.0.1, built from the tag.\n\n## Changelog\n\n- an entry\n' > "$work/body-changelog.md"
printf 'Pkg v1.0.1, built from the tag.\r\n\r\n## Changelog\r\n\r\n- an entry\r\n' > "$work/body-changelog-crlf.md"
printf 'Pkg v1.0.1, built from the tag.\n\n## Changelog\n\n- an older entry\n' > "$work/body-older-changelog.md"
# shellcheck disable=SC2016 # literal Markdown backticks, no expansion wanted
printf '`%s`\n' 'ghcr.io/example/worker@sha256:c3' > "$work/section-worker.md"
entry_sha=$("$release_push" section-sha256 "$work/changelog-entry.md")
check "section-sha256: the digest of the content's text" \
  "$(is "$entry_sha" "$(printf -- '- an entry\n' | sha256sum | cut -d' ' -f1)")"
printf '\r\n\n- an entry\r\n\n\n' > "$work/changelog-entry-padded.md"
check "section-sha256: blank lines around the text and carriage returns do not change it" \
  "$(is "$("$release_push" section-sha256 "$work/changelog-entry-padded.md")" "$entry_sha")"
printf '\n \r\n\t\n' > "$work/changelog-blank.md"
for none in section-empty.md changelog-blank.md; do
  set +e
  out=$("$release_push" section-sha256 "$work/$none" 2>&1)
  rc=$?
  set -e
  check "section-sha256 of a file without text ($none): exits 1, naming the usage" \
    "$(is "$rc|$(contains "$out" 'usage: release-push\.sh section-sha256 <content-file>, a file that holds a line of text$')" '1|true')"
done
# A line starting a heading of level one or two ends the section in the body, so the section a read
# gives would never be the whole content. A level-three heading and an indented one do not.
printf '### Fixed\n\n- an entry\n  ## indented\n' > "$work/changelog-deeper.md"
check "section-sha256: a level-three heading and an indented '## ' are content" \
  "$(is "$("$release_push" section-sha256 "$work/changelog-deeper.md")" "$(sha256sum < "$work/changelog-deeper.md" | cut -d' ' -f1)")"
for breaking in '# Title' '## Title'; do
  printf -- '- an entry\n%s\n- another\n' "$breaking" > "$work/changelog-breaking.md"
  set +e
  out=$("$release_push" section-sha256 "$work/changelog-breaking.md" 2>&1)
  rc=$?
  set -e
  check "section-sha256 of content with a line '$breaking': exits 1, naming why" \
    "$(is "$rc|$(contains "$out" "holds a line starting '# ' or '## ', which would end its section in a release body before its content ends; refusing it$")" '1|true')"
done
view_calls() { grep -c '^\[release\]\[view\]' <<<"$calls" || true; }
edit_calls() { grep -c '^\[release\]\[edit\]' <<<"$calls" || true; }
section_views='404 body-lead.md'
section_run '## Changelog' "$entries"
check "a release the first read does not show: read again after a second, then written once" \
  "$(is "$rc|$(view_calls)|$(edit_calls)|$sleeps|$(edited_is 'Pkg v1.0.1, built from the tag.' '## Changelog' "$entries")" \
    '0|2|1|1 |true')"
check "  saying why it reads again" \
  "$(contains "$out" "^Release pkg-v1\.0\.1: GitHub's read of the release failed, as gh says above; reading it again in 1s$")"
section_views='404'
section_run '## Changelog' "$entries"
check "a release no read shows: exits 1 after six reads and waits of 1, 2, 4, 8 and 16 seconds, writing nothing" \
  "$(is "$rc|$(view_calls)|$(edit_calls)|$sleeps|$edited" '1|6|0|1 2 4 8 16 |')"
check "  naming why and what it did not write" \
  "$(contains "$out" "^::error::release-push\.sh release-section: GitHub's read of the release failed, as gh says above, in six reads with waits of 1, 2, 4, 8 and 16 seconds between them, so nothing was written into the ## Changelog section of release pkg-v1\.0\.1$")"
section_after='## Changelog'
section_after_sha=$entry_sha
section_views='body-lead.md body-changelog.md'
section_run '## Worker image' "$work/section-worker.md"
check "--after, a first read that gives the body before that section: read again, then written over the newer body" \
  "$(is "$rc|$(view_calls)|$(edit_calls)|$sleeps|$(edited_is "$(<"$work/body-changelog.md")" '## Worker image' "$work/section-worker.md")" \
    '0|2|1|1 |true')"
check "  saying why it reads again" \
  "$(contains "$out" "^Release pkg-v1\.0\.1: the ## Changelog section of the body GitHub gives is not the one an earlier step wrote (sha256 $entry_sha); reading it again in 1s$")"
section_views='body-older-changelog.md body-changelog.md'
section_run '## Worker image' "$work/section-worker.md"
check "--after, a first read whose section holds older content under that heading: read again, the newer content kept" \
  "$(is "$rc|$(view_calls)|$(edit_calls)|$sleeps|$(edited_is "$(<"$work/body-changelog.md")" '## Worker image' "$work/section-worker.md")" \
    '0|2|1|1 |true')"
section_views='body-changelog.md'
section_run '## Worker image' "$work/section-worker.md"
check "--after, a body that holds that content at once: one read, no wait, written once" \
  "$(is "$rc|$(view_calls)|$(edit_calls)|$sleeps" '0|1|1|')"
section_views='body-changelog-crlf.md'
section_run '## Worker image' "$work/section-worker.md"
check "--after, that content with carriage returns: the same content, one read, written once" \
  "$(is "$rc|$(view_calls)|$(edit_calls)|$sleeps" '0|1|1|')"
for stale in body-lead.md body-older-changelog.md; do
  section_views=$stale
  section_run '## Worker image' "$work/section-worker.md"
  check "--after, a body that never holds that content ($stale): exits 1 after six reads, writing nothing" \
    "$(is "$rc|$(view_calls)|$(edit_calls)|$sleeps|$edited" '1|6|0|1 2 4 8 16 |')"
  check "  naming the section and the content it waited for" \
    "$(contains "$out" "^::error::release-push\.sh release-section: the ## Changelog section of the body GitHub gives is not the one an earlier step wrote (sha256 $entry_sha), in six reads")"
done
section_views=''
for bad in '### Changelog' $'## Changelog\nextra' $'## Changelog\r'; do
  section_after=$bad
  printf -v shown '%q' "$bad"
  section_run '## Worker image' "$work/section-worker.md"
  check "--after a heading that is no level-two heading line ($shown): exits 2, calling no gh, naming it" \
    "$(is "$rc|$calls|$([[ $out == *"the heading $shown is not a level-two heading line"* ]] && echo true || echo false)" '2||true')"
done
section_after='## Changelog'
for bad in '' 'ABC' "${entry_sha}0"; do
  section_after_sha=$bad
  section_run '## Worker image' "$work/section-worker.md"
  check "--after with a digest that is not 64 lower-case hex ($(printf '%q' "$bad")): exits 2, calling no gh" \
    "$(is "$rc|$calls|$(contains "$out" 'not 64 lower-case hex; refusing it$')" '2||true')"
done
# The digest of no text is what a body without the section gives: it would let any body through.
section_after_sha=$(sha256sum < /dev/null | cut -d' ' -f1)
section_views='body-lead.md'
section_run '## Worker image' "$work/section-worker.md"
check "--after with the digest of no text: exits 2, calling no gh, naming why" \
  "$(is "$rc|$calls|$(printf -v shown '%q' "$section_after"; [[ $out == *"::error::release-push.sh release-section: --after $shown names the digest of no text, which a body without that section matches too; refusing it"* ]] && echo true || echo false)" '2||true')"
section_views=''
section_after=''
section_after_sha=''

echo
echo "Case 11c: aws-provider-decision decides from the AWS provider's own release: build, nothing, refuse or finish"
# A bare origin and two clones, as the tag cases have them. The provider's tag is pushed from clone
# b, so clone a, which the command runs in, meets it only through the fetch the command makes. The
# stub gh, first on PATH in a directory of its own, logs each call to $APD_DIR/calls. The REST tag
# route answers GitHub's 404, as it does for a draft and for no release alike, unless
# $APD_DIR/release exists: that directory is then the published release, and the route applies
# the call's --jq to {draft: false, assets: [each file there]}. `gh release download` copies each
# --pattern file of it into --dir, and `gh release upload` copies each asset into it, refusing a
# name it holds without --clobber as gh 2.98.0 does. $APD_FAIL=read fails the lookup as a 502.
# gh-read.sh's read of the rate_limit route is answered with both budgets whole.
apd="$work/apd"
mkdir -p "$apd/bin"
cat > "$apd/bin/gh" <<'GH'
#!/usr/bin/env bash
if [ "$1 $2" = "api rate_limit" ]; then
  jq -n --argjson reset "$(($(date +%s) + 3600))" \
    '{resources: {core: {remaining: 5000, reset: $reset}, graphql: {remaining: 5000, reset: $reset}}}' | jq -r "$4"
  exit 0
fi
{ printf '[%s]' "$@"; printf '\n'; } >> "$APD_DIR/calls"
release=$APD_DIR/release
case "$1 $2" in
  "api repos/example/repo/releases/tags/"*)
    if [ "${APD_FAIL:-}" = read ]; then
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    elif [ ! -d "$release" ]; then
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    fi
    [ "$3" = --jq ] || { echo "a lookup without --jq: $*" >&2; exit 3; }
    (cd "$release" && ls -A) | jq -R . | jq -s '{draft: false, assets: map({name: .})}' | jq -r "$4" ;;
  "release download")
    dir='' patterns=()
    shift 3
    while [ $# -gt 0 ]; do
      case $1 in
        --dir) dir=$2; shift 2 ;;
        --pattern) patterns+=("$2"); shift 2 ;;
        --repo) shift 2 ;;
        *) echo "unexpected download argument: $1" >&2; exit 3 ;;
      esac
    done
    mkdir -p "$dir"
    for pattern in "${patterns[@]}"; do cp "$release/$pattern" "$dir/"; done ;;
  "release upload")
    assets=() clobber=false
    shift 3
    while [ $# -gt 0 ]; do
      case $1 in
        --repo) shift 2 ;;
        --clobber) clobber=true; shift ;;
        *) assets+=("$1"); shift ;;
      esac
    done
    for asset in "${assets[@]}"; do
      if [ -e "$release/${asset##*/}" ] && ! "$clobber"; then
        echo "asset under the same name already exists: [${asset##*/}]" >&2
        exit 1
      fi
    done
    for asset in "${assets[@]}"; do cp "$asset" "$release/"; done ;;
  *) echo "unexpected gh call: $*" >&2; exit 3 ;;
esac
GH
chmod +x "$apd/bin/gh"
apd_version=7.50.0-infra8591.1
apd_tag=envoy-infra-aws-v$apd_version
apd_record=pulumi-resource-aws-v$apd_version-build.json
apd_files=("pulumi-resource-aws-v$apd_version-source.tar.gz")
for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
  apd_files+=("pulumi-resource-aws-v$apd_version-$target.tar.gz")
done
apd_identity=$(printf '1%.0s' $(seq 64))
apd_other=$(printf '2%.0s' $(seq 64))
# apd_release <identity>: the complete published release of $apd_tag: each file, the build record
# holding <identity>, and SHA256SUMS over them, as aws-provider-publish writes it.
apd_release() {
  rm -rf "$apd/release"
  mkdir -p "$apd/release"
  for name in "${apd_files[@]}"; do
    printf 'bytes of %s\n' "$name" > "$apd/release/$name"
  done
  jq -n --arg identity "$1" '{version: "7.50.0-infra8591.1", identity: $identity}' > "$apd/release/$apd_record"
  (cd "$apd/release" && sha256sum -- "${apd_files[@]}" "$apd_record" > SHA256SUMS)
}
# apd_run <sha> [<argument>...]: the command from clone a with $GITHUB_SHA <sha>, over the tag, this
# checkout's identity, the record and the files where no argument is given; sets out, rc, err and
# calls.
apd_run() {
  local sha=$1
  shift
  [ $# -gt 0 ] || set -- "$apd_tag" "$apd_identity" "$apd_record" "${apd_files[@]}"
  : > "$apd/calls"
  set +e
  out=$(cd "$apd/repo/a" && env GITHUB_SHA="$sha" GITHUB_REPOSITORY=example/repo APD_DIR="$apd" \
    APD_FAIL="${apd_fail:-}" PATH="$apd/bin:$PATH" "$release_push" aws-provider-decision "$@" 2>"$apd/err")
  rc=$?
  set -e
  err=$(<"$apd/err")
  calls=$(<"$apd/calls")
}
apd_lookup=$(argv api "repos/example/repo/releases/tags/$apd_tag" --jq '.draft, .assets[].name')
# The lookup, then one download of the record and SHA256SUMS alone, into a directory of the
# command's own.
apd_read_record() {
  local first=${calls%%$'\n'*} second=${calls#*$'\n'}
  [ "$first" = "$apd_lookup" ] && [[ $second != *$'\n'* ]] &&
    [[ $second == "[release][download][$apd_tag][--repo][example/repo][--dir]["*"][--pattern][$apd_record][--pattern][SHA256SUMS]" ]] &&
    echo true || echo false
}
setup "$apd/repo"
x=$(git -C "$apd/repo/a" rev-parse HEAD)

apd_run "$x"
check "no tag: action=build, with no call to GitHub" "$(is "$rc|$out|$calls" "0|action=build|")"

git -C "$apd/repo/b" tag "$apd_tag"
git -C "$apd/repo/b" push -q origin "$apd_tag"
change "$apd/repo/a" README.md "fix: a later commit"
y=$(git -C "$apd/repo/a" rev-parse HEAD)
apd_run "$x"
check "a tag on this commit with no published release: action=finish, after the lookup alone" \
  "$(is "$rc|$out|$calls" "0|action=finish|$apd_lookup")"
check "a tag another clone pushed: the command fetched it" \
  "$(is "$(git -C "$apd/repo/a" rev-list -n 1 "$apd_tag")" "$x")"
apd_run "$y"
check "a tag on another commit with no published release: refused, naming both commits, with no action" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh aws-provider-decision: tag ${apd_tag//./\\.} names $x, not $y, the commit this run builds, and has no published release: only a run at $x finishes it, so nothing was built$")" "1||true")"

apd_release "$apd_identity"
apd_run "$y"
check "a complete release recording this checkout's identity: action=none" "$(is "$rc|$out" "0|action=none")"
check "a complete release recording this checkout's identity: reads the release, then its record and SHA256SUMS alone" \
  "$(apd_read_record)"
apd_run "$x"
check "a complete release recording this checkout's identity, from the tag's own commit: action=none" \
  "$(is "$rc|$out" "0|action=none")"
apd_run "$y" "$apd_tag" "$apd_other" "$apd_record" "${apd_files[@]}"
check "a complete release recording another identity: refused before any build, naming both identities" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh aws-provider-decision: the release ${apd_tag//./\\.} records the source identity $apd_identity, and this checkout's is $apd_other: the build inputs changed under a version a release holds, so give pins\.json a new version; nothing was built$")" "1||true")"
check "a complete release recording another identity: read no more than the record and SHA256SUMS" "$(apd_read_record)"

rm "$apd/release/pulumi-resource-aws-v$apd_version-darwin-arm64.tar.gz"
apd_run "$x"
check "a published release short of an archive, from the tag's commit: action=finish, naming what it lacks" \
  "$(is "$rc|$out|$(contains "$err" "^The published release ${apd_tag//./\\.} lacks pulumi-resource-aws-v${apd_version//./\\.}-darwin-arm64\.tar\.gz: this run builds it at its tag's commit and uploads those files alone$")" "0|action=finish|true")"
check "a published release short of an archive: read no more than the record and SHA256SUMS" "$(apd_read_record)"
apd_run "$y"
check "a published release short of an archive, from another commit: refused, naming both commits and what it lacks" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh aws-provider-decision: tag ${apd_tag//./\\.} names $x, not $y, the commit this run builds, and its published release lacks pulumi-resource-aws-v${apd_version//./\\.}-darwin-arm64\.tar\.gz: only a run at $x finishes it, so nothing was built$")" "1||true")"
apd_run "$x" "$apd_tag" "$apd_other" "$apd_record" "${apd_files[@]}"
check "a published release short of an archive whose record holds another identity: refused, even from the tag's commit" \
  "$(is "$rc|$out|$(contains "$err" "records the source identity $apd_identity, and this checkout's is $apd_other")" "1||true")"
apd_release "$apd_identity"
rm "$apd/release/SHA256SUMS"
apd_run "$x"
check "a published release without SHA256SUMS, from the tag's commit: action=finish, naming SHA256SUMS" \
  "$(is "$rc|$out|$(contains "$err" "lacks SHA256SUMS: this run builds it")" "0|action=finish|true")"
apd_run "$y"
check "a published release without SHA256SUMS, from another commit: refused naming both commits" \
  "$(is "$rc|$out|$(contains "$err" "names $x, not $y, the commit this run builds, and its published release lacks SHA256SUMS")" "1||true")"
apd_release "$apd_identity"
rm "$apd/release/$apd_record"
apd_run "$x"
check "a published release without its record, from the tag's commit: action=finish, downloading SHA256SUMS alone" \
  "$(is "$rc|$out|$([[ ${calls#*$'\n'} == "[release][download][$apd_tag][--repo][example/repo][--dir]["*"][--pattern][SHA256SUMS]" ]] && echo true || echo false)" "0|action=finish|true")"
apd_release "$apd_identity"
jq -n --arg identity "$apd_other" '{identity: $identity}' > "$apd/release/$apd_record"
apd_run "$y" "$apd_tag" "$apd_other" "$apd_record" "${apd_files[@]}"
check "a record that is not the one SHA256SUMS lists: refused, even where it holds this checkout's identity" \
  "$(is "$rc|$out|$(contains "$err" "$apd_record of the release ${apd_tag//./\\.} is not the file its SHA256SUMS lists$")" "1||true")"
apd_release "$apd_identity"
grep -v -- "-linux-arm64.tar.gz$" "$apd/release/SHA256SUMS" > "$apd/sums" && mv "$apd/sums" "$apd/release/SHA256SUMS"
rm "$apd/release/pulumi-resource-aws-v$apd_version-linux-arm64.tar.gz"
apd_run "$x"
check "a published SHA256SUMS that does not list an archive the release lacks: refused before any build, from the tag's commit too" \
  "$(is "$rc|$out|$(contains "$err" "lists pulumi-resource-aws-v${apd_version//./\\.}-linux-arm64\.tar\.gz 0 times, not once, and a published checksum file is never changed")" "1||true")"
apd_release "$apd_identity"
printf '{}\n' > "$apd/release/$apd_record"
(cd "$apd/release" && sha256sum -- "${apd_files[@]}" "$apd_record" > SHA256SUMS)
apd_run "$y"
check "a record with no identity: refused" \
  "$(is "$rc|$out|$(contains "$err" "$apd_record of the release ${apd_tag//./\\.} records no source identity$")" "1||true")"
apd_release "$apd_identity"
apd_fail='read' apd_run "$y"
check "a lookup GitHub fails other than with its 404: refused, showing gh's words" \
  "$(is "$rc|$out|$(contains "$err" "GitHub's release lookup for ${apd_tag//./\\.} failed, as gh says above, so nothing was decided$")|$(contains "$err" 'HTTP 502')" "1||true|true")"

for entry in "${provider_malformed[@]}"; do
  what=${entry%%=*} v=${entry#*=}
  apd_run "$y" "envoy-infra-aws-v$v" "$apd_identity" "$apd_record" "${apd_files[@]}"
  check "a provider tag of $what: refused before git or GitHub is read" \
    "$(is "$rc|$out|$calls|$(contains "$err" "the tag envoy-infra-aws-v${v//./\\.} is not envoy-infra-aws-vX\.Y\.Z-infra8591\.N; refusing it$")" "1|||true")"
done
apd_run "$y" "envoy-infra-v$apd_version" "$apd_identity" "$apd_record" "${apd_files[@]}"
check "a tag of another prefix: refused" "$(is "$rc|$out|$calls" "1||")"
for bad in "${apd_identity:1}" "${apd_identity}1" "${apd_identity:1}g" "$(printf 'A%.0s' $(seq 64))" ''; do
  printf -v shown '%q' "$bad"
  apd_run "$y" "$apd_tag" "$bad" "$apd_record" "${apd_files[@]}"
  check "an identity that is not 64 lower-case hex ($shown): refused" \
    "$(is "$rc|$out|$calls|$(contains "$err" 'is not 64 lower-case hex; refusing it$')" "1|||true")"
done
apd_run "$y" "$apd_tag" "$apd_identity" "$apd_record" '*.tar.gz'
check "a file name gh would read as more than one file: refused" \
  "$(is "$rc|$out|$calls|$(contains "$err" "is not a file name of letters, digits")" "1|||true")"
apd_run not-a-sha
check "a \$GITHUB_SHA that is not 40 lower-case hex: refused" \
  "$(is "$rc|$out|$(contains "$err" 'GITHUB_SHA names the commit this run releases')" "1||true")"
apd_run "$y" "$apd_tag" "$apd_identity" "$apd_record"
check "no file: refused naming what is needed" \
  "$(is "$rc|$out|$(contains "$err" 'a tag, a source identity, a record and at least one file are needed')" "1||true")"

echo
echo "Case 11c2: release-gaps names what the provider's publish uploads, and add-asset replaces no published file"
# The stub gh of Case 11c, whose release directory is the published release of $apd_tag.
# $apd/built holds the six files a build hands over, each archive a gzipped tar as the leak guard
# lists one. Each case makes the published release from them, copies them to $apd/out as this
# run's build, changes one thing, and runs release-gaps there; where it names files to upload,
# gaps_upload puts each on the release with add-asset, as aws-provider-publish's last step does.
mkdir -p "$apd/built" "$apd/tar"
for name in "${apd_files[@]}"; do
  printf 'payload of %s\n' "$name" > "$apd/tar/payload"
  tar -czf "$apd/built/$name" -C "$apd/tar" payload
done
jq -n --arg identity "$apd_identity" '{version: "7.50.0-infra8591.1", identity: $identity, seconds: 1}' > "$apd/built/$apd_record"
gaps_names=("${apd_files[@]}" "$apd_record")
darwin=pulumi-resource-aws-v$apd_version-darwin-arm64.tar.gz
amd64=pulumi-resource-aws-v$apd_version-linux-amd64.tar.gz
source_archive=pulumi-resource-aws-v$apd_version-source.tar.gz
sha_of() { sha256sum -- "$1" | cut -d' ' -f1; }
# gaps_published [<name>...]: the published release, every built file and SHA256SUMS over them,
# without the <name>s.
gaps_published() {
  local name
  rm -rf "$apd/release"
  cp -r "$apd/built" "$apd/release"
  (cd "$apd/release" && sha256sum -- "${gaps_names[@]}" > SHA256SUMS)
  for name in "$@"; do
    rm "$apd/release/$name"
  done
}
gaps_fresh() {
  rm -rf "$apd/out"
  cp -r "$apd/built" "$apd/out"
}
# gaps_run [<argument>...]: release-gaps from $apd, over the tag, out and the six files where no
# argument is given; sets rc, out, err and calls.
gaps_run() {
  [ $# -gt 0 ] || set -- "$apd_tag" out "${gaps_names[@]}"
  : > "$apd/calls"
  set +e
  out=$(cd "$apd" && env GITHUB_REPOSITORY=example/repo APD_DIR="$apd" APD_FAIL='' PATH="$apd/bin:$PATH" \
    "$release_push" release-gaps "$@" 2>"$apd/err")
  rc=$?
  set -e
  err=$(<"$apd/err")
  calls=$(<"$apd/calls")
}
# gaps_block <subjects|files>: the lines of that multiline output.
gaps_block() {
  awk -v opening="$1<<${1^^}" -v closing="${1^^}" 'on && $0 == closing { exit } on { print } $0 == opening { on = 1 }' <<<"$out"
}
gaps_add_asset() {
  (cd "$apd" && env GITHUB_REPOSITORY=example/repo APD_DIR="$apd" APD_FAIL='' PATH="$apd/bin:$PATH" \
    "$release_push" add-asset "$apd_tag" "$1") >> "$apd/upload.out" 2>&1
}
# gaps_upload: add-asset of each file the files output names, stopping at the first that fails;
# sets rc.
gaps_upload() {
  local file
  rc=0
  : > "$apd/upload.out"
  while IFS= read -r file; do
    [ -n "$file" ] || continue
    gaps_add_asset "$file" || { rc=$?; return 0; }
  done <<<"$(gaps_block files)"
}

rm -rf "$apd/release"
gaps_fresh
gaps_run
check "no published release: published=false, every file attested, every file and SHA256SUMS uploaded" \
  "$(is "$rc|$(head -n 1 <<<"$out")|$(gaps_block subjects)|$(gaps_block files)" \
    "0|published=false|$(printf 'out/%s\n' "${gaps_names[@]}")|$(printf 'out/%s\n' "${gaps_names[@]}" SHA256SUMS)")"
check "no published release: SHA256SUMS over the six files this run built" \
  "$(is "$(<"$apd/out/SHA256SUMS")" "$(cd "$apd/built" && sha256sum -- "${gaps_names[@]}")")"

gaps_published
gaps_fresh
gaps_run
check "a complete published release: nothing to attest or upload, and no SHA256SUMS written" \
  "$(is "$rc|$out|$([ ! -e "$apd/out/SHA256SUMS" ] && echo none)" "0|published=true"$'\n''subjects<<SUBJECTS'$'\n''SUBJECTS'$'\n''files<<FILES'$'\n''FILES|none')"

gaps_published "$darwin"
gaps_fresh
gaps_run
check "a published release short of an archive this run rebuilt as SHA256SUMS lists it: that archive alone attested and uploaded" \
  "$(is "$rc|$(head -n 1 <<<"$out")|$(gaps_block subjects)|$(gaps_block files)|$([ ! -e "$apd/out/SHA256SUMS" ] && echo none)" \
    "0|published=true|out/$darwin|out/$darwin|none")"
gaps_upload
check "a published release short of an archive: add-asset puts it there, every file and the SHA256SUMS it held unchanged" \
  "$(is "$rc|$(cd "$apd/release" && sha256sum --quiet -c SHA256SUMS && echo all-match)|$(find "$apd/release" -type f | wc -l)" "0|all-match|7")"

gaps_published "$darwin" "$apd_record"
gaps_fresh
printf 'another build\n' > "$apd/tar/payload"
tar -czf "$apd/out/$darwin" -C "$apd/tar" payload
jq -n --arg identity "$apd_identity" '{version: "7.50.0-infra8591.1", identity: $identity, seconds: 2}' > "$apd/out/$apd_record"
gaps_run
check "rebuilt files whose digests are not the ones the published SHA256SUMS lists: refused naming each and both digests" \
  "$(is "$rc|$out|$(contains "$err" "does not hold this run's $darwin, which it lists as $(sha_of "$apd/built/$darwin") and this run built as $(sha_of "$apd/out/$darwin"); $apd_record, which it lists as $(sha_of "$apd/built/$apd_record") and this run built as $(sha_of "$apd/out/$apd_record"): nothing was uploaded$")" "1||true")"

gaps_published "$darwin"
grep -v -- "$darwin\$" "$apd/release/SHA256SUMS" > "$apd/sums" && mv "$apd/sums" "$apd/release/SHA256SUMS"
gaps_fresh
gaps_run
check "a file the release lacks that its SHA256SUMS does not list: refused, with nothing to upload" \
  "$(is "$rc|$out|$(contains "$err" "$darwin, which it does not list once: nothing was uploaded$")" "1||true")"

# The published source archive is another build's than this run's, so the SHA256SUMS written can
# hold its digest only by hashing the published copy.
gaps_published "$amd64" SHA256SUMS
printf 'the published source\n' > "$apd/tar/payload"
tar -czf "$apd/release/$source_archive" -C "$apd/tar" payload
rm -rf "$apd/expected"
cp -r "$apd/release" "$apd/expected"
cp "$apd/built/$amd64" "$apd/expected/"
gaps_fresh
gaps_run
check "a published release without SHA256SUMS: the archive it lacks attested, that archive and SHA256SUMS uploaded" \
  "$(is "$rc|$(head -n 1 <<<"$out")|$(gaps_block subjects)|$(gaps_block files)" "0|published=true|out/$amd64|out/$amd64"$'\n'"out/SHA256SUMS")"
check "a published release without SHA256SUMS: written from the published files' own digests and the rebuilt archive's" \
  "$(is "$(<"$apd/out/SHA256SUMS")" "$(cd "$apd/expected" && sha256sum -- "${gaps_names[@]}")")"
gaps_upload
check "a published release without SHA256SUMS: add-asset puts both there, the published source archive unchanged" \
  "$(is "$rc|$(cd "$apd/release" && sha256sum --quiet -c SHA256SUMS && echo all-match)|$(sha_of "$apd/release/$source_archive")" \
    "0|all-match|$(sha_of "$apd/expected/$source_archive")")"

held_before=$(sha_of "$apd/release/$source_archive")
gaps_fresh
: > "$apd/upload.out"
gaps_add_asset "out/$source_archive" && rc=0 || rc=$?
check "an upload over a name the published release holds: exits 3, the published file unchanged" \
  "$(is "$rc|$(sha_of "$apd/release/$source_archive")|$(contains "$(<"$apd/upload.out")" "holds an asset named ${source_archive//./\\.} already, and it was not replaced")" "3|$held_before|true")"

gaps_published
gaps_fresh
rm "$apd/out/$darwin"
gaps_run
check "a file this run did not build: refused before GitHub is read" \
  "$(is "$rc|$out|$calls|$(contains "$err" "out/$darwin is not a regular file$")" "1|||true")"
gaps_fresh
printf 'a build job wrote this\n' > "$apd/out/SHA256SUMS"
gaps_run
check "a directory already holding SHA256SUMS: refused before GitHub is read" \
  "$(is "$rc|$out|$calls|$(contains "$err" 'already holds a SHA256SUMS, which this command writes$')" "1|||true")"
gaps_fresh
gaps_run "$apd_tag" out "${gaps_names[@]}" SHA256SUMS
check "SHA256SUMS among the files: refused, since the command writes it" \
  "$(is "$rc|$out|$calls|$(contains "$err" 'other than SHA256SUMS, which this command writes; refusing it$')" "1|||true")"

echo
echo "Case 11d: aws-provider-notes names the AWS provider a component release accepts where the previous release accepted another"
# One repository whose commits release runs tagged: the first holds no pins.json, the next accepts
# 7.50.0-infra8591.1, then one changes neither and the next raises N. Each README.md holds the
# consumer contract between a heading above and one below; the contract holds a level-five heading
# and a code fence whose `#` line is no heading, both of which the copy keeps, and the patterns
# envoy-infra-aws-v<version> and ${VERSION}, twice each, which the notes write as the concrete tag
# and version. A tag that is no release (an rc, the provider's own tag) and a higher release on an
# older commit bound nothing.
an="$work/an"
git init -q -b main "$an"
identity "$an"
an_contract=$(
  cat <<'CONTRACT'
Set both on the existing registration, in one update: the version the release envoy-infra-aws-v<version> carries and `https://github.com/example/repo/releases/download/envoy-infra-aws-v${VERSION}`.

##### A detail

```
# a comment, no heading
pulumi plugin install resource aws --server 'https://github.com/example/repo/releases/download/envoy-infra-aws-v${VERSION}'
```

Run a preview first, with no replacement of the Cloud Map service or the ECS service. envoy-infra-aws-v<version> holds the archives.
CONTRACT
)
# What the notes hold for that contract, @V@ standing for the provider version.
an_concrete=$(
  cat <<'CONTRACT'
Set both on the existing registration, in one update: the version the release envoy-infra-aws-v@V@ carries and `https://github.com/example/repo/releases/download/envoy-infra-aws-v@V@`.

##### A detail

```
# a comment, no heading
pulumi plugin install resource aws --server 'https://github.com/example/repo/releases/download/envoy-infra-aws-v@V@'
```

Run a preview first, with no replacement of the Cloud Map service or the ECS service. envoy-infra-aws-v@V@ holds the archives.
CONTRACT
)
# an_commit <tag> <README.md's contract section, or - for none> [<pins.json version>]: commit README.md
# and pins.json as given, then tag the commit.
an_commit() {
  mkdir -p "$an/packages/envoy/infra/aws-provider"
  if [ "$2" = - ]; then
    printf '# envoy-infra\n\n### The command\n\nMore.\n' > "$an/packages/envoy/infra/README.md"
  else
    printf '# envoy-infra\n\n### The AWS provider for `aws:NatsService`\n\nIntro.\n\n#### The consumer contract\n\n%s\n\n### The command\n\nMore.\n' \
      "$2" > "$an/packages/envoy/infra/README.md"
  fi
  if [ -n "${3:-}" ]; then
    printf '{\n  "version": "%s"\n}\n' "$3" > "$an/packages/envoy/infra/aws-provider/pins.json"
  fi
  git -C "$an" add -A
  git -C "$an" commit -q -m "release $1"
  git -C "$an" tag "$1"
}
aws_notes_run() {
  set +e
  out=$(cd "$an" && GITHUB_REPOSITORY=example/repo "$release_push" aws-provider-notes "$@" 2>"$work/an.err")
  rc=$?
  set -e
  err=$(<"$work/an.err")
}
an_expected() {
  # shellcheck disable=SC2016 # literal Markdown backticks
  printf 'This release'\''s `aws:NatsService` accepts the corrected AWS provider plugin pulumi-resource-aws `%s` alone. %s\n\n' "$1" "$2"
  # shellcheck disable=SC2016 # literal Markdown backticks
  printf -- '- version: `%s`\n' "$1"
  printf -- '- provider release: [envoy-infra-aws-v%s](https://github.com/example/repo/releases/tag/envoy-infra-aws-v%s)\n' "$1" "$1"
  # shellcheck disable=SC2016 # literal Markdown backticks
  printf -- '- download URL: `https://github.com/example/repo/releases/download/envoy-infra-aws-v%s`\n\n%s' "$1" "${an_concrete//@V@/$1}"
}
# no_pattern: whether the notes in $out hold neither pattern and name the concrete download URL
# where the README.md section named the pattern's.
no_pattern() {
  # shellcheck disable=SC2016 # the literal pattern, which no notes may hold
  if [[ $out != *'${VERSION}'* && $out != *'envoy-infra-aws-v<version>'* ]] &&
    [ "$(grep -o "https://github\.com/example/repo/releases/download/envoy-infra-aws-v${1//./\\.}" <<<"$out" | wc -l)" = 3 ]; then
    echo true
  else
    echo false
  fi
}
an_commit envoy-infra-v0.1.0 "$an_contract"
git -C "$an" tag envoy-infra-v0.2.5-rc.1
an_commit envoy-infra-v0.2.0 "$an_contract" 7.50.0-infra8591.1
git -C "$an" tag envoy-infra-v0.9.0
git -C "$an" tag envoy-infra-aws-v7.50.0-infra8591.1
printf 'A later line.\n' >> "$an/packages/envoy/infra/README.md"
git -C "$an" commit -q -am "docs: a line outside the contract"
git -C "$an" tag envoy-infra-v0.3.0
an_commit envoy-infra-v0.4.0 "$an_contract" 7.50.0-infra8591.2

aws_notes_run envoy-infra-v0.1.0
check "a release that accepts no provider: prints nothing" "$(is "$rc|$out" "0|")"
aws_notes_run envoy-infra-v0.2.0
check "the first release to accept a provider: the section, the contract copied from README.md with its patterns made concrete" \
  "$(is "$rc|$out" "0|$(an_expected 7.50.0-infra8591.1 'The previous release, envoy-infra-v0.1.0, accepted no corrected AWS provider.')")"
check "the first release to accept a provider: no envoy-infra-aws-v<version> or \${VERSION} left, the concrete URL each time" \
  "$(no_pattern 7.50.0-infra8591.1)"
aws_notes_run envoy-infra-v0.3.0
check "a release that accepts what the release below it accepted: prints nothing, past an rc tag" "$(is "$rc|$out" "0|")"
aws_notes_run envoy-infra-v0.4.0
check "a release that raised N: the section names the previous release below it and what it accepted" \
  "$(is "$rc|$out" "0|$(an_expected 7.50.0-infra8591.2 'The previous release, envoy-infra-v0.3.0, accepted 7.50.0-infra8591.1.')")"
check "a release that raised N: the raised version's concrete tag and URL, with no pattern left" \
  "$(no_pattern 7.50.0-infra8591.2)"
an_section=$out
printf 'envoy-infra v0.4.0\n' > "$work/body.md"
rm -f "$work/edited.md"
set +e
printf '%s\n' "$an_section" | (cd "$work" && GITHUB_REPOSITORY=example/repo GH_TEST_DIR="$work" GH_TEST_RELEASE=published \
  GH_TEST_FAIL='' LEAK_REFUSE='' PATH="$work/bin:$PATH" "$release_push" release-section envoy-infra-v0.4.0 '## AWS provider' -) \
  > "$work/an-section.out" 2>&1
rc=$?
set -e
check "the section, piped to release-section as publish's step does: written under ## AWS provider" \
  "$(is "$rc|$(<"$work/edited.md")" "0|$(printf 'envoy-infra v0.4.0\n\n## AWS provider\n\n%s' "$an_section")")"

an_commit envoy-infra-v0.5.0 - 7.50.0-infra8591.3
aws_notes_run envoy-infra-v0.5.0
check "a README.md without the contract's heading: refused naming it, printing nothing" \
  "$(is "$rc|$out|$(contains "$err" "packages/envoy/infra/README\.md at envoy-infra-v0\.5\.0 holds no heading line '#### The consumer contract'")" "1||true")"
an_commit envoy-infra-v0.6.0 '' 7.50.0-infra8591.4
aws_notes_run envoy-infra-v0.6.0
check "a contract section with no text: refused naming it, printing nothing" \
  "$(is "$rc|$out|$(contains "$err" "the '#### The consumer contract' section of packages/envoy/infra/README\.md at envoy-infra-v0\.6\.0 holds no text$")" "1||true")"
an_commit envoy-infra-v0.7.0 "$an_contract" 7.50.0
aws_notes_run envoy-infra-v0.7.0
check "a pins.json version of another form: refused naming it" \
  "$(is "$rc|$out|$(contains "$err" "packages/envoy/infra/aws-provider/pins\.json at envoy-infra-v0\.7\.0 holds the version 7\.50\.0, not X\.Y\.Z-infra8591\.N")" "1||true")"
aws_notes_run envoy-infra-v9.9.9
check "a tag the checkout lacks: refused" "$(is "$rc|$out|$(contains "$err" 'this checkout holds no tag envoy-infra-v9\.9\.9$')" "1||true")"
for bad in envoy-infra-aws-v7.50.0-infra8591.1 envoy-infra-v0.4 envoy-infra-v0.04.0; do
  aws_notes_run "$bad"
  check "a tag that is not envoy-infra-vX.Y.Z ($bad): refused" \
    "$(is "$rc|$out|$(contains "$err" "the tag ${bad//./\\.} is not envoy-infra-vX\.Y\.Z; refusing it$")" "1||true")"
done
aws_notes_run
check "no tag: refused naming the usage" "$(is "$rc|$out|$(contains "$err" 'usage: release-push\.sh aws-provider-notes <tag>$')" "1||true")"
an2="$work/an2"
git init -q -b main "$an2"
identity "$an2"
an=$an2 an_commit envoy-infra-v0.1.0 "$an_contract" 7.50.0-infra8591.1
an=$an2 aws_notes_run envoy-infra-v0.1.0
check "the first envoy-infra release of all: the section says no earlier release exists" \
  "$(is "$rc|$out" "0|$(an_expected 7.50.0-infra8591.1 'No earlier envoy-infra release exists.')")"

echo
echo "Case: release.yaml's worker_image_release names the image on the release from a checkout"
# That job's last step runs release-push.sh out of the checkout, and the job made none until this
# change, so the step exited 127 on every legion release and the release body never got its
# "## Worker image" section. The step names the script by the checkout's own path,
# "$GITHUB_WORKSPACE/.github/scripts/release-push.sh", the one form check-release-credentials.sh
# classes as no dependency code in a credentialed job. The step's `run:` is read out of the
# workflow by name and run twice against the stub gh above, each time with GITHUB_WORKSPACE set to
# the directory it runs in, as Actions sets it to the job's workspace: in a directory holding no
# checkout, as the job was, and in one holding the script where the step names it, as the job's
# checkout leaves it. That the job has the checkout is check-release-credentials.sh's rule 6, not
# a text match here.
workflow="$script_dir/../workflows/release.yaml"
# workflow_job <job>: the job's lines in $workflow, from its key to the next job's.
workflow_job() {
  awk -v job="  $1:" '
    $0 == job { in_job = 1; next }
    in_job && /^  [A-Za-z_][A-Za-z0-9_-]*:/ { exit }
    in_job { print }
  ' "$workflow"
}
# workflow_step_run <job> <step name>: that step's `run: |` body, unindented. The job's lines come
# in on a here-string, not a pipe: this awk exits at the body's end, and under pipefail the
# writing side of a pipe it left could fail with SIGPIPE.
workflow_step_run() {
  awk -v name="      - name: $2" '
    $0 == name { step = 1; next }
    step && /^      - / { exit }
    step && $0 == "        run: |" { body = 1; next }
    body && $0 != "" && $0 !~ /^          / { exit }
    body { sub(/^          /, ""); print }
  ' <<<"$(workflow_job "$1")"
}
printf '%s\n' 'jobs:' '  first:' '    steps:' '      - name: First step' '        run: |' '          echo first' \
  '  second-job-2:' '    steps:' '      - name: Later step' '        run: |' '          echo later' \
  > "$work/two-jobs.yaml"
check "a job's lines end at the next job's key, a hyphen and a digit in its id" \
  "$(is "$(workflow="$work/two-jobs.yaml" workflow_job first)" \
    "$(printf '%s\n' '    steps:' '      - name: First step' '        run: |' '          echo first')")"
check "  so a step of that next job is no step of this one" \
  "$(is "$(workflow="$work/two-jobs.yaml" workflow_step_run first "Later step")" "")"
name_step=$(workflow_step_run worker_image_release "Name the worker image on the legion release")
check "that job's last step runs the checkout's release-push.sh release-section over the worker image reference" \
  "$(contains "$name_step" '"\$GITHUB_WORKSPACE/\.github/scripts/release-push\.sh" release-section "\${after\[@\]}" "\$RELEASE_TAG" .## Worker image. -')"
ref='ghcr.io/example/repo/worker@sha256:1111111111111111111111111111111111111111111111111111111111111111'
printf 'Generated notes\n' > "$work/body.md"
# run_name_step <dir> [<changelog digest> [<notes>]]: that step's body in <dir>, under `bash -e`,
# the shell GitHub runs a `run:` with where neither the step nor the workflow's or the job's
# `defaults.run.shell` names one, and with the environment worker_image_release gives it,
# GITHUB_WORKSPACE being <dir> whatever the environment this test runs in holds (a CI job sets its
# own), CHANGELOG the publish job's legion_changelog output and NOTES legion_build's notes output;
# leaves rc, out (combined), the stub's call log in calls and the waits in sleeps.
run_name_step() {
  : > "$work/calls"
  : > "$work/sleeps"
  rm -f "$work/edited.md"
  set +e
  out=$(cd "$1" && env GITHUB_WORKSPACE="$1" GITHUB_REPOSITORY=example/repo GH_TEST_DIR="$work" \
    GH_TEST_RELEASE=published GH_TEST_FAIL='' GH_TOKEN=token REF="$ref" RELEASE_TAG=legion-v1.2.3 \
    CHANGELOG="${2-}" NOTES="${3-}" PATH="$work/section-bin:$work/bin:$PATH" bash -e -c "$name_step" 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/calls")
  sleeps=$(tr '\n' ' ' < "$work/sleeps")
}
mkdir -p "$work/wir-bare" "$work/wir-checkout/.github/scripts"
cp "$release_push" "$work/wir-checkout/.github/scripts/release-push.sh"
cp "$script_dir/gh-read.sh" "$work/wir-checkout/.github/scripts/gh-read.sh"
leak_rules_into "$work/wir-checkout"
# Both runs are a release with no changelog rendered: no digest, and legion_build's notes false.
run_name_step "$work/wir-bare" '' false
check "with no checkout: the step exits 127, having called no gh, as every legion release did" \
  "$(is "$rc|$calls|$(contains "$out" 'release-push\.sh: No such file or directory')" "127||true")"
run_name_step "$work/wir-checkout" '' false
# The notes file release-section hands gh is its own temporary one, so the last argument of the
# edit call is cut away before the two calls are compared.
check "with the checkout: the step exits 0, viewing the body and editing it once" \
  "$(is "$rc|$(wc -l <<<"$calls")|$(sed -n 1p <<<"$calls")|$(sed -n '2s/\[[^]]*\]$//p' <<<"$calls")" \
    "0|2|$(argv release view legion-v1.2.3 --repo example/repo --json body -q .body)|$(argv release edit legion-v1.2.3 --repo example/repo --notes-file)")"
check "with the checkout: the body keeps its notes and gets the digest under ## Worker image" \
  "$(is "$(<"$work/edited.md")" "$(printf 'Generated notes\n\n## Worker image\n\n`%s`' "$ref")")"
# The chain that keeps legion's changelog in the body: the publish job's changelog step (id
# legion_changelog) writes its content's section-sha256 to its outputs before the write, the job
# exports it as legion_changelog, and this step reads that output as CHANGELOG and names it with
# --after; where that is empty, it reads legion_build's notes output as NOTES and writes nothing
# when notes were rendered. The workflow is read as YAML and each link is read from the one job,
# step or env that holds it; then the changelog step's own body runs, and the digest it leaves is
# the one this step runs with.
# workflow_value <key>...: the value under those keys in $workflow as YAML reads it, a key in a
# list of steps naming the one step of that name; a list prints one item a line; empty where the
# keys lead to nothing.
workflow_value() {
  PYTHONDONTWRITEBYTECODE=1 python3 -c '
import sys, yaml
node = yaml.safe_load(open(sys.argv[1]))
for key in sys.argv[2:]:
    if isinstance(node, list):
        named = [step for step in node if isinstance(step, dict) and step.get("name") == key]
        node = named[0] if len(named) == 1 else None
    elif isinstance(node, dict):
        node = node.get(key)
    else:
        node = None
print("\n".join(map(str, node)) if isinstance(node, list) else "" if node is None else node)
' "$workflow" "$@"
}
changelog_name='"legion: Write the changelog into the release body"'
name_name='Name the worker image on the legion release'
# shellcheck disable=SC2016 # the workflow's own ${{ }} expressions, compared as text
{
  check "the publish job exports its changelog step's digest as legion_changelog" \
    "$(is "$(workflow_value jobs publish outputs legion_changelog)" '${{ steps.legion_changelog.outputs.sha256 }}')"
  check "  that step's id is legion_changelog" \
    "$(is "$(workflow_value jobs publish steps "${changelog_name//\"/}" id)" legion_changelog)"
  check "  and the worker step reads that output as CHANGELOG, in its own env" \
    "$(is "$(workflow_value jobs worker_image_release steps "$name_name" env CHANGELOG)" '${{ needs.publish.outputs.legion_changelog }}')"
  check "  and legion_build's notes output as NOTES, in its own env" \
    "$(is "$(workflow_value jobs worker_image_release steps "$name_name" env NOTES)" '${{ needs.legion_build.outputs.notes }}')"
  check "  an output legion_build sets" \
    "$(is "$(workflow_value jobs legion_build outputs notes)" '${{ steps.notes.outputs.notes }}')"
  check "  from jobs worker_image_release needs" \
    "$(is "$(workflow_value jobs worker_image_release needs | grep -cxE 'publish|legion_build')" 2)"
}
changelog_step=$(workflow_step_run publish "$changelog_name")
mkdir -p "$work/changelog-temp/legion-notes"
# run_changelog_step <gh failure>: the publish job's changelog step under `bash -e`, with the notes
# file under $work/changelog-temp and GH_TEST_FAIL as given; leaves rc, out, the digest it wrote to
# its outputs in changelog_sha and the stub's call log in calls.
run_changelog_step() {
  printf 'Pkg v1.0.1, built from the tag.\n' > "$work/body.md"
  : > "$work/changelog-output"
  : > "$work/calls"
  set +e
  out=$(cd "$work/wir-checkout" && env GITHUB_WORKSPACE="$work/wir-checkout" GITHUB_REPOSITORY=example/repo \
    GITHUB_OUTPUT="$work/changelog-output" RUNNER_TEMP="$work/changelog-temp" GH_TEST_DIR="$work" \
    GH_TEST_RELEASE=published GH_TEST_FAIL="$1" GH_TOKEN=token TAG=legion-v1.2.3 \
    PATH="$work/section-bin:$work/bin:$PATH" bash -e -c "$changelog_step" 2>&1)
  rc=$?
  set -e
  changelog_sha=$(sed -n 's/^sha256=//p' "$work/changelog-output")
  calls=$(<"$work/calls")
}
cp "$work/changelog-entry.md" "$work/changelog-temp/legion-notes/release-notes.md"
run_changelog_step edit
check "the changelog step leaves its content's digest even when GitHub refuses its write" \
  "$(is "$rc|$changelog_sha|$(grep -c '^\[release\]\[edit\]' <<<"$calls")" "1|$entry_sha|1")"
printf '%s\n' body-lead.md body-changelog.md > "$work/views"
run_name_step "$work/wir-checkout" "$changelog_sha"
rm -f "$work/views"
check "with that digest: a first read without the changelog is read again after a second, and the body written keeps it" \
  "$(is "$rc|$(grep -c '^\[release\]\[view\]' <<<"$calls")|$sleeps|$(<"$work/edited.md")" \
    "0|2|1 |$(printf 'Pkg v1.0.1, built from the tag.\n\n## Changelog\n\n- an entry\n\n## Worker image\n\n`%s`' "$ref")")"
printf '%s\n' body-older-changelog.md > "$work/views"
run_name_step "$work/wir-checkout" "$changelog_sha"
rm -f "$work/views"
check "with that digest: a body whose changelog is never that content is left alone, and the step fails" \
  "$(is "$rc|$(grep -c '^\[release\]\[edit\]' <<<"$calls")|$sleeps" "1|0|1 2 4 8 16 ")"
# legion_build rendered notes, and the publish job's changelog step failed before it wrote a digest
# (here its notes file never arrived), so this step cannot tell a body that holds the changelog an
# earlier attempt wrote from an older one: it writes nothing, though the first read lacks it. A notes
# output that is not there at all is as unknown, and only false lets the step write unguarded.
rm "$work/changelog-temp/legion-notes/release-notes.md"
run_changelog_step ''
check "the changelog step with no notes file: fails before any GitHub call, leaving no digest" \
  "$(is "$rc|$changelog_sha|$calls" '1||')"
for notes in true ''; do
  printf '%s\n' body-lead.md > "$work/views"
  run_name_step "$work/wir-checkout" "$changelog_sha" "$notes"
  rm -f "$work/views"
  check "  then, no digest and the notes output '$notes': the worker step exits 1, calling no gh, naming why" \
    "$(is "$rc|$calls|$(contains "$out" "^::error::The publish job left no digest of legion's changelog, and legion_build's notes output is '$notes', not false: release legion-v1\.2\.3's body may hold a changelog")" '1||true')"
done
run_name_step "$work/wir-checkout" '' false
check "no notes rendered (false): the step writes its section with nothing to wait for, one read and one edit" \
  "$(is "$rc|$(grep -c '^\[release\]\[view\]' <<<"$calls")|$(grep -c '^\[release\]\[edit\]' <<<"$calls")|$sleeps" '0|1|1|')"

echo
echo "Case: release.yaml's worker_image_release names a version only once the image's attestation verifies"
# worker_image_release names the worker image's version reference only once the digest
# worker_image reported has an attestation that verifies. Its verify step runs the consumers'
# `gh attestation verify` (docs/kubernetes/pin-by-digest-never-by-tag.md, "Pin by digest, never by tag") over that digest and
# refuses a digest with no attestation whatever result worker_image_attest reports, as when that
# call's own attest job skipped. No step after it may carry an if: or a continue-on-error:, else
# that step could run past a failed verify.
release_job=$(workflow_job worker_image_release)
check "that job needs worker_image_attest" \
  "$(contains "$release_job" '^    needs: \[\([A-Za-z_][A-Za-z0-9_-]*, \)*worker_image_attest\(, [A-Za-z_][A-Za-z0-9_-]*\)*]$')"
# job_if <job>: sets cond to that job's if: in $workflow as YAML reads it, byte for byte. The `.`
# printed after it keeps a block scalar's trailing newline through the command substitution:
# that newline is the condition's own text, and GitHub reads a `${{ }}` with one after it as a
# string, true whatever the expression says.
job_if() {
  cond=$(PYTHONDONTWRITEBYTECODE=1 python3 -c '
import sys, yaml
print(yaml.safe_load(open(sys.argv[1]))["jobs"][sys.argv[2]].get("if", ""), end=".")
' "$workflow" "$1")
  cond=${cond%.}
}
# attest_gate <condition>: "held" where the condition has no || at its top level and the exact
# success-or-skipped-and-kept gate is one of its top-level conjuncts; else why not. No other
# result or skipped call without kept=true may pass. The split is workflow_conditions.py's,
# the one check-release-credentials.sh reads an if: with.
skipped_term="needs.worker_image_attest.result == 'skipped'"
kept_term="needs.worker_image.outputs.kept == 'true'"
attest_term="needs.worker_image_attest.result == 'success' || ($skipped_term && $kept_term)"
attest_gate() {
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c '
import sys
from workflow_conditions import ConditionError, top_level_conjuncts
try:
    conjuncts = top_level_conjuncts(sys.argv[1])
except ConditionError as error:
    print("invalid condition: " + str(error))
    sys.exit(0)
term = sys.argv[2]
if conjuncts is None:
    print("an || at its top level")
elif term not in conjuncts:
    print("no top-level conjunct " + term)
else:
    print("held")
' "$1" "$attest_term"
}
job_if worker_image_release
release_if=$cond
check "its if: requires worker_image_attest success or skipped together with kept=true" "$(is "$(attest_gate "$release_if")" held)"
check "  the former success-only gate would not admit a kept image after a skipped call" \
  "$(is "$(attest_gate "always() && needs.worker_image_attest.result == 'success'")" "no top-level conjunct $attest_term")"
check "  the skipped alternative without the kept requirement is refused" \
  "$(is "$(attest_gate "always() && (needs.worker_image_attest.result == 'success' || $skipped_term)")" "no top-level conjunct $attest_term")"
check "  kept=true alone cannot admit a failed or cancelled call" \
  "$(is "$(attest_gate "always() && (needs.worker_image_attest.result == 'success' || $kept_term)")" "no top-level conjunct $attest_term")"
for result in failure cancelled; do
  unsafe_gate=${attest_term/"$skipped_term"/"needs.worker_image_attest.result == '$result'"}
  check "  an alternative admitting $result even with kept=true is refused" \
    "$(is "$(attest_gate "always() && ($unsafe_gate)")" "no top-level conjunct $attest_term")"
done
for kept in false ''; do
  unsafe_gate=${attest_term/"$kept_term"/"needs.worker_image.outputs.kept == '$kept'"}
  check "  an alternative admitting skipped with kept='$kept' is refused" \
    "$(is "$(attest_gate "always() && ($unsafe_gate)")" "no top-level conjunct $attest_term")"
done
check "  and an || after its last term, admitting a dispatch whatever that call's result, would not" \
  "$(is "$(attest_gate "$release_if || github.event_name == 'workflow_dispatch'")" "an || at its top level")"
first_term='always() &&'
bypassed_term='always() || true &&'
true_bypass=${release_if/"$first_term"/"$bypassed_term"}
check "  nor an || true in an earlier term" \
  "$(is "$([ "$true_bypass" != "$release_if" ] && attest_gate "$true_bypass")" "an || at its top level")"
check "  nor worker_image_attest's success grouped with an || true" \
  "$(is "$(attest_gate "always() && (needs.worker_image_attest.result == 'success' || true)")" \
    "no top-level conjunct $attest_term")"
check "  while an || inside parentheses, as publish's success-or-failure is, leaves it held" \
  "$(is "$(attest_gate "always() && (needs.publish.result == 'success' || needs.publish.result == 'failure') && ($attest_term)")" held)"
check "  parentheses around the whole condition leave it held" \
  "$(is "$(attest_gate "($release_if)")" held)"
check "  and nested whole parentheses leave it held" \
  "$(is "$(attest_gate "(($release_if))")" held)"
check "  whole parentheses do not hide an || bypass" \
  "$(is "$(attest_gate "((always() && ($attest_term)) || true)")" "an || at its top level")"
split_expressions="\${{ always() }} && \${{ needs.publish.outputs.tag != '' && ($attest_term) }}"
one_expression="invalid condition: template text that is not exactly one complete \${{ }} expression with no text outside it"
check "  separate template expressions are refused with the one-expression diagnostic, not a traceback" \
  "$(is "$(attest_gate "$split_expressions" 2>&1)" "$one_expression")"
check "  an unquoted \${{ in a condition written whole is refused with the one-expression diagnostic" \
  "$(is "$(attest_gate "always() \${{ && ($attest_term)")" "$one_expression")"
check "  an unquoted }} is refused with the template-delimiter diagnostic" \
  "$(is "$(attest_gate "always() }} && ($attest_term)")" "invalid condition: template delimiters outside a single-quoted literal")"
check "  an unquoted \${{ inside one \${{ }} is refused with the template-delimiter diagnostic" \
  "$(is "$(attest_gate "\${{ always() \${{ && ($attest_term) }}")" "invalid condition: template delimiters outside a single-quoted literal")"
for literal in '||' '&&' '(' ')' ') && (' "\${{" '}}'; do
  check "  quoted $literal is literal text, not an operator, parenthesis or template delimiter" \
    "$(is "$(attest_gate "\${{ (always() && '$literal' != '' && ($attest_term)) }}")" held)"
done
for literal in '||' '&&' '(' ')' ') && (' '}}'; do
  check "  quoted $literal is literal text in a condition written whole too" \
    "$(is "$(attest_gate "always() && '$literal' != '' && ($attest_term)")" held)"
done
# GitHub finds a template in an if: before it reads any quote, so a quoted ${{ opens one in a
# condition written whole, and the whole becomes a string, true whatever it says, or no
# expression at all.
for template in "\${{" "\${{ true }}"; do
  check "  but a quoted $template in a condition written whole is refused with the one-expression diagnostic" \
    "$(is "$(attest_gate "always() && '$template' != '' && ($attest_term)")" "$one_expression")"
done
# One ${{ }} is the expression only where it is the whole raw text: GitHub formats the expression
# into a space or a newline outside it, and the string it makes is true whatever it says.
wrapped_if="\${{ $release_if }}"
check "  one \${{ }} around the whole condition leaves it held" "$(is "$(attest_gate "$wrapped_if")" held)"
check "  a space before that \${{ is refused with the one-expression diagnostic" \
  "$(is "$(attest_gate " $wrapped_if")" "$one_expression")"
check "  and so is a space after its }}" \
  "$(is "$(attest_gate "$wrapped_if ")" "$one_expression")"
# block_if <indicator>: job_if of worker_image_release in a workflow whose if: is that one ${{ }},
# written as a block scalar with <indicator>.
block_if() {
  local workflow="$work/block-if.yaml"
  printf 'jobs:\n  worker_image_release:\n    if: %s\n      %s\n' "$1" "$wrapped_if" > "$workflow"
  job_if worker_image_release
}
for indicator in '|' '>'; do
  block_if "$indicator"
  check "  that \${{ }} in a block scalar ($indicator) that keeps its trailing newline is refused with the one-expression diagnostic" \
    "$(is "$(attest_gate "$cond")" "$one_expression")"
done
block_if '|-'
check "  while the block scalar that strips its trailing newline (|-) leaves it held" "$(is "$(attest_gate "$cond")" held)"
# step_at <name>: the line of that step's `- name:` in the job's lines, or nothing where it has none.
step_at() { grep -nFx -- "      - name: $1" <<<"$release_job" | cut -d: -f1 || true; }
verify_at=$(step_at "Verify the image's attestation")
tag_at=$(step_at "Tag the worker image with the legion version")
name_at=$(step_at "Name the worker image on the legion release")
check "the verify step comes before the step that tags the image with the version and the one that names it on the release" \
  "$([ -n "$verify_at" ] && [ -n "$tag_at" ] && [ -n "$name_at" ] && [ "$verify_at" -lt "$tag_at" ] && [ "$verify_at" -lt "$name_at" ] && echo true || echo false)"
step_ifs=$(contains "$release_job" '^      [- ] if:')
tolerated_errors=$(contains "$release_job" '^  *\(- \)\{0,1\}continue-on-error:')
check "no step of that job carries an if:, and nothing in it a continue-on-error:, so a failed verify skips every step after it" \
  "$(is "$step_ifs|$tolerated_errors" "false|false")"
verify_step=$(workflow_step_run worker_image_release "Verify the image's attestation")
mkdir -p "$work/verify-bin"
cat > "$work/verify-bin/gh" <<'GH'
#!/usr/bin/env bash
{ printf '[%s]' "$@"; printf '\n'; } >> "$GH_TEST_DIR/calls"
[ "$1 $2" = "attestation verify" ] || { echo "unexpected gh call: $*" >&2; exit 3; }
[ "$GH_TEST_VERIFY" = ok ] || { echo "Error: no attestations found for subject" >&2; exit 1; }
GH
chmod +x "$work/verify-bin/gh"
verify_image=ghcr.io/example/repo-worker
verify_digest=sha256:2222222222222222222222222222222222222222222222222222222222222222
verify_sha=3333333333333333333333333333333333333333
# run_verify_step <ok|refused>: that step's body, under `bash -e` as run_name_step runs one, and
# with the environment worker_image_release and the runner give it; leaves rc, out (combined) and
# calls.
run_verify_step() {
  : > "$work/calls"
  set +e
  out=$(cd "$work" && env GITHUB_REPOSITORY=example/repo GITHUB_SERVER_URL=https://github.com \
    GITHUB_SHA="$verify_sha" GH_TEST_DIR="$work" GH_TEST_VERIFY="$1" IMAGE="$verify_image" \
    DIGEST="$verify_digest" PATH="$work/verify-bin:$PATH" bash -e -c "$verify_step" 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/calls")
}
run_verify_step ok
check "an attestation that verifies: the step exits 0, having verified the digest worker_image reported, once" \
  "$(is "$rc|$(wc -l <<<"$calls")|$([[ $calls == "[attestation][verify][oci://$verify_image@$verify_digest]"* ]] && echo true || echo false)" "0|1|true")"
for flag in "[--repo][example/repo]" "[--source-digest][$verify_sha]" \
  "[--cert-identity][https://github.com/example/repo/.github/workflows/worker-image.yaml@refs/heads/main]" \
  "[--source-ref][refs/heads/main]" "[--deny-self-hosted-runners]"; do
  check "  against the consumers' policy: $flag" "$([[ $calls == *"$flag"* ]] && echo true || echo false)"
done
run_verify_step refused
check "no attestation that verifies: the step fails, so the steps after it name no version" \
  "$(is "$rc|$(contains "$out" 'no attestations found')" "1|true")"

echo
echo "Case 11b: restart leaves the release to a later unfinished run that holds this commit, else starts one"
# The stub gh, first on PATH in a directory of its own. It logs each call to $GH_TEST_DIR/calls
# as one line, each argument in brackets. `gh run list` prints $GH_TEST_RUNS, as `gh run list
# --json databaseId,number,headSha,status` does; with $GH_TEST_LAND naming a clone, it first
# lands a merge on origin's main from that clone, as a merge landing while the runs are listed
# does, and lists that merge's queued run, number 101. `gh workflow run` prints a run URL, as gh
# 2.102.0 does (nothing when $GH_TEST_QUIET is set). Either fails when $GH_TEST_FAIL names it
# (list or run). Any other call fails as unexpected; gh-read.sh's read of the rate_limit route
# after a call that exits 1 is answered apart, as in the stub above.
mkdir -p "$work/restart-bin"
cat > "$work/restart-bin/gh" <<'GH'
#!/usr/bin/env bash
[ "$1 $2" != "api rate_limit" ] || { echo 0; exit 0; }
{ printf '[%s]' "$@"; printf '\n'; } >> "$GH_TEST_DIR/calls"
case "$1 $2" in
  "run list")
    [ "$GH_TEST_FAIL" != list ] || { echo "HTTP 502: the test failed this list" >&2; exit 1; }
    if [ -n "$GH_TEST_LAND" ]; then
      git -C "$GH_TEST_LAND" commit -q --allow-empty -m "fix: a merge landing while the runs are listed"
      git -C "$GH_TEST_LAND" push -q origin HEAD:main
      printf '[{"databaseId":9101,"number":101,"headSha":"%s","status":"queued"}]\n' "$(git -C "$GH_TEST_LAND" rev-parse HEAD)"
    else
      printf '%s\n' "$GH_TEST_RUNS"
    fi ;;
  "workflow run")
    [ "$GH_TEST_FAIL" != run ] || { echo "HTTP 403: Resource not accessible by integration" >&2; exit 1; }
    [ -n "$GH_TEST_QUIET" ] || echo "https://github.com/example/repo/actions/runs/7" ;;
  *) echo "unexpected gh call: $*" >&2; exit 3 ;;
esac
GH
chmod +x "$work/restart-bin/gh"
# The commits: x1, the run's own checkout, and x2 on main from clone a, both pushed; then x3 on
# main from clone b, pushed after clone a last fetched, so clone a holds it only once restart's
# fetch has run. Clone a stands at x1, detached, as a publish job's checkout does.
setup "$work/rs"
ra="$work/rs/a"
rseed=$(git -C "$ra" rev-parse HEAD)
change "$ra" packages/pkg/index.js "fix: the first bug"
x1=$(git -C "$ra" rev-parse HEAD)
change "$ra" packages/pkg/index.js "fix: the second bug"
x2=$(git -C "$ra" rev-parse HEAD)
git -C "$ra" push -q origin HEAD:main
git -C "$work/rs/b" pull -q --ff-only origin main
change "$work/rs/b" packages/pkg/index.js "fix: the third bug"
x3=$(git -C "$work/rs/b" rev-parse HEAD)
git -C "$work/rs/b" push -q origin HEAD:main
git -C "$ra" checkout -q --detach "$x1"
# runs <number> <status> <commit>...: what `gh run list --json databaseId,number,headSha,status`
# prints for those runs, the run numbered N having the id 9000+N.
runs() {
  local json='' sep=''
  while [ $# -gt 0 ]; do
    json+="$sep{\"databaseId\":$((9000 + $1)),\"number\":$1,\"headSha\":\"$3\",\"status\":\"$2\"}"
    sep=,
    shift 3
  done
  printf '[%s]' "$json"
}
restart_run() {
  local lost=$1
  shift
  : > "$work/calls"
  set +e
  out=$(cd "$ra" && env GITHUB_REPOSITORY=example/repo GITHUB_REF_NAME=main GITHUB_RUN_NUMBER=100 \
    GITHUB_SERVER_URL=https://github.com GH_TEST_DIR="$work" GH_TEST_RUNS='[]' GH_TEST_FAIL='' \
    GH_TEST_QUIET='' GH_TEST_LAND='' PATH="$work/restart-bin:$PATH" "$@" "$release_push" restart release.yaml "$lost" 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/calls")
}
list=$(argv run list --repo example/repo --workflow release.yaml --branch main --limit 50 --json databaseId,number,headSha,status)
dispatch() { argv workflow run release.yaml --repo example/repo --ref main -f "lost_races=$1"; }
by_hand='gh workflow run release\.yaml --repo example/repo --ref main'
check "clone a does not hold the third fix yet" "$(git -C "$ra" cat-file -e "$x3^{commit}" 2>/dev/null && echo false || echo true)"
restart_run 0 GH_TEST_RUNS="$(runs 100 in_progress "$x1" 101 in_progress "$x3")"
check "a later unfinished run on a commit only origin holds: exits 0, starting nothing" "$(is "$rc|$calls" "0|$list")"
check "a later unfinished run on a commit only origin holds: the notice names the run and its commit" \
  "$(contains "$out" "^::notice title=No release run started::another run took this run.s version first; run https://github\.com/example/repo/actions/runs/9101, started later and not finished, is on main at $x3, which holds this commit: it releases this commit, or fails where a person sees it$")"
check "a later unfinished run on a commit only origin holds: restart fetched it" "$(git -C "$ra" cat-file -e "$x3^{commit}" 2>/dev/null && echo true || echo false)"
restart_run 0 GH_TEST_RUNS="$(runs 100 in_progress "$x1" 99 in_progress "$x2")"
check "only this run and an older one unfinished: starts a run with lost_races 1" "$(is "$rc|$calls" "0|$list"$'\n'"$(dispatch 1)")"
check "only this run and an older one unfinished: the notice names the run gh printed" \
  "$(contains "$out" '^::notice title=Release run started::another run took this run.s version first, so a new run on main, https://github\.com/example/repo/actions/runs/7, releases this commit (lost_races 1)$')"
restart_run 2
check "lost_races 2, no other run: starts a run with lost_races 3" "$(is "$rc|$calls" "0|$list"$'\n'"$(dispatch 3)")"
restart_run 3
check "lost_races 3, no other run: exits 1, starting nothing" "$(is "$rc|$calls" "1|$list")"
check "lost_races 3, no other run: the error names the command a person runs" \
  "$(contains "$out" "^::error title=No release run started::release-push\.sh restart: this run and the 3 before it each lost their version to another run; start a run by hand once releases stop landing: $by_hand$")"
for status in queued in_progress; do
  restart_run 0 GH_TEST_RUNS="$(runs 101 "$status" "$x2")"
  check "a later $status run on a descendant: exits 0, starting nothing" "$(is "$rc|$calls" "0|$list")"
done
restart_run 3 GH_TEST_RUNS="$(runs 101 queued "$x2")"
check "the same at lost_races 3: left to that run, exit 0" "$(is "$rc|$calls" "0|$list")"
restart_run 0 GH_TEST_RUNS="$(runs 102 in_progress "$x1")"
check "a later unfinished run on this very commit: exits 0, starting nothing, naming it" \
  "$(is "$rc|$calls|$(contains "$out" 'actions/runs/9102, started later')" "0|$list|true")"
restart_run 0 GH_TEST_RUNS="$(runs 101 completed "$x2" 99 in_progress "$x2")"
check "a later finished run and an older unfinished one on a descendant: starts a run" "$(is "$rc|$calls" "0|$list"$'\n'"$(dispatch 1)")"
restart_run 0 GH_TEST_RUNS="$(runs 101 in_progress "$rseed")"
check "a later unfinished run on an ancestor: starts a run" "$(is "$rc|$calls" "0|$list"$'\n'"$(dispatch 1)")"
restart_run 0 GH_TEST_RUNS="$(runs 101 in_progress 0123456789abcdef0123456789abcdef01234567)"
check "a later unfinished run on a commit neither side holds: starts a run" "$(is "$rc|$calls" "0|$list"$'\n'"$(dispatch 1)")"
restart_run 0 GH_TEST_RUNS="$(runs 101 in_progress HEAD)"
check "a later run whose commit is a ref name, not a sha: not read as git would read it, a run is started" \
  "$(is "$rc|$calls" "0|$list"$'\n'"$(dispatch 1)")"
restart_run 0 GH_TEST_QUIET=1
check "gh prints no URL: the notice says where to look" "$(contains "$out" 'so a new run on main, the newest run of release\.yaml, releases this commit (lost_races 1)$')"
restart_run 0 GH_TEST_FAIL=list
check "gh run list fails: exits non-zero, starting nothing" "$([ "$rc" != 0 ] && [ "$calls" = "$list" ] && echo true || echo false)"
restart_run 0 GH_TEST_FAIL=run
check "gh workflow run fails: exits non-zero, gh's own error shown" \
  "$(is "$([ "$rc" != 0 ] && echo failed || echo passed)|$(contains "$out" '^HTTP 403: Resource not accessible by integration$')" 'failed|true')"
# shellcheck disable=SC2016 # literal $(…), the forged count under test
for lost in 'a[$(touch pwned)]' 1e3 100 01 ''; do
  restart_run "$lost"
  printf -v shown '%q' "$lost"
  check "lost_races $shown: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"
done
check "a forged lost_races: nothing in it ran" "$([ ! -e "$ra/pwned" ] && echo true || echo false)"
check "a forged lost_races: the error names it and the command a person runs" \
  "$(contains "$out" "^::error title=No release run started::release-push\.sh restart: lost_races '' is not a count from 0 to 99; start a run by hand: $by_hand$")"
for name in GITHUB_REPOSITORY GITHUB_REF_NAME GITHUB_RUN_NUMBER; do
  restart_run 0 "$name="
  check "no $name: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"
done
restart_run 0 GITHUB_RUN_NUMBER=abc
check "a GITHUB_RUN_NUMBER that is not a number: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"
restart_run 0 GH_TEST_LAND="$work/rs/b"
landed=$(git -C "$work/rs/b" rev-parse HEAD)
check "a merge that lands while the runs are listed: fetched after the list, so its run is waited for, not doubled" \
  "$(is "$rc|$calls|$(contains "$out" "is on main at $landed, which holds this commit")" "0|$list|true")"

echo
echo "Case: push-tag pushes a tag with the deploy key and leaves no key behind"
# The push goes to git@github.com:<repo>.git; GIT_CONFIG_* rewrites that to a local bare origin,
# so git pushes locally and the key directory is all the script under test makes. The recording
# hook sees what the directory held while the push ran.
pt="$work/pt"
mkdir -p "$pt/tmp"
git init -q --bare "$pt/origin.git"
git init -q -b main "$pt/a"
identity "$pt/a"
git -C "$pt/a" commit -q --allow-empty -m seed
git -C "$pt/a" tag pkg-v1.0.1
record_hook "$pt/origin.git"
push_tag() {
  local tag=$1
  shift
  deploy_run "$pt/a" "$@" -- push-tag "$tag"
}
push_tag pkg-v1.0.1
check "pushes: exits 0" "$(is "$rc" 0)"
check "pushes: origin holds the tag, at the clone's commit" \
  "$(is "$(git -C "$pt/origin.git" rev-parse -q --verify refs/tags/pkg-v1.0.1)" "$(git -C "$pt/a" rev-parse pkg-v1.0.1)")"
check "pushes: the key and the pinned host keys were owner-only while the push ran" \
  "$(is "$seen" "600 key"$'\n'"600 known_hosts")"
check "pushes: nothing is left in TMPDIR" "$(is "$left" 0)"
# A tag origin lacks, so the push reaches the hook (one origin already holds is up to date).
git -C "$pt/a" tag pkg-v1.0.2
push_tag pkg-v1.0.2 PUSH_REJECT=1
check "a rejected push: exits non-zero" "$([ "$rc" != 0 ] && echo true || echo false)"
check "a rejected push: the key was written for it" "$(contains "$seen" '^600 key$')"
check "a rejected push: nothing is left in TMPDIR" "$(is "$left" 0)"
check "a rejected push: origin has no such tag" \
  "$(is "$(git -C "$pt/origin.git" tag -l pkg-v1.0.2)" "")"
push_tag pkg-v1.0.1 DEPLOY_KEY=
check "no DEPLOY_KEY: exits non-zero, with an ::error:: naming the command and the variable" \
  "$([ "$rc" != 0 ] && contains "$out" '^::error::release-push.sh push-tag: DEPLOY_KEY' || echo false)"
check "no DEPLOY_KEY: nothing is made in TMPDIR" "$(is "$left" 0)"
push_tag pkg-v1.0.1 GITHUB_REPOSITORY=
check "no GITHUB_REPOSITORY: exits non-zero, with an ::error:: naming it, making nothing in TMPDIR" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-tag: GITHUB_REPOSITORY')|$left" 'true|0' || echo false)"

echo
echo "Case: push-pin pushes release-pin, which moves the two-build tests' previous release to the tag's commit"
# The run's commit R carries the pins file; the tag names R. The branch's one commit, on R, moves
# PREVIOUS_RELEASE_COMMIT to R and changes nothing else, and the clone's HEAD, index and work tree
# stay as they were. The push goes with the deploy key, as the tag push does: the origin's
# pre-receive hook lists what lies under TMPDIR while it runs, so the case reads that the key was
# there owner-only and is gone after.
pp="$work/pp"
mkdir -p "$pp/tmp" "$pp/a/packages/envoy/scripts"
git init -q --bare "$pp/origin.git"
git init -q -b main "$pp/a"
# Not identity's "release test": a user named like the branch reads as a person's branch to a
# git wrapper that guards branch names.
git -C "$pp/a" config user.name "pin fixture"
git -C "$pp/a" config user.email "pin-fixture@example.com"
old_pin=4e54d8a5079f3d14d0cf0dcbce176686c1516e2f
printf '# the pins\nPREVIOUS_RELEASE_COMMIT=%s\nFIRST_ROLLOUT_COMMIT=edb69e0d7588ec037847182e74a04a343a0664c9\n' "$old_pin" \
  > "$pp/a/packages/envoy/scripts/dispatch-build-pins.txt"
git -C "$pp/a" add -A
git -C "$pp/a" commit -q -m "the release"
release=$(git -C "$pp/a" rev-parse HEAD)
git -C "$pp/a" tag legion-envoy-v9.9.9
record_hook "$pp/origin.git"
push_pin() {
  local tag=$1
  shift
  deploy_run "$pp/a" GITHUB_SHA="$release" "$@" -- push-pin "$tag"
}
# The origin's hook refuses a push under deploy_run's PUSH_NEED_KEY with no key file in TMPDIR,
# and takes one with the key there.
hook_push() {
  rm -rf "$pp/hook-tmp" && mkdir "$pp/hook-tmp"
  [ "$1" = keyless ] || (umask 077 && : > "$pp/hook-tmp/key")
  set +e
  TMPDIR="$pp/hook-tmp" PUSH_SEEN="$pp/hook-seen" PUSH_NEED_KEY=1 \
    git -C "$pp/a" push -q "$pp/origin.git" "$release:refs/heads/hook-probe" 2> /dev/null
  rc=$?
  set -e
  probe=$(git -C "$pp/origin.git" rev-parse -q --verify refs/heads/hook-probe || echo none)
  git -C "$pp/origin.git" update-ref -d refs/heads/hook-probe 2> /dev/null || true
}
hook_push keyless
check "the origin's hook: a push with no key file is refused" \
  "$([ "$rc" != 0 ] && is "$probe" none || echo false)"
hook_push key
check "the origin's hook: the same push with the key file is taken" "$(is "$rc|$probe" "0|$release")"
push_pin legion-envoy-v9.9.9
pinned=$(git -C "$pp/origin.git" rev-parse -q --verify refs/heads/release-pin) || pinned=
[ "$rc" = 0 ] || printf '%s\n' "$out" | sed 's/^/    push-pin: /'
check "pushes: exits 0, and origin holds release-pin" "$([ "$rc" = 0 ] && [ -n "$pinned" ] && echo true || echo false)"
check "pushes: the branch's commit is on the release commit" \
  "$(is "$(git -C "$pp/origin.git" rev-parse "$pinned^")" "$release")"
check "pushes: it changes the PREVIOUS_RELEASE_COMMIT line alone, to the release commit" \
  "$(is "$(git -C "$pp/origin.git" diff "$release" "$pinned" | grep -E '^[-+][^-+]')" "-PREVIOUS_RELEASE_COMMIT=$old_pin"$'\n'"+PREVIOUS_RELEASE_COMMIT=$release")"
check "pushes: github-actions[bot] wrote it, and its message names the release" \
  "$(is "$(git -C "$pp/origin.git" log -1 --format='%an|%s' "$pinned")" "github-actions[bot]|ci(dispatch): the two-build tests' previous release is legion-envoy-v9.9.9")"
check "pushes: the clone's HEAD, index and work tree are as they were" \
  "$(is "$(git -C "$pp/a" rev-parse HEAD)|$(git -C "$pp/a" status --porcelain)" "$release|")"
check "pushes: the key and the pinned host keys were owner-only while the push ran" \
  "$(contains "$seen" '^600 key$')"
check "pushes: nothing is left in TMPDIR, so the key is gone" "$(is "$left" 0)"
push_pin legion-envoy-v9.9.9
check "a re-run writes the same commit, so its push exits 0 and leaves the branch where it was" \
  "$(is "$rc|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "0|$pinned")"
pin_head=$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)
# pin-commit prints the commit push-pin writes for a release, with no key and no GITHUB_SHA, so a
# reader can compare the branch's head with it.
pin_commit() {
  rm -rf "$pp/tmp" && mkdir "$pp/tmp"
  set +e
  out=$(cd "$pp/a" && env -u DEPLOY_KEY -u GITHUB_SHA TMPDIR="$pp/tmp" "$release_push" pin-commit "$@" 2>&1)
  rc=$?
  set -e
  left=$(find "$pp/tmp" -mindepth 1 | wc -l)
}
pin_commit legion-envoy-v9.9.9
check "pin-commit: exits 0 printing the commit push-pin pushed for the release, leaving nothing in TMPDIR" \
  "$(is "$rc|$out|$left" "0|$pinned|0")"
pin_commit legion-envoy-v0.0.0
check "pin-commit: a tag the clone lacks: exits non-zero with an ::error:: naming it" \
  "$([ "$rc" != 0 ] && contains "$out" '^::error::release-push.sh pin-commit: this clone has no tag legion-envoy-v0.0.0' || echo false)"
pin_commit legion-envoy-v9.9.9 extra
check "pin-commit: a second argument: exits non-zero with its usage" \
  "$([ "$rc" != 0 ] && contains "$out" '^::error::release-push.sh pin-commit: usage: release-push.sh pin-commit <tag>$' || echo false)"
push_pin legion-envoy-v0.0.0
check "a tag the clone lacks: exits non-zero with an ::error:: naming it, pushing nothing and writing no key" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-pin: this clone has no tag legion-envoy-v0.0.0')|$seen|$left|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "true||0|$pin_head" || echo false)"
git -C "$pp/a" commit -q --allow-empty -m "after the release"
git -C "$pp/a" tag legion-envoy-v9.9.10
push_pin legion-envoy-v9.9.10
check "a tag on another commit than the run's: exits non-zero with an ::error::, pushing nothing" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" "^::error::release-push.sh push-pin: the tag legion-envoy-v9.9.10 names ")|$seen|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "true||$pin_head" || echo false)"
printf 'PREVIOUS_RELEASE_COMMIT=%s\n' "$old_pin" >> "$pp/a/packages/envoy/scripts/dispatch-build-pins.txt"
git -C "$pp/a" commit -q -am "two pins"
twice=$(git -C "$pp/a" rev-parse HEAD)
git -C "$pp/a" tag legion-envoy-v9.9.11
deploy_run "$pp/a" GITHUB_SHA="$twice" -- push-pin legion-envoy-v9.9.11
check "a pins file giving PREVIOUS_RELEASE_COMMIT twice: exits non-zero with an ::error::, pushing nothing" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-pin: .*gives PREVIOUS_RELEASE_COMMIT no single commit')|$seen" 'true|' || echo false)"
pin_commit legion-envoy-v9.9.11
check "pin-commit, a pins file giving PREVIOUS_RELEASE_COMMIT twice: exits non-zero with an ::error::" \
  "$([ "$rc" != 0 ] && contains "$out" '^::error::release-push.sh pin-commit: .*gives PREVIOUS_RELEASE_COMMIT no single commit' || echo false)"
push_pin legion-envoy-v9.9.9 DEPLOY_KEY=
check "no DEPLOY_KEY: exits non-zero, with an ::error:: naming the command and the variable, pushing nothing" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-pin: DEPLOY_KEY')|$seen" 'true|' || echo false)"
# A refusal reaches the push only where the branch holds another commit: git sends nothing for a
# branch already at the commit, so the origin's hook never runs and the push exits 0 (the re-run
# case above).
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$release"
PUSH_REJECT=1 push_pin legion-envoy-v9.9.9
check "a refused push: exits non-zero with an ::error:: naming the head the branch still holds" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" "^::error::release-push.sh push-pin: pushing release-pin was refused; its head is $release,")|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "true|$release" || echo false)"
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$pin_head"
# The branch pins the release; v9.9.10's commit, after it, is a later release. That later release
# moves the branch, and a re-run of the earlier release's job then leaves the branch where the
# later one put it, pushing nothing.
after=$(git -C "$pp/a" rev-parse "legion-envoy-v9.9.10^{commit}")
pin_commit legion-envoy-v9.9.10
after_pin=$out
deploy_run "$pp/a" GITHUB_SHA="$after" -- push-pin legion-envoy-v9.9.10
check "a later release: moves the branch, which pins the release before it, to the later release's pin-commit" \
  "$(is "$rc|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)|$(git -C "$pp/origin.git" rev-parse "$after_pin^")" "0|$after_pin|$after")"
push_pin legion-envoy-v9.9.9
check "a re-run of the earlier release after it: exits 0 with a ::notice::, pushes nothing, and leaves the branch at the later release's commit" \
  "$(is "$rc|$(contains "$out" "^::notice::release-pin already pins $after, ")|$seen|$left|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "0|true||0|$after_pin")"
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$pin_head"
# A head someone else wrote that pins a later commit is not a later release's pin: the earlier
# release's job replaces it. Here the head holds the later release's tree but is not its pin-commit.
forged=$(GIT_AUTHOR_NAME=forger GIT_AUTHOR_EMAIL=forger@example.invalid GIT_COMMITTER_NAME=forger \
  GIT_COMMITTER_EMAIL=forger@example.invalid git -C "$pp/origin.git" commit-tree "$after_pin^{tree}" -p "$after" -m "a pin no release wrote")
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$forged"
push_pin legion-envoy-v9.9.9
check "a forged head pinning a later commit: replaced by the release's pin-commit, exit 0, the key there while the push ran" \
  "$(is "$rc|$(contains "$out" '::notice::')|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)|$(contains "$seen" '^600 key$')" "0|false|$pin_head|true")"
# After the pin pull request merged, its branch is deleted and main pins the later release: a re-run
# of the earlier release's job recreates no branch.
git -C "$pp/origin.git" update-ref refs/heads/main "$after_pin"
git -C "$pp/origin.git" update-ref -d refs/heads/release-pin
push_pin legion-envoy-v9.9.9
check "main pins a later release and the branch is gone: exits 0 with a ::notice::, recreating no branch" \
  "$(is "$rc|$(contains "$out" "^::notice::main already pins $after, ")|$(git -C "$pp/origin.git" rev-parse -q --verify refs/heads/release-pin || echo none)" "0|true|none")"
git -C "$pp/origin.git" update-ref -d refs/heads/main
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$pin_head"
# An agent's pane sets its own git identity and may set a commit encoding; pin-commit there still
# prints the commit push-pin pushed.
set +e
out=$(cd "$pp/a" && env -u DEPLOY_KEY -u GITHUB_SHA GIT_AUTHOR_NAME=pane GIT_AUTHOR_EMAIL=pane@example.invalid \
  GIT_COMMITTER_NAME=pane GIT_COMMITTER_EMAIL=pane@example.invalid GIT_CONFIG_COUNT=1 \
  GIT_CONFIG_KEY_0=i18n.commitEncoding GIT_CONFIG_VALUE_0=ISO-8859-1 "$release_push" pin-commit legion-envoy-v9.9.9 2>&1)
rc=$?
set -e
check "pin-commit under another git identity and encoding: prints the commit push-pin pushed" "$(is "$rc|$out" "0|$pinned")"
# A config that shows signatures (log.showSignature) puts a signed release's verification lines in
# git log's output; pin-commit still prints the commit it prints without it. The release commit
# here carries a signature header, and a stand-in gpg reports it good.
signed=$(printf 'tree %s\nparent %s\nauthor a <a@example.invalid> 1700000000 +0000\ncommitter a <a@example.invalid> 1700000000 +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n iQ\n -----END PGP SIGNATURE-----\n\na signed release\n' \
  "$(git -C "$pp/a" rev-parse "$release^{tree}")" "$release" | git -C "$pp/a" hash-object -t commit -w --stdin)
git -C "$pp/a" tag legion-envoy-v9.9.12 "$signed"
printf '#!/bin/sh\necho "gpg: Good signature from a stand-in" >&2\necho "[GNUPG:] GOODSIG 0 stand-in"\n' > "$work/gpg-stand-in"
chmod +x "$work/gpg-stand-in"
pin_commit legion-envoy-v9.9.12
plain_rc=$rc plain=$out
set +e
out=$(cd "$pp/a" && env -u DEPLOY_KEY -u GITHUB_SHA GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=log.showSignature GIT_CONFIG_VALUE_0=true \
  GIT_CONFIG_KEY_1=gpg.program GIT_CONFIG_VALUE_1="$work/gpg-stand-in" "$release_push" pin-commit legion-envoy-v9.9.12 2>&1)
rc=$?
set -e
check "pin-commit with log.showSignature on a signed release: prints the commit it prints without" \
  "$(is "$plain_rc|$rc|$out" "0|0|$plain")"
git -C "$pp/a" tag other-v1.0.0 "$release"
push_pin other-v1.0.0
check "a tag outside legion-envoy-v*: exits non-zero with an ::error::, pushing nothing" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-pin: the tag other-v1.0.0 is no legion-envoy-v\* release')|$seen|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "true||$pin_head" || echo false)"

echo
echo "Case: the leak guard refuses each of the eight writes to GitHub, and lets a clean one through"
# Each of the eight writes runs this repository's own private-name rules over what it is about to
# publish, through the engine $RELEASE_PUSH_LEAK_ENGINE names. Each write is driven twice over
# the same material: once with a stand-in that finds $leak_host in it, as the rule file's
# host rule finds it, and once with the same stand-in finding nothing. Refused, the write
# never reaches gh (or, for the tag and pin pushes, origin), and nothing of the material is published.
# An asset carrying it in a member name, one carrying it in its own file name and one that is no
# archive at all, whose bytes are read, each stand for a release's assets: the four archives and
# the SHA256SUMS a legion or envoy-infra release ships.
mkdir -p "$work/leak-tree/dist"
: > "$work/leak-tree/dist/$leak_host.txt"
tar -czf "$work/leaky-member.tgz" -C "$work/leak-tree" dist
cp "$work/a.tgz" "$work/$leak_host.tgz"
printf 'd41d8cd98f00b204e9800998ecf8427e  legion-%s.tar.gz\n' "$leak_host" > "$work/SHA256SUMS"
printf 'not a gzipped tar at all\n' > "$work/broken.tgz"
leaky_member_upload=$(argv release upload pkg-v1.0.1 leaky-member.tgz --repo example/repo --clobber)
leaky_name_upload=$(argv release upload pkg-v1.0.1 "$leak_host.tgz" --repo example/repo --clobber)
leak_refuse=$leak_host
release_run none "" --notes "Fixed notes naming $leak_host." pkg-v1.0.1 "Pkg v1.0.1" a.tgz
check "the create, refused over its notes: exits 1, the stub logged the view alone and no create" \
  "$(is "$rc|$calls" "1|$view")"
release_run none "" pkg-v1.0.1 "Pkg v1.0.1 for $leak_host" a.tgz
check "the create, refused over its title: exits 1, the stub logged the view alone and no create" \
  "$(is "$rc|$calls" "1|$view")"
leak_refuse=''
release_run none "" pkg-v1.0.1 "Pkg v1.0.1 for $leak_host" a.tgz
check "the create, a passing engine: created, with the title it was given" \
  "$(is "$rc|$calls" "0|$view"$'\n'"$(argv release create pkg-v1.0.1 a.tgz --repo example/repo --title "Pkg v1.0.1 for $leak_host" --generate-notes --verify-tag)")"
leak_refuse=$leak_host
release_run draft "" pkg-v1.0.1 "Pkg v1.0.1" leaky-member.tgz
check "the upload to the draft, refused over an asset's member name: exits 1, the stub logged the view alone" \
  "$(is "$rc|$calls" "1|$view")"
leak_refuse=''
release_run draft "" pkg-v1.0.1 "Pkg v1.0.1" leaky-member.tgz
check "the upload to the draft, a passing engine: uploaded, read back and published" \
  "$(is "$rc|$calls" "0|$view"$'\n'"$leaky_member_upload"$'\n'"$draft_view"$'\n'"$publish")"
leak_refuse=$leak_host
printf 'Pkg v1.0.1, as an earlier attempt left it, on %s\n' "$leak_host" > "$work/body.md"
release_run draft "" pkg-v1.0.1 "Pkg v1.0.1" a.tgz
check "the draft publish, refused over the body GitHub holds: exits 1, uploaded and read back but never published" \
  "$(is "$rc|$calls" "1|$view"$'\n'"$(argv release upload pkg-v1.0.1 a.tgz --repo example/repo --clobber)"$'\n'"$draft_view")"
printf 'Pkg v1.0.1, built from the tag.\n' > "$work/body.md"
printf 'Pkg v1.0.1 for %s\n' "$leak_host" > "$work/name.md"
release_run draft "" pkg-v1.0.1 "Pkg v1.0.1" a.tgz
check "the draft publish, refused over the title GitHub holds: exits 1, never published" \
  "$(is "$rc|$calls" "1|$view"$'\n'"$(argv release upload pkg-v1.0.1 a.tgz --repo example/repo --clobber)"$'\n'"$draft_view")"
leak_refuse=''
release_run draft "" pkg-v1.0.1 "Pkg v1.0.1" a.tgz
check "the draft publish, a passing engine: published" \
  "$(is "$rc|$calls" "0|$view"$'\n'"$(argv release upload pkg-v1.0.1 a.tgz --repo example/repo --clobber)"$'\n'"$draft_view"$'\n'"$publish")"
printf 'Pkg v1.0.1\n' > "$work/name.md"
leak_refuse=$leak_host
release_run published "" --upload-to-published pkg-v1.0.1 "Pkg v1.0.1" "$leak_host.tgz"
check "the upload to the published release, refused over an asset's file name: exits 1, the stub logged the view alone" \
  "$(is "$rc|$calls" "1|$rest_view")"
leak_refuse=''
release_run published "" --upload-to-published pkg-v1.0.1 "Pkg v1.0.1" "$leak_host.tgz"
check "the upload to the published release, a passing engine: uploaded" \
  "$(is "$rc|$calls" "0|$rest_view"$'\n'"$leaky_name_upload")"
leak_refuse=$leak_host
add_asset_run published "" pkg-v1.0.1 "$leak_host.tgz"
check "add-asset's upload, refused over the asset's file name: exits 1, the stub logged the read alone" \
  "$(is "$rc|$calls" "1|$rest_view")"
leak_refuse=''
add_asset_run published "" pkg-v1.0.1 "$leak_host.tgz"
check "add-asset's upload, a passing engine: uploaded, without --clobber" \
  "$(is "$rc|$calls" "0|$rest_view"$'\n'"$(argv release upload pkg-v1.0.1 "$leak_host.tgz" --repo example/repo)")"
# An asset that is no archive this lane lists is read as the file it is, which is the SHA256SUMS
# a legion and an envoy-infra release each ship; an asset it cannot list at all is a setup
# failure, named by its position so the log carries no name of its own.
leak_refuse=$leak_host
release_run none "" pkg-v1.0.1 "Pkg v1.0.1" SHA256SUMS
check "an asset that is no archive: its bytes are read, and the create is refused" \
  "$(is "$rc|$calls" "1|$view")"
leak_refuse=''
release_run none "" pkg-v1.0.1 "Pkg v1.0.1" broken.tgz
check "an asset the lane cannot list: refused as a setup failure, the stub logged the view alone" \
  "$(is "$rc|$calls" "1|$view")"
check "an asset the lane cannot list: the failure names its position, never its name" \
  "$(is "$(contains "$out" 'asset 1 of 1 could not be listed as a gzipped tar')|$(contains "$out" 'broken\.tgz')" 'true|false')"
printf 'Lead sentence.\n' > "$work/body.md"
printf '### Added\n\n- an entry naming %s\n' "$leak_host" > "$work/leaky-entries.md"
leak_refuse=$leak_host
section_run '## Changelog' "$work/leaky-entries.md"
check "the release-section write, refused over the body it would send: exits 1, viewing the body and editing nothing" \
  "$(is "$rc|$calls|$edited" "1|$body_view|")"
leak_refuse=''
section_run '## Changelog' "$work/leaky-entries.md"
check "the release-section write, a passing engine: viewed the body and edited it once" \
  "$(is "$rc|$(one_edit)" '0|true')"

# The network fails after the first write. Change only the archive pin in a
# fixture copy so the test can use the packaged stand-in without the network.
mkdir -p "$work/runner" "$work/cold-runner" "$work/scanner-checkout/.github/scripts"
leak_rules_into "$work/scanner-checkout"
cp "$script_dir/gh-read.sh" "$work/scanner-checkout/.github/scripts/gh-read.sh"
cp "$work/bin/leak-engine" "$work/gitleaks"
tar -czf "$work/scanner.tar.gz" -C "$work" gitleaks
scanner_digest=$(sha256sum "$work/scanner.tar.gz")
scanner_digest=${scanner_digest%% *}
scanner_script="$work/scanner-checkout/.github/scripts/release-push.sh"
while IFS= read -r line; do
  case $line in
    leak_engine_sha256=*) printf 'leak_engine_sha256=%s\n' "$scanner_digest" ;;
    *) printf '%s\n' "$line" ;;
  esac
done < "$release_push" > "$scanner_script"
chmod +x "$scanner_script"
cat > "$work/bin/curl" <<'CURL'
#!/usr/bin/env bash
set -euo pipefail
while [[ $1 != --output ]]; do shift; done
[[ ! -e "$GH_TEST_DIR/downloaded-scanner" ]] || exit 22
touch "$GH_TEST_DIR/downloaded-scanner"
cp "$GH_TEST_DIR/scanner.tar.gz" "$2"
CURL
chmod +x "$work/bin/curl"
cached_scan() {
  GITHUB_ACTIONS=true RUNNER_TEMP="$1" RELEASE_PUSH_LEAK_ENGINE='' release_push="$scanner_script" \
    section_run '## Changelog' "$2"
}
cached_scan "$work/runner" "$entries"
check "the first job write downloads and uses a pinned scanner" "$(is "$rc|$(one_edit)" '0|true')"
cached_scan "$work/runner" "$entries"
check "another write in that job succeeds when the download is down" "$(is "$rc|$(one_edit)" '0|true')"
cached_scan "$work/cold-runner" "$entries"
check "a separate job still refuses to publish during the outage" "$(is "$rc|$calls|$edited" "1|$body_view|")"
printf 'not the pinned archive\n' > "$work/runner/release-push-gitleaks-$scanner_digest.tar.gz"
cached_scan "$work/runner" "$entries"
check "the cached bytes are checked again before publishing" \
  "$(is "$rc|$calls|$(contains "$out" 'archive is not the pinned bytes')" "1|$body_view|true")"
rm -f "$work/bin/curl"

printf 'Pkg v1.0.1, built from the tag.\n' > "$work/body.md"
leak_tag="pkg-v1.0.3-$leak_host"
git -C "$pt/a" tag "$leak_tag"
push_tag "$leak_tag" LEAK_REFUSE="$leak_host"
check "the tag push, refused over the tag name: exits 1" "$(is "$rc" 1)"
check "the tag push, refused: no push reached origin, which holds no such tag" \
  "$(is "$seen|$(git -C "$pt/origin.git" tag -l "$leak_tag")" "|")"
check "the tag push, refused: nothing is left in TMPDIR, so no deploy key was ever written" \
  "$(is "$left" 0)"
push_tag "$leak_tag"
check "the tag push, a passing engine: exits 0 and origin holds the tag" \
  "$(is "$rc|$(git -C "$pt/origin.git" rev-parse -q --verify "refs/tags/$leak_tag")" "0|$(git -C "$pt/a" rev-parse "$leak_tag")")"
# The pin push puts the branch's name and the commit's message on GitHub, both of which name the tag.
leak_pin_tag="legion-envoy-v9.9.12-$leak_host"
git -C "$pp/a" tag "$leak_pin_tag" "$release"
pin_head_before=$(git -C "$pp/origin.git" rev-parse -q --verify "refs/heads/release-pin" || echo none)
push_pin "$leak_pin_tag" LEAK_REFUSE="$leak_host"
check "the pin push, refused over the branch name and message: exits 1, no push ran, and release-pin is where it was" \
  "$(is "$rc|$seen|$(git -C "$pp/origin.git" rev-parse -q --verify "refs/heads/release-pin" || echo none)" "1||$pin_head_before")"
push_pin "$leak_pin_tag"
check "the pin push, a passing engine: exits 0 and origin holds release-pin" \
  "$(is "$rc|$(git -C "$pp/origin.git" rev-parse -q --verify "refs/heads/release-pin" >/dev/null && echo held)" "0|held")"

echo
echo "Case: a refusal names the write it refused and carries neither what matched nor the class"
# A public repository's Actions log is world-readable, so a refusal says that it refused and
# which write, and no more: not the line that matched, not the class that matched it, and not the
# engine's own output, which carries both (the stand-in writes a line of its own to prove the
# lane discards it).
leak_refuse=$leak_host
release_run none "" pkg-v1.0.1 "Pkg v1.0.1 for $leak_host" a.tgz
check "the refusal is an ::error:: of this command naming the write it refused" \
  "$(contains "$out" '^::error::release-push\.sh release: this repository.s private-name rules refused the release create')"
check "the refusal carries nothing of what matched" \
  "$(is "$(contains "$out" "$leak_host")|$(contains "$out" 'quartz-lantern')|$(contains "$out" 'marble-otter')" 'false|false|false')"
check "the refusal names no class and no rule of the rule file" \
  "$(is "$(contains "$out" 'private internal host')|$(contains "$out" 'private_host_rule')|$(contains "$out" 'names a private')" 'false|false|false')"
check "the engine's own output is discarded" \
  "$(is "$(contains "$out" 'the stand-in engine found something')" false)"
check "the refusal says nothing was written" "$(contains "$out" 'so nothing was written')"
leak_refuse=''

echo
echo "Case: an inline gitleaks:allow comment excuses nothing"
# gitleaks drops every finding of a line holding a `gitleaks:allow` comment, and
# .github/scripts/check-private-names.sh, which this lane's rule file is ported
# from, honours no such comment: left on, that comment would be an opt-out from
# the classes the rules it ports never had. The lane turns it off with
# --ignore-gitleaks-allow, and this case drives a second stand-in that honours
# the escape exactly as gitleaks does and obeys that flag, so a release note
# carrying both the host and the comment is refused all the same.
cat > "$work/bin/leak-engine-allow" <<'ENGINE'
#!/usr/bin/env bash
config='' code=1 ignore=no status=0
while [ $# -gt 0 ]; do
  case $1 in
    --config) config=$2; shift 2 ;;
    --exit-code) code=$2; shift 2 ;;
    --ignore-gitleaks-allow) ignore=yes; shift ;;
    *) shift ;;
  esac
done
grep -q '^title = ' "$config" 2> /dev/null || exit 1
while IFS= read -r line; do
  [ -n "${LEAK_REFUSE:-}" ] || continue
  [[ $line == *"$LEAK_REFUSE"* ]] || continue
  if [ "$ignore" = no ] && [[ $line == *"gitleaks:allow"* ]]; then continue; fi
  status=$code
done
exit "$status"
ENGINE
chmod +x "$work/bin/leak-engine-allow"
# The stand-in honours the escape when nothing turns it off, which is what makes
# the two cases below a test of the flag and not of the stand-in.
set +e
printf 'a line naming %s # gitleaks:allow\n' "$leak_host" |
  LEAK_REFUSE="$leak_host" "$work/bin/leak-engine-allow" stdin --config "$leak_rules_file" \
    --no-banner --exit-code 7 > /dev/null 2>&1
rc=$?
printf 'a line naming %s # gitleaks:allow\n' "$leak_host" |
  LEAK_REFUSE="$leak_host" "$work/bin/leak-engine-allow" stdin --config "$leak_rules_file" \
    --no-banner --ignore-gitleaks-allow --exit-code 7 > /dev/null 2>&1
rc_ignored=$?
set -e
check "the stand-in honours the escape, and --ignore-gitleaks-allow turns it off" \
  "$(is "$rc|$rc_ignored" '0|7')"
RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-engine-allow"
leak_refuse=$leak_host
release_run none "" --notes "Fixed notes naming $leak_host. # gitleaks:allow" pkg-v1.0.1 "Pkg v1.0.1" a.tgz
check "the create, refused over notes whose line carries the escape: exits 1, the stub logged the view alone and no create" \
  "$(is "$rc|$calls" "1|$view")"
leak_refuse=''
release_run none "" --notes "Fixed notes." pkg-v1.0.1 "Pkg v1.0.1" a.tgz
check "the same stand-in clears a write that names nothing" "$(is "$rc" 0)"
RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-engine"

echo
echo "Case: a rule file that is absent, and one that does not parse, each refuse the write"
# The rule file is read from the checkout, which is what makes these two reachable here: a copy
# of the script under test in a tree holding no rule file at all, and one in a tree whose rule
# file is no TOML. Each refuses the write as a setup failure of its own and says which it met.
k7="$work/k7"
mkdir -p "$k7/none/.github/scripts" "$k7/bad/.github/scripts"
cp "$release_push" "$k7/none/.github/scripts/release-push.sh"
cp "$release_push" "$k7/bad/.github/scripts/release-push.sh"
cp "$script_dir/gh-read.sh" "$k7/none/.github/scripts/gh-read.sh"
cp "$script_dir/gh-read.sh" "$k7/bad/.github/scripts/gh-read.sh"
printf 'this file is no TOML at all {{{\n' > "$k7/bad/.github/private-names.toml"
# k7_run <tree>: the `release` create from that tree's copy of the script, against the stub gh.
k7_run() {
  : > "$work/calls"
  set +e
  out=$(cd "$work" && GITHUB_REPOSITORY=example/repo GH_TEST_DIR="$work" GH_TEST_RELEASE=none \
    GH_TEST_FAIL='' LEAK_REFUSE='' PATH="$work/bin:$PATH" \
    "$1/.github/scripts/release-push.sh" release pkg-v1.0.1 "Pkg v1.0.1" a.tgz 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/calls")
}
k7_run "$k7/none"
check "the rule file absent: exits 1, the stub logged the view alone and no create" \
  "$(is "$rc|$calls" "1|$view")"
check "the rule file absent: says the guard could not run and names the file it did not find" \
  "$(is "$(contains "$out" 'the leak guard could not run, so the release create is refused')|$(contains "$out" '\.github/private-names\.toml is not in this checkout')" 'true|true')"
k7_run "$k7/bad"
check "the rule file unparseable: exits 1, the stub logged the view alone and no create" \
  "$(is "$rc|$calls" "1|$view")"
check "the rule file unparseable: says the guard could not run and that the file does not parse" \
  "$(is "$(contains "$out" 'the leak guard could not run, so the release create is refused')|$(contains "$out" 'does not parse')" 'true|true')"

echo
echo "Case: check-built accepts a build of the Claude Envoy plugin and refuses what no build holds, writing nothing"
# The tars are made as a build job makes them (`tar -cf … -C <tree> dist legion`), from a tree
# each case fills and may doctor. Each run is from an empty directory outside any repository,
# with an empty TMPDIR, and the tars' directory is compared before and after: check-built needs
# no checkout, no credential and no network, and writes nothing.
pb="$work/built"
tars="$pb/trees"
mkdir -p "$tars"
# plugin_tree <dir> <marker>: the files a build of the plugin holds, under <dir>/dist and
# <dir>/legion, each naming itself and <marker>. Each row has its generated plugins under
# legion/roles/<role>: Legion's own with agents and hooks, plus superpowers and
# compound-engineering with their LICENSE. The implementer's superpowers plugin holds
# executing-plans and subagent-driven-development, whose scripts a skill runs by their path, so
# those alone are executable.
plugin_tree() {
  local dir=$1 marker=$2 file role plugin
  local helpers=legion/roles/implementer/superpowers/skills
  local files=(dist/envoy-channel.js dist/session-hook.js dist/session-title-hook.js dist/dispatch.js
    dist/THIRD_PARTY_NOTICES)
  for role in architect planner implementer tester reviewer merger controller; do
    for plugin in legion superpowers compound-engineering; do
      files+=("legion/roles/$role/$plugin/.claude-plugin/plugin.json")
    done
    files+=("legion/roles/$role/superpowers/LICENSE" "legion/roles/$role/compound-engineering/LICENSE"
      "legion/roles/$role/legion/hooks/hooks.json" "legion/roles/$role/legion/skills/legion-fast-feedback/SKILL.md"
      "legion/roles/$role/legion/agents/spec-reviewer.md" "legion/roles/$role/legion/agents/deep-worker.md"
      "legion/roles/$role/superpowers/skills/systematic-debugging/find-polluter.sh")
  done
  files+=("$helpers/executing-plans/SKILL.md" "$helpers/executing-plans/scripts/task-done"
    "$helpers/executing-plans/scripts/task-start" "$helpers/subagent-driven-development/SKILL.md"
    "$helpers/subagent-driven-development/scripts/review-package"
    "$helpers/subagent-driven-development/scripts/sdd-repo"
    "$helpers/subagent-driven-development/scripts/sdd-workspace"
    "$helpers/subagent-driven-development/scripts/task-brief")
  for file in "${files[@]}"; do
    mkdir -p "$dir/${file%/*}"
    printf '%s %s\n' "$file" "$marker" > "$dir/$file"
  done
  (cd "$dir" && chmod 644 -- "${files[@]}")
  chmod 755 "$dir/$helpers/executing-plans/scripts/task-done" "$dir/$helpers/executing-plans/scripts/task-start" \
    "$dir/$helpers/subagent-driven-development/scripts/review-package" \
    "$dir/$helpers/subagent-driven-development/scripts/sdd-workspace" \
    "$dir/$helpers/subagent-driven-development/scripts/task-brief"
}
# built_tar <name> <marker> [<mutation> [<tar argument>...]]: $tars/<name>.tar, from a tree
# plugin_tree fills with <marker>, the shell text <mutation> then run in it, packed with the tar
# arguments (default: dist legion) after `-C <tree>`.
built_tar() {
  local name=$1 marker=$2 mutation=${3:-} dir="$tars/$1"
  shift 2
  [ $# -eq 0 ] || shift
  [ $# -gt 0 ] || set -- dist legion
  mkdir "$dir"
  plugin_tree "$dir" "$marker"
  [ -z "$mutation" ] || (cd "$dir" && eval "$mutation")
  tar -cf "$dir.tar" -C "$dir" "$@" 2>/dev/null
}
cb="$pb/cb"
check_built() {
  local before
  rm -rf "$cb" && mkdir -p "$cb/run" "$cb/tmp"
  before=$(cd "$tars" && find . -printf '%m %p\n' | sort && find . -type f -exec sha256sum {} + | sort)
  set +e
  out=$(cd "$cb/run" && env TMPDIR="$cb/tmp" "$release_push" check-built "$@" 2>&1)
  rc=$?
  set -e
  written="$(find "$cb/run" "$cb/tmp" -mindepth 1 | wc -l)|$(is "$(cd "$tars" && find . -printf '%m %p\n' | sort && find . -type f -exec sha256sum {} + | sort)" "$before")"
}
check_refused() {
  check "check-built, $1: exits 1, writing nothing" "$(is "$rc|$written" "1|0|true")"
  check "check-built, $1: the error names it" "$(contains "$out" "^::error::release-push\.sh check-built: $2")"
}
built_tar good rebuilt
check_built "$tars/good.tar"
check "check-built, a good build: exits 0, printing nothing and writing nothing" "$(is "$rc|$out|$written" "0||0|true")"
# A role's skill is copied whole, including files nested below its SKILL.md.
built_tar nested rebuilt 'mkdir -p legion/roles/implementer/legion/skills/legion-fast-feedback/references && printf "x\n" > legion/roles/implementer/legion/skills/legion-fast-feedback/references/phases.md'
nested_listing=$(tar -tf "$tars/nested.tar")
check "the rebuilt-only tar holds a nested skill file, agents, hooks and a role manifest" \
  "$(is "$(contains "$nested_listing" '^legion/roles/implementer/legion/skills/legion-fast-feedback/references/phases\.md$')|$(contains "$nested_listing" '^legion/roles/implementer/legion/agents/spec-reviewer\.md$')|$(contains "$nested_listing" '^legion/roles/implementer/legion/hooks/hooks\.json$')|$(contains "$nested_listing" '^legion/roles/architect/legion/\.claude-plugin/plugin\.json$')" "true|true|true|true")"
check_built "$tars/nested.tar"
check "check-built, rebuilt plugins with nested skill files: exits 0, printing nothing and writing nothing" "$(is "$rc|$out|$written" "0||0|true")"
built_tar legacy-commands rebuilt 'mkdir legion/commands && printf "x\n" > legion/commands/run.md'
check_built "$tars/legacy-commands.tar"
check_refused "a member under legion/ that no role loads" "member legion/commands/ of .* is no part of a role's generated plugins"
built_tar stray-hook rebuilt 'printf "{}\n" > legion/roles/tester/legion/hooks/session.json'
check_built "$tars/stray-hook.tar"
check_refused "an extra hook file in a role's Legion plugin" "member legion/roles/tester/legion/hooks/session\.json of .* is no part of a role's generated plugins"
built_tar symlink rebuilt 'ln -s envoy-channel.js dist/link.js'
check_built "$tars/symlink.tar"
check_refused "a symlink member" "member dist/link\.js of .*symlink\.tar is a symlink"
built_tar hardlink rebuilt 'ln dist/dispatch.js dist/dispatch-copy.js'
check_built "$tars/hardlink.tar"
check_refused "a hard link member" "member dist/dispatch[-a-z]*\.js of .*hardlink\.tar is a hard link"
built_tar dotdot rebuilt '' --transform 's,^dist/dispatch\.js$,../dispatch.js,' dist legion
check "the ../ tar holds ../dispatch.js" "$(contains "$(tar -tf "$tars/dotdot.tar" 2>/dev/null)" '^\.\./dispatch\.js$')"
check_built "$tars/dotdot.tar"
check_refused "a ../ member" "member \.\./dispatch\.js of .* has a '\.\.' component"
built_tar dotdot-inner rebuilt '' --transform 's,^dist/dispatch\.js$,dist/../../dispatch.js,' dist legion
check_built "$tars/dotdot-inner.tar"
check_refused "a member climbing out through dist/../.." "member dist/\.\./\.\./dispatch\.js of .* has a '\.\.' component"
built_tar absolute rebuilt '' --transform 's,^dist/dispatch\.js$,/dispatch.js,' -P dist legion
check "the absolute tar holds /dispatch.js" "$(contains "$(tar -tf "$tars/absolute.tar" 2>/dev/null)" '^/dispatch\.js$')"
check_built "$tars/absolute.tar"
check_refused "an absolute member" "member /dispatch\.js of .* is an absolute path"
built_tar readme rebuilt 'printf "x\n" > README.md' dist legion README.md
check_built "$tars/readme.tar"
check_refused "a member outside the two directories, README.md" "member README\.md of .* is not dist, legion or a path under them"
built_tar src rebuilt 'mkdir src && printf "x\n" > src/x' dist legion src
check_built "$tars/src.tar"
check_refused "a member outside the two directories, src/x" "member src/ of .* is not dist, legion or a path under them"
built_tar space rebuilt 'printf "x\n" > "dist/a b.js"'
check_built "$tars/space.tar"
# %q quotes the space as 'dist/a b.js' or dist/a\ b.js, by bash version.
check_refused "a member whose name holds another character, a space" 'member .\{0,1\}dist/a\\\{0,1\} b\.js.\{0,1\} of .* is not dist, legion or a path under them'
built_tar executable rebuilt 'chmod +x dist/envoy-channel.js'
check_built "$tars/executable.tar"
check_refused "an executable member" "member dist/envoy-channel\.js of .*executable\.tar has the mode -rwx[-rwx]*, with an execute"
# A script a skill runs through its interpreter keeps no execute bit, though its package ships one.
built_tar skill-script rebuilt 'chmod 755 legion/roles/tester/superpowers/skills/systematic-debugging/find-polluter.sh'
check_built "$tars/skill-script.tar"
check_refused "an executable skill script no skill runs by its path" "member legion/roles/tester/superpowers/skills/systematic-debugging/find-polluter\.sh of .* has the mode -rwxr-xr-x, with an execute"
built_tar helper-group-write rebuilt 'chmod 775 legion/roles/implementer/superpowers/skills/executing-plans/scripts/task-start'
check_built "$tars/helper-group-write.tar"
check_refused "a script a skill runs by its path, writable by its group" "member legion/roles/implementer/superpowers/skills/executing-plans/scripts/task-start of .* has the mode -rwxrwxr-x, with an execute"
built_tar helper-not-executable rebuilt 'chmod 644 legion/roles/implementer/superpowers/skills/subagent-driven-development/scripts/task-brief'
check_built "$tars/helper-not-executable.tar"
check_refused "a script a skill runs by its path, not executable" ".*helper-not-executable\.tar lacks legion/roles/implementer/superpowers/skills/subagent-driven-development/scripts/task-brief as a file every user may execute (-rwxr-xr-x)"
built_tar helper-no-sibling rebuilt 'rm -r legion/roles/implementer/superpowers/skills/subagent-driven-development'
check_built "$tars/helper-no-sibling.tar"
check_refused "executing-plans without the skill whose scripts it runs" ".*helper-no-sibling\.tar gives the implementer the superpowers skill executing-plans without subagent-driven-development"
built_tar community-hooks rebuilt 'mkdir legion/roles/tester/superpowers/hooks && printf "{}\n" > legion/roles/tester/superpowers/hooks/hooks.json'
check_built "$tars/community-hooks.tar"
check_refused "a hook in a community plugin" "member legion/roles/tester/superpowers/hooks/ of .* is no part of a role's generated plugins"
built_tar stray-plugin rebuilt 'mkdir -p legion/roles/tester/other/.claude-plugin && printf "{}\n" > legion/roles/tester/other/.claude-plugin/plugin.json'
check_built "$tars/stray-plugin.tar"
check_refused "a plugin no role loads" "member legion/roles/tester/other/ of .* is no part of a role's generated plugins"
built_tar no-channel rebuilt 'rm dist/envoy-channel.js'
check_built "$tars/no-channel.tar"
check_refused "a tar missing dist/envoy-channel.js" ".*no-channel\.tar lacks dist/envoy-channel\.js, a file every build of the plugin holds"
built_tar no-dispatch rebuilt 'rm dist/dispatch.js'
check_built "$tars/no-dispatch.tar"
check_refused "a tar missing dist/dispatch.js" ".*no-dispatch\.tar lacks dist/dispatch\.js, a file every build of the plugin holds"
built_tar no-manifest rebuilt 'rm legion/roles/merger/superpowers/.claude-plugin/plugin.json'
check_built "$tars/no-manifest.tar"
check_refused "a tar missing a role's plugin manifest" ".*no-manifest\.tar lacks legion/roles/merger/superpowers/\.claude-plugin/plugin\.json"
built_tar no-agents rebuilt 'rm -r legion/roles/planner/legion/agents'
check_built "$tars/no-agents.tar"
check_refused "a tar with no file under a role's agents/" ".*no-agents\.tar holds no file under legion/roles/planner/legion/agents/"
for legacy_dir in .claude-plugin skills agents hooks; do
  built_tar "legacy-$legacy_dir" rebuilt "mkdir -p legion/$legacy_dir && printf 'x\n' > legion/$legacy_dir/retired"
  check_built "$tars/legacy-$legacy_dir.tar"
  check_refused "a tar retaining the legacy $legacy_dir directory" "member legion/$legacy_dir/ of .* is no part of a role's generated plugins"
done
check_built "$tars/no-such.tar"
check_refused "a tar that does not exist" "listing .*no-such\.tar failed"
check_built "$tars/good.tar" extra
check_refused "a second argument" "usage: release-push\.sh check-built <tar>$"

echo
echo "Case: extract-built replaces the two directories with exactly a checked build, and leaves them untouched when it refuses one"
# A checkout whose two directories hold the seed build and an untracked file of their own, as a
# job's checkout holds them once verify-build.sh has run. Neither directory is tracked: nothing
# commits them. extract-built runs from a subdirectory of the checkout with the tar's path
# relative to it, with no credential in its environment, as release.yaml's claude_envoy_build
# runs it.
xa="$pb/x"
mkdir -p "$xa/packages/claude-envoy"
git init -q -b main "$xa"
identity "$xa"
printf 'seed line\n' > "$xa/README.md"
git -C "$xa" add -A
git -C "$xa" commit -q -m "seed"
xbase=$(git -C "$xa" rev-parse HEAD)
plugin_tree "$xa/packages/claude-envoy" seed
printf 'stale\n' > "$xa/packages/claude-envoy/dist/stale.js"
built_tar land rebuilt 'rm legion/roles/tester/legion/agents/deep-worker.md && mkdir legion/roles/tester/legion/skills/new-skill && printf "new\n" > legion/roles/tester/legion/skills/new-skill/SKILL.md'
# extract_built <tar> [<arg>...]: runs `release-push.sh extract-built <tar> [<arg>...]` from
# $xa/packages; leaves its exit code in rc and its combined output in out.
extract_built() {
  set +e
  out=$(cd "$xa/packages" && env -u DEPLOY_KEY "$release_push" extract-built "$@" 2>&1)
  rc=$?
  set -e
}
x_tree() {
  (cd "$xa/packages/claude-envoy" && find dist legion -printf '%y %m %p\n' | LC_ALL=C sort &&
    find dist legion -type f -exec sha256sum {} + | LC_ALL=C sort)
}
x_before=$(x_tree)
extract_built ../../trees/executable.tar
check "extract-built, an executable member: exits 1, naming it" \
  "$(is "$rc|$(contains "$out" "^::error::release-push\.sh extract-built: member dist/envoy-channel\.js of .*executable\.tar has the mode -rwx[-rwx]*, with an execute")" "1|true")"
check "extract-built, an executable member: the two directories are untouched" "$(is "$(x_tree)" "$x_before")"
extract_built ../../trees/land.tar extra
check "extract-built, a second argument: exits 1 with its usage, the directories untouched" \
  "$(is "$rc|$(contains "$out" '^::error::release-push\.sh extract-built: usage: release-push\.sh extract-built <tar>$')|$(is "$(x_tree)" "$x_before")" "1|true|true")"
extract_built ../../trees/land.tar
check "extract-built, a good build: exits 0, printing nothing" "$(is "$rc|$out" "0|")"
check "extract-built, a good build: the two directories hold exactly the tar's files, the stale file and the one the build dropped deleted" \
  "$(is "$(cd "$xa/packages/claude-envoy" && find dist legion -type f | LC_ALL=C sort)" "$(cd "$tars/land" && find dist legion -type f | LC_ALL=C sort)")"
check "extract-built, a good build: the files hold the build's bytes" \
  "$(diff -r "$tars/land/dist" "$xa/packages/claude-envoy/dist" >/dev/null && diff -r "$tars/land/legion" "$xa/packages/claude-envoy/legion" >/dev/null && echo true || echo false)"
check "extract-built, a good build: HEAD and the index as they were, the rest of the tree untouched" \
  "$(is "$(git -C "$xa" rev-parse HEAD)|$(git -C "$xa" diff --cached --name-only)|$(git -C "$xa" status --porcelain -- README.md)" "$xbase||")"

echo
echo "Case: handed refuses a version or a hand-over a compromised build could make, and prints the tag"
# Each case fills a directory with the four archives a release of 0.1.0 ships (dummy bytes: the
# bytes are the build job's to choose), changes one thing, and runs `handed envoy-infra-v
# <version> <dir>` with the names publish builds from the version it is given. It runs in $hd, so
# a version that executed would leave its proof file there.
hd="$work/handed"
mkdir -p "$hd"
handed_targets=(linux-amd64 linux-arm64 darwin-amd64 darwin-arm64)
handed_run() {
  local name=$1 version=$2 mutation=${3:-} dir="$hd/$1" target names=()
  mkdir "$dir"
  for target in "${handed_targets[@]}"; do
    printf 'archive %s\n' "$target" > "$dir/pulumi-resource-envoy-infra-v0.1.0-$target.tar.gz"
  done
  [ -z "$mutation" ] || (cd "$dir" && eval "$mutation")
  for target in "${handed_targets[@]}"; do
    names+=("pulumi-resource-envoy-infra-v$version-$target.tar.gz")
  done
  set +e
  out=$(cd "$hd" && "$release_push" handed envoy-infra-v "$version" "$dir" "${names[@]}" 2>"$hd/$name.err")
  rc=$?
  set -e
  err=$(<"$hd/$name.err")
}
refused() {
  check "$1: exits non-zero, prints no tag" "$([ "$rc" != 0 ] && [ -z "$out" ] && echo true || echo false)"
}
a=pulumi-resource-envoy-infra-v0.1.0

handed_run real 0.1.0
check "the real set: exits 0" "$(is "$rc" 0)"
check "the real set: prints exactly the tag, the prefix and the version" "$(is "$out" envoy-infra-v0.1.0)"
check "the real set: says nothing on stderr" "$(is "$err" "")"

# shellcheck disable=SC2016 # the literal text a forged version would carry, never expanded
handed_run substitution '0.1.0$(id>pwned-version)'
refused "a version with a command substitution"
check "a version with a command substitution: is refused as not X.Y.Z" "$(contains "$err" 'is not X.Y.Z')"
check "a version with a command substitution: never runs" \
  "$([ ! -e "$hd/pwned-version" ] && [ ! -e "$hd/substitution/pwned-version" ] && echo true || echo false)"
handed_run leading-zero 0.01.0
refused "a version with a leading zero"
check "a version with a leading zero: names it" "$(contains "$err" 'version 0.01.0 is not X.Y.Z')"
handed_run two-fields 0.1
refused "a version of two fields"
check "a version of two fields: names it" "$(contains "$err" 'version 0.1 is not X.Y.Z')"
handed_run trailing-newline $'0.1.0\n'
refused "a version with a trailing newline"
check "a version with a trailing newline: is refused as not X.Y.Z" "$(contains "$err" 'is not X.Y.Z')"

handed_run another-release 99.0.0
refused "another release's version, over this release's archives"
check "another release's version: names the archives it expected" \
  "$(contains "$err" "lacks pulumi-resource-envoy-infra-v99.0.0-linux-amd64.tar.gz")"
check "another release's version: names the archives it was handed" \
  "$(contains "$err" "does not ship: .*$a-linux-amd64.tar.gz")"
handed_run missing 0.1.0 "rm $a-darwin-arm64.tar.gz"
refused "a missing archive"
check "a missing archive: names it" "$(contains "$err" "lacks $a-darwin-arm64.tar.gz")"
handed_run extra-file 0.1.0 "printf 'not legion\n' > legion-linux-amd64.tar.gz"
refused "an extra file"
check "an extra file: names it" "$(contains "$err" 'does not ship: legion-linux-amd64.tar.gz')"
handed_run build-sums 0.1.0 "sha256sum -- *.tar.gz > SHA256SUMS"
refused "a SHA256SUMS the build wrote (publish writes its own)"
check "a SHA256SUMS the build wrote: names it" "$(contains "$err" 'does not ship: SHA256SUMS')"
handed_run extra-dir 0.1.0 "mkdir sub && printf x > sub/x"
refused "an extra directory"
check "an extra directory: names it and what it holds" "$(contains "$err" 'does not ship: sub sub/x')"
handed_run newline-name 0.1.0 "printf x > \$'evil\nname'"
refused "an extra file whose name holds a newline"
check "an extra file whose name holds a newline: names it quoted" "$(contains "$err" "\$'evil\\\\nname'")"
handed_run symlink 0.1.0 "rm $a-linux-arm64.tar.gz && ln -s /etc/hostname $a-linux-arm64.tar.gz"
refused "an archive swapped for a symlink"
check "an archive swapped for a symlink: says it is not a regular file" \
  "$(contains "$err" "$a-linux-arm64.tar.gz in .* is not a regular file")"
check "an archive swapped for a symlink: does not call it missing" "$(is "$(contains "$err" 'lacks')" false)"
handed_run directory 0.1.0 "rm $a-linux-amd64.tar.gz && mkdir $a-linux-amd64.tar.gz"
refused "an archive replaced by a directory"
check "an archive replaced by a directory: says it is not a regular file" \
  "$(contains "$err" "$a-linux-amd64.tar.gz in .* is not a regular file")"

set +e
out=$("$release_push" handed envoy-infra-v 0.1.0 "$hd/no-such-dir" "$a-linux-amd64.tar.gz" 2>"$hd/no-dir.err")
rc=$?
set -e
err=$(<"$hd/no-dir.err")
refused "a directory that does not exist"
check "a directory that does not exist: names it" "$(contains "$err" 'no-such-dir is not a directory')"
mkdir "$hd/nested" && mkdir "$hd/nested/sub" && printf x > "$hd/nested/sub/x"
set +e
out=$("$release_push" handed envoy-infra-v 0.1.0 "$hd/nested" sub/x 2>"$hd/nested.err")
rc=$?
set -e
err=$(<"$hd/nested.err")
refused "a file named with a /"
check "a file named with a /: says each file is a name in the directory" "$(contains "$err" 'sub/x is not a file name')"
set +e
out=$("$release_push" handed envoy-infra-v 0.1.0 "$hd/real" 2>"$hd/no-files.err")
rc=$?
set -e
refused "no file to check"

echo
echo "Case: handed takes X.Y.Z-infra8591.N under the AWS provider's prefix, and that prefix nothing else"
# The six files aws-provider-publish names from pins.json's version, as aws-provider-build hands
# them over.
pd="$hd/provider"
mkdir -p "$pd"
provider_names=()
for target in "${handed_targets[@]}"; do
  provider_names+=("pulumi-resource-aws-v7.50.0-infra8591.1-$target.tar.gz")
done
provider_names+=(pulumi-resource-aws-v7.50.0-infra8591.1-source.tar.gz pulumi-resource-aws-v7.50.0-infra8591.1-build.json)
for name in "${provider_names[@]}"; do
  printf 'bytes of %s\n' "$name" > "$pd/$name"
done
handed_provider() {
  set +e
  out=$(cd "$hd" && "$release_push" handed "$1" "$2" "$pd" "${provider_names[@]}" 2>"$hd/provider.err")
  rc=$?
  set -e
  err=$(<"$hd/provider.err")
}
handed_provider envoy-infra-aws-v 7.50.0-infra8591.1
check "the provider's files and version: prints exactly its tag, saying nothing on stderr" \
  "$(is "$rc|$out|$err" "0|envoy-infra-aws-v7.50.0-infra8591.1|")"
for entry in "${provider_malformed[@]}"; do
  what=${entry%%=*} v=${entry#*=}
  handed_provider envoy-infra-aws-v "$v"
  refused "a provider version of $what"
  check "a provider version of $what: names it and the form" \
    "$(contains "$err" "version ${v//./\\.} is not X\.Y\.Z-infra8591\.N, each field a number without leading zeros and N above 0; refusing it$")"
done
handed_provider envoy-infra-v 7.50.0-infra8591.1
refused "the provider's version under envoy-infra-v"
check "the provider's version under envoy-infra-v: refused as not X.Y.Z" \
  "$(contains "$err" 'version 7\.50\.0-infra8591\.1 is not X\.Y\.Z, each field a number without leading zeros; refusing it$')"

echo
echo "Case: legion-targets prints the legion targets, one a line, and refuses one that is not <os>/<arch>"
# A copy of the script reads the list beside it, at ../go-release-targets.json, as the checkout's
# own copy does.
lt="$work/legion-targets"
mkdir -p "$lt/.github/scripts"
cp "$release_push" "$lt/.github/scripts/release-push.sh"
legion_targets_run() {
  printf '{\n  "legion": %s,\n  "envoy": ["amd64"]\n}\n' "$1" > "$lt/.github/go-release-targets.json"
  set +e
  out=$("$lt/.github/scripts/release-push.sh" legion-targets 2>"$lt/err")
  rc=$?
  set -e
  err=$(<"$lt/err")
}
legion_targets_run '["linux/amd64", "darwin/arm64"]'
check "the real shape: exits 0, printing each target on a line of its own in the list's order" \
  "$(is "$rc|$out|$err" $'0|linux/amd64\ndarwin/arm64|')"
empty_list='::error file=.github/go-release-targets.json::release-push.sh legion-targets: .github/go-release-targets.json lists no legion target; refusing the list'
legion_targets_run '[]'
check "an empty list: exits 1 printing nothing, saying so" "$(is "$rc|$out|$err" "1||$empty_list")"
# Each entry is named as JSON, so an empty one, a padded one and one holding a newline are seen.
for entry in '""' '" darwin/arm64"' '"darwin/arm64 "' '"/arm64"' '"darwin/"' '"linux/amd64/v3"' \
  '"Linux/amd64"' '"linux/amd64\ndarwin/arm64"' '1' 'null' '["darwin/arm64"]'; do
  legion_targets_run "[\"linux/amd64\", $entry]"
  check "the entry $entry: exits 1 printing nothing, naming it" \
    "$(is "$rc|$out|$err" "1||::error file=.github/go-release-targets.json::release-push.sh legion-targets: the legion target $entry is not <os>/<arch>, two names of lower-case letters and digits on each side of one /; refusing the list")"
done
legion_targets_run '"linux/amd64"'
check "a legion key that is no list: exits 1 printing nothing, saying it could not read it" \
  "$(is "$rc|$out|$(contains "$err" '^::error file=\.github/go-release-targets\.json::release-push\.sh legion-targets: could not read the legion targets of .*its legion key is no list')" '1||true')"
for form in 'not json' '{"envoy": ["amd64"]}'; do
  printf '%s\n' "$form" > "$lt/.github/go-release-targets.json"
  set +e
  out=$("$lt/.github/scripts/release-push.sh" legion-targets 2>"$lt/err")
  rc=$?
  set -e
  check "a target list of $form: exits 1 printing nothing, saying it could not read it" \
    "$(is "$rc|$out|$(contains "$(<"$lt/err")" '^::error file=\.github/go-release-targets\.json::release-push\.sh legion-targets: could not read the legion targets of ')" '1||true')"
done
rm "$lt/.github/go-release-targets.json"
set +e
out=$("$lt/.github/scripts/release-push.sh" legion-targets 2>"$lt/err")
rc=$?
set -e
check "no target list: exits 1 printing nothing, saying it could not read it" \
  "$(is "$rc|$out|$(contains "$(<"$lt/err")" '^::error file=\.github/go-release-targets\.json::release-push\.sh legion-targets: could not read the legion targets of ')" '1||true')"
set +e
out=$("$lt/.github/scripts/release-push.sh" legion-targets extra 2>"$lt/err")
rc=$?
set -e
check "an argument: exits 1 printing nothing, with the usage" \
  "$(is "$rc|$out|$(contains "$(<"$lt/err")" '^::error::release-push.sh legion-targets takes no argument; usage: release-push.sh legion-targets$')" '1||true')"

echo
echo "Case: release.yaml's legion archive check runs legion-assets, which names the archives after legion-targets"
# The step's own run: text, run as the publish job runs it: under `bash -e`, as run_name_step says,
# from a checkout of the run's commit, with the archives the build job handed over in
# $RUNNER_TEMP/legion-assets. Each list is committed, since the step checks the commit out again
# before it reads it. That the targets are read through legion-targets is what the refusals below
# show: each is legion-targets' own message.
archive_step=$(workflow_step_run publish "\"legion: Check build's archives and write SHA256SUMS\"")
check "the step runs the checkout's release-push.sh legion-assets over the version and the handed directory, into the step's outputs" \
  "$(is "$archive_step" '"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" legion-assets "$VERSION" "$RUNNER_TEMP/legion-assets" >> "$GITHUB_OUTPUT"')"
pub="$work/legion-archives"
mkdir -p "$pub/repo/.github/scripts"
git init -q -b main "$pub/repo"
identity "$pub/repo"
cp "$release_push" "$pub/repo/.github/scripts/release-push.sh"
# archive_step_exec <version>: the step under `bash -e` with VERSION=<version>, from the checkout
# as it is, over the commit HEAD names, with both archives handed over afresh; sets out, rc and
# outputs.
archive_step_exec() {
  local archive
  rm -rf "$pub/temp"
  mkdir -p "$pub/temp/legion-assets"
  for archive in legion-linux-amd64.tar.gz legion-darwin-arm64.tar.gz; do
    printf 'archive %s\n' "$archive" > "$pub/temp/legion-assets/$archive"
  done
  : > "$pub/output"
  set +e
  out=$(cd "$pub/repo" && env GITHUB_WORKSPACE="$pub/repo" GITHUB_SHA="$(git -C "$pub/repo" rev-parse HEAD)" \
    RUNNER_TEMP="$pub/temp" GITHUB_OUTPUT="$pub/output" VERSION="$1" bash -e -c "$archive_step" 2>&1)
  rc=$?
  set -e
  outputs=$(<"$pub/output")
}
archive_step_run() {
  printf '{\n  "legion": %s,\n  "envoy": ["amd64"]\n}\n' "$1" > "$pub/repo/.github/go-release-targets.json"
  git -C "$pub/repo" add -A
  git -C "$pub/repo" commit -q --allow-empty -m "targets $1"
  archive_step_exec 1.2.3
}
archive_step_run '["linux/amd64", "darwin/arm64"]'
check "the real list: exits 0 with the tag, both archives as subjects and SHA256SUMS over them" \
  "$(is "$rc|$(sed -n 1p <<<"$outputs")|$(sed -n '3,4p' <<<"$outputs")|$(cut -d' ' -f3 "$pub/temp/legion-assets/SHA256SUMS" | tr '\n' ' ')" \
    "0|tag=legion-v1.2.3|$pub/temp/legion-assets/legion-linux-amd64.tar.gz"$'\n'"$pub/temp/legion-assets/legion-darwin-arm64.tar.gz|legion-linux-amd64.tar.gz legion-darwin-arm64.tar.gz ")"
archive_step_run '["linux/amd64", " darwin/arm64"]'
check "a padded target: exits 1 naming it, with no output" \
  "$(is "$rc|$(contains "$out" 'release-push.sh legion-targets: the legion target " darwin/arm64" is not <os>/<arch>')|$outputs" '1|true|')"
archive_step_run '["linux/amd64", "", "darwin/arm64"]'
check "an empty target: exits 1 naming it, with no output" \
  "$(is "$rc|$(contains "$out" 'release-push.sh legion-targets: the legion target "" is not <os>/<arch>')|$outputs" '1|true|')"
archive_step_run '[]'
check "no legion target: exits 1 with legion-targets' message, with no output" \
  "$(is "$rc|$(contains "$out" "^$empty_list\$")|$outputs" '1|true|')"
# The real list again, then the same commit with a checkout an earlier step left dirty: an
# untracked file, and the tracked list edited to one target, which the checkout must put back
# before the targets are read, or the darwin archive would be refused as one the release does not
# ship.
archive_step_run '["linux/amd64", "darwin/arm64"]'
legion_outputs=$(printf '%s\n' "tag=legion-v1.2.3" "subjects<<SUBJECTS" \
  "$pub/temp/legion-assets/legion-linux-amd64.tar.gz" "$pub/temp/legion-assets/legion-darwin-arm64.tar.gz" \
  SUBJECTS "files<<FILES" \
  "$pub/temp/legion-assets/legion-linux-amd64.tar.gz" "$pub/temp/legion-assets/legion-darwin-arm64.tar.gz" \
  "$pub/temp/legion-assets/SHA256SUMS" FILES)
check "the real list: the step's outputs are exactly the tag, the subjects and the files" \
  "$(is "$rc|$outputs" "0|$legion_outputs")"
check "the real list: SHA256SUMS holds each archive's own sum" \
  "$( (cd "$pub/temp/legion-assets" && sha256sum --check --quiet SHA256SUMS) >/dev/null 2>&1 && echo true || echo false)"
# archive_step_again <version>: the step once more over the commit the last run made, from a
# checkout holding the untracked file `stray` and the list edited to linux/amd64 alone.
archive_step_again() {
  printf 'left by an earlier step\n' > "$pub/repo/stray"
  printf '{\n  "legion": ["linux/amd64"]\n}\n' > "$pub/repo/.github/go-release-targets.json"
  archive_step_exec "$1"
}
archive_step_again 1.2.3
check "a checkout left dirty: put back on the run's commit first, so both archives pass, with the same outputs" \
  "$(is "$rc|$outputs|$(git -C "$pub/repo" status --porcelain)" "0|$legion_outputs|")"
check "  and git's lines go to the log, never the outputs" "$(contains "$out" '^Removing stray$')"
for bad in 1.2 01.2.3 1.2.3-rc.1; do
  archive_step_again "$bad"
  check "a version that is not X.Y.Z ($bad): refused before the checkout moves, with no output and no SHA256SUMS" \
    "$(is "$rc|$outputs|$(contains "$out" "^::error::release-push\.sh legion-assets: version $bad is not X\.Y\.Z")|$(git -C "$pub/repo" status --porcelain | tr '\n' ' ')|$([ -e "$pub/temp/legion-assets/SHA256SUMS" ] && echo written)" \
      "1||true| M .github/go-release-targets.json ?? stray |")"
done
git -C "$pub/repo" checkout -q --force HEAD
git -C "$pub/repo" clean -q -ffdx
set +e
out=$(cd "$pub/repo" && GITHUB_SHA="$(git -C "$pub/repo" rev-parse HEAD)" "$pub/repo/.github/scripts/release-push.sh" legion-assets 1.2.3 2>&1)
rc=$?
set -e
check "the handed directory missing: refused naming the usage, printing nothing else" \
  "$(is "$rc|$out" '1|::error::release-push.sh legion-assets: usage: release-push.sh legion-assets <version> <dir>')"

echo
echo "Case: release.yaml's four hand-over steps run hand-over, which names the tarball and prints the steps' outputs"
# Each package's "Check the hand-over" step, its own run: text run as the legion archive check's
# is, from a checkout of a seed commit holding the four manifests the steps name, with the
# package's tarball directory under a fresh $RUNNER_TEMP holding the files a case gives it (dummy
# bytes: the build job chooses them). The publish job's later steps read the outputs `tag` and
# `stem`, and the Codex steps `name` and `stem`.
ho="$work/hand-over"
mkdir -p "$ho/repo/.github/scripts"
git init -q -b main "$ho/repo"
identity "$ho/repo"
cp "$release_push" "$ho/repo/.github/scripts/release-push.sh"
for manifest in pi-envoy:@sjawhar/pi-envoy pi-legion:@sjawhar/pi-legion \
  claude-envoy:@sjawhar/claude-envoy claude-envoy/codex:@sjawhar/codex-envoy; do
  mkdir -p "$ho/repo/packages/${manifest%%:*}"
  printf '{\n  "name": "%s",\n  "version": "0.0.0"\n}\n' "${manifest#*:}" > "$ho/repo/packages/${manifest%%:*}/package.json"
done
git -C "$ho/repo" add -A
git -C "$ho/repo" commit -q -m seed
ho_sha=$(git -C "$ho/repo" rev-parse HEAD)
ho_run_sha=$ho_sha
# hand_over_run <package> <version> [<file>...]: that step with VERSION=<version> and GITHUB_SHA
# $ho_run_sha; leaves rc, out (combined) and the step's outputs.
hand_over_run() {
  local package=$1 version=$2 file step
  shift 2
  step=$(workflow_step_run publish "\"$package: Check the hand-over\"")
  rm -rf "$ho/temp"
  mkdir -p "$ho/temp/$package-tarball"
  for file in "$@"; do
    printf 'tarball %s\n' "$file" > "$ho/temp/$package-tarball/$file"
  done
  : > "$ho/output"
  set +e
  out=$(cd "$ho/repo" && env GITHUB_WORKSPACE="$ho/repo" GITHUB_SHA="$ho_run_sha" RUNNER_TEMP="$ho/temp" \
    GITHUB_OUTPUT="$ho/output" VERSION="$version" bash -e -c "$step" 2>&1)
  rc=$?
  set -e
  outputs=$(<"$ho/output")
}
for ho_package in pi-envoy:pi-envoy-v pi-legion:pi-legion-v claude-envoy:claude-envoy-v codex-envoy:claude-envoy-v; do
  ho_name=${ho_package%%:*}
  ho_prefix=${ho_package#*:}
  hand_over_run "$ho_name" 1.2.3 "sjawhar-$ho_name-1.2.3.tgz"
  check "$ho_name: exits 0 with the tag ${ho_prefix}1.2.3, its own name and the stem of its tarball as the step's outputs" \
    "$(is "$rc|$outputs" "0|tag=${ho_prefix}1.2.3"$'\n'"name=@sjawhar/$ho_name"$'\n'"stem=sjawhar-$ho_name-1.2.3")"
done
# A checkout an earlier step left dirty: the manifest edited to another name and an untracked file.
jq '.name = "@sjawhar/other"' "$ho/repo/packages/pi-envoy/package.json" > "$ho/edited.json"
cp "$ho/edited.json" "$ho/repo/packages/pi-envoy/package.json"
printf 'left by an earlier step\n' > "$ho/repo/stray"
hand_over_run pi-envoy 1.2.3 sjawhar-pi-envoy-1.2.3.tgz
check "a checkout left dirty: put back on the run's commit first, so the committed name names the tarball" \
  "$(is "$rc|$outputs|$(git -C "$ho/repo" status --porcelain)" "0|tag=pi-envoy-v1.2.3"$'\n'"name=@sjawhar/pi-envoy"$'\n'"stem=sjawhar-pi-envoy-1.2.3|")"
check "  and git's lines go to the log, never the outputs" "$(contains "$out" '^Removing stray$')"
# Every refusal below prints no output, so no later step reads a tag or a stem from it.
printf 'left by an earlier step\n' > "$ho/repo/stray"
for bad in 1.2 01.2.3 1.2.3-rc.1; do
  hand_over_run pi-envoy "$bad" "sjawhar-pi-envoy-$bad.tgz"
  check "a version that is not X.Y.Z ($bad): refused before the checkout moves, with no output" \
    "$(is "$rc|$outputs|$(contains "$out" "^::error::release-push\.sh hand-over: version $bad is not X\.Y\.Z")|$(git -C "$ho/repo" status --porcelain)" \
      "1||true|?? stray")"
done
for bad in '' main "${ho_sha^^}"; do
  ho_run_sha=$bad
  hand_over_run pi-envoy 1.2.3 sjawhar-pi-envoy-1.2.3.tgz
  check "a GITHUB_SHA that is not 40 lower-case hex (${bad:-empty}): refused before the checkout moves, with no output" \
    "$(is "$rc|$outputs|$(contains "$out" '^::error::release-push\.sh hand-over: GITHUB_SHA names the commit this run releases; .* is not 40 lower-case hex$')|$(git -C "$ho/repo" status --porcelain)" \
      "1||true|?? stray")"
done
ho_run_sha=$ho_sha
hand_over_run pi-envoy 1.2.3 sjawhar-pi-envoy-1.2.2.tgz
check "a tarball of another version: refused, naming the tarball it names and the one it was handed, with no output" \
  "$(is "$rc|$outputs|$(contains "$out" 'lacks sjawhar-pi-envoy-1\.2\.3\.tgz')|$(contains "$out" 'does not ship: sjawhar-pi-envoy-1\.2\.2\.tgz')" "1||true|true")"
hand_over_run pi-legion 1.2.3 sjawhar-pi-envoy-1.2.3.tgz
check "another package's tarball: refused, naming the one it names, with no output" \
  "$(is "$rc|$outputs|$(contains "$out" 'lacks sjawhar-pi-legion-1\.2\.3\.tgz')" "1||true")"
hand_over_run pi-envoy 1.2.3 sjawhar-pi-envoy-1.2.3.tgz sjawhar-pi-legion-1.2.3.tgz
check "a second file beside the tarball: refused, naming it, with no output" \
  "$(is "$rc|$outputs|$(contains "$out" 'does not ship: sjawhar-pi-legion-1\.2\.3\.tgz')" "1||true")"
hand_over_run pi-envoy 1.2.3
check "no tarball at all: refused, naming the one it names, with no output" \
  "$(is "$rc|$outputs|$(contains "$out" 'lacks sjawhar-pi-envoy-1\.2\.3\.tgz')" "1||true")"
set +e
out=$(cd "$ho/repo" && GITHUB_SHA=$ho_sha "$ho/repo/.github/scripts/release-push.sh" hand-over packages/none/package.json \
  pi-envoy-v 1.2.3 "$ho/temp/pi-envoy-tarball" 2>"$ho/err")
rc=$?
set -e
check "a manifest the run's commit lacks: refused, naming it, printing nothing" \
  "$(is "$rc|$out|$(contains "$(<"$ho/err")" '^::error::release-push\.sh hand-over: reading the package name of packages/none/package\.json failed$')" "1||true")"
set +e
out=$(cd "$ho/repo" && GITHUB_SHA=$ho_sha "$ho/repo/.github/scripts/release-push.sh" hand-over packages/pi-envoy/package.json \
  pi-envoy-v 1.2.3 2>&1)
rc=$?
set -e
check "the tarball directory missing: refused naming the usage, printing nothing else" \
  "$(is "$rc|$out" '1|::error::release-push.sh hand-over: usage: release-push.sh hand-over <manifest> <tag-prefix> <version> <dir>')"

echo
echo "Case: release.yaml's plugin pair step runs plugin-pair, which prints the pair npm carries and warns of a plugin that did not publish"
# The step's own run: text, run as the hand-over steps are, with the environment the publish job
# gives it: each plugin's build result, skip output, "Create GitHub release" outcome and handed
# version, over a repository holding one release tag of each plugin, which a plugin that released
# nothing in the run carries.
pp="$work/plugin-pair"
mkdir -p "$pp/repo/.github/scripts"
git init -q -b main "$pp/repo"
identity "$pp/repo"
cp "$release_push" "$pp/repo/.github/scripts/release-push.sh"
git -C "$pp/repo" add -A
git -C "$pp/repo" commit -q -m seed
git -C "$pp/repo" tag pi-envoy-v1.10.0
git -C "$pp/repo" tag pi-legion-v2.3.0
pair_step=$(workflow_step_run publish "Check the plugin pair npm carries")
check "the step runs the checkout's release-push.sh plugin-pair into the step's outputs" \
  "$(is "$pair_step" '"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" plugin-pair >> "$GITHUB_OUTPUT"')"
# pair_step_run <pi-envoy result> <skip> <released> <version> <pi-legion result> <skip> <released>
# <version>: the step with those eight values; leaves rc, out (combined) and the step's outputs.
pair_step_run() {
  : > "$pp/output"
  set +e
  out=$(cd "$pp/repo" && env GITHUB_WORKSPACE="$pp/repo" GITHUB_OUTPUT="$pp/output" \
    PI_ENVOY_RESULT="$1" PI_ENVOY_SKIP="$2" PI_ENVOY_RELEASED="$3" PI_ENVOY_VERSION="$4" \
    PI_LEGION_RESULT="$5" PI_LEGION_SKIP="$6" PI_LEGION_RELEASED="$7" PI_LEGION_VERSION="$8" \
    bash -e -c "$pair_step" 2>&1)
  rc=$?
  set -e
  outputs=$(<"$pp/output")
}
pair_outputs() { printf 'ok=%s\npi_envoy_version=%s\npi_legion_version=%s' "$@"; }
envoy_warning='::warning::@sjawhar/pi-envoy had a release in this run that did not publish, so legion is not released and the worker image is not attested'
legion_warning='::warning::@sjawhar/pi-legion had a release in this run that did not publish, so legion is not released and the worker image is not attested'
pair_step_run success false success 1.11.0 success false success 2.4.0
check "both released and published: ok, with both released versions, and no warning" \
  "$(is "$rc|$outputs|$out" "0|$(pair_outputs true 1.11.0 2.4.0)|")"
pair_step_run success true skipped '' success true skipped ''
check "both had nothing to release: ok, with each one's newest tag's version, and no warning" \
  "$(is "$rc|$outputs|$out" "0|$(pair_outputs true 1.10.0 2.3.0)|")"
pair_step_run failure '' '' '' success true skipped ''
check "pi-envoy's build failed: not ok, its version empty, and its warning alone" \
  "$(is "$rc|$outputs|$out" "0|$(pair_outputs false '' 2.3.0)|$envoy_warning")"
pair_step_run success false success 1.11.0 success false failure 2.4.0
check "pi-legion released but its release step failed: not ok, its version empty, and its warning alone" \
  "$(is "$rc|$outputs|$out" "0|$(pair_outputs false 1.11.0 '')|$legion_warning")"
pair_step_run skipped '' '' '' cancelled '' '' ''
check "neither build succeeded: not ok, both versions empty, and both warnings" \
  "$(is "$rc|$outputs|$out" "0|$(pair_outputs false '' '')|$envoy_warning"$'\n'"$legion_warning")"
for bad in 1.11 v1.11.0 01.11.0; do
  pair_step_run success false success "$bad" success false success 2.4.0
  check "a released version that is not X.Y.Z ($bad): refused, naming it, with no output" \
    "$(is "$rc|$outputs|$(contains "$out" "^::error::release-push\.sh plugin-pair: the released version $bad is not X\.Y\.Z")" "1||true")"
done
set +e
out=$(cd "$pp/repo" && "$pp/repo/.github/scripts/release-push.sh" plugin-pair extra 2>&1)
rc=$?
set -e
check "an argument: refused naming the usage, printing nothing else" \
  "$(is "$rc|$out" '1|::error::release-push.sh plugin-pair: takes no argument, reading PI_ENVOY_* and PI_LEGION_* from the environment; usage: release-push.sh plugin-pair')"

echo
echo "Case: go-release-notices.sh reads its legion targets through legion-targets"
# The script, and release-push.sh and release-build-legion.sh beside it, symlinked into a tree
# whose legion list is empty: it stops with legion-targets' refusal before it writes a notice. (The
# notices themselves need Go and the modules; //.github/scripts:go_release_notices writes them.)
nf="$work/notices-empty"
mkdir -p "$nf/.github/scripts"
ln -s "$script_dir/go-release-notices.sh" "$nf/.github/scripts/go-release-notices.sh"
ln -s "$release_push" "$nf/.github/scripts/release-push.sh"
ln -s "$script_dir/release-build-legion.sh" "$nf/.github/scripts/release-build-legion.sh"
printf '{\n  "legion": [],\n  "envoy": []\n}\n' > "$nf/.github/go-release-targets.json"
set +e
out=$("$nf/.github/scripts/go-release-notices.sh" "$nf/notices" 2>&1)
rc=$?
set -e
check "an empty legion list: exits 1 with legion-targets' message, writing no notice" \
  "$(is "$rc|$(contains "$out" "^$empty_list\$")|$(find "$nf/notices" -type f 2>/dev/null | wc -l)" '1|true|0')"

echo "Case: go-release-notices.sh refuses each failed target list read"
# The go on PATH is a stub, which logs each call and lists the two envoy-infra commands: a real go
# would stop on the fixture's packages/daemon, which holds no go.mod, or be missing where a CI test
# leg runs this harness, before its setup-go. The notices stub logs each call and fails for the
# target FAIL_NOTICES names.
mkdir -p "$nf/packages/daemon" "$nf/packages/envoy/infra" "$nf/scripts" "$nf/bin"
cat > "$nf/scripts/go-third-party-notices.sh" <<'NOTICES'
#!/usr/bin/env bash
printf 'notices %s %s %s %s\n' "$CGO_ENABLED" "$GOOS" "$GOARCH" "$1" >> "$CALLS"
if [ "$GOOS/$GOARCH" = "${FAIL_NOTICES:-}" ]; then exit 1; fi
printf 'notice\n' > "$1"
NOTICES
chmod +x "$nf/scripts/go-third-party-notices.sh"
cat > "$nf/bin/go" <<'GO'
#!/usr/bin/env bash
printf 'go %s\n' "$*" >> "$CALLS"
if [ "$*" = '-C packages/envoy/infra list ./cmd/...' ]; then
  printf '%s\n' github.com/sjawhar/envoy/infra/cmd/envoy-infra \
    github.com/sjawhar/envoy/infra/cmd/pulumi-resource-envoy-infra
fi
GO
chmod +x "$nf/bin/go"
printf '{"legion":["linux/amd64"],"envoy":[]}\n' > "$nf/.github/go-release-targets.json"
printf '{"agent-secrets-client":[]}\n' > "$nf/.github/agent-secrets-client-targets.json"
printf '{"envoy-infra":[]}\n' > "$nf/.github/envoy-infra-targets.json"
cat > "$nf/bin/jq" <<'JQ'
#!/usr/bin/env bash
# Match the loop's read, not the separate legion-targets read of the same file.
if [ "$#" = 3 ] && [ "$3" = "$FAIL_TARGETS" ]; then exit 42; fi
exec "$REAL_JQ" "$@"
JQ
chmod +x "$nf/bin/jq"
for target_list in go-release-targets agent-secrets-client-targets envoy-infra-targets; do
  set +e
  out=$(REAL_JQ="$(command -v jq)" FAIL_TARGETS=".github/$target_list.json" \
    CALLS=/dev/null PATH="$nf/bin:$PATH" \
    "$nf/.github/scripts/go-release-notices.sh" "$nf/notices" 2>"$nf/err")
  rc=$?
  set -e
  check "a failed $target_list read prints no notice summary (got $rc|$out)" \
    "$(is "$rc|$out" '1|')"
  check "names the unread file" "$(contains "$(<"$nf/err")" "could not read targets from .github/$target_list.json")"
done

# notices_run <name> [<variable>=<value>...]: the script over the records in $nf/built named by
# the array records, writing into $nf/<name>, with the stubs' calls in $calls, its standard output
# in $out, its standard error in $err and its status in $rc. Each run's environment holds
# CGO_ENABLED=1 and plan9/386, which no target names, so a logged 0 and target are set inside, by
# the loop's export. LEGION_RELEASE_LDFLAGS is the -X list the release links, as the target sets
# it, unless the run gives its own.
release_ldflags='-X main.revision=0000000000000000000000000000000000000000 -X main.release=v0.0.0 -X main.piLegionVersion=0.0.0 -X main.piEnvoyVersion=0.0.0 -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=v1:'
digest=$(printf '%064d' 7)
mkdir -p "$nf/built"
for name in legion_linux_amd64 legion_darwin_arm64 cipher_darwin_arm64 envoy-infra_linux_amd64 \
  pulumi-resource-envoy-infra_linux_amd64; do
  printf '%s\n' "$digest" > "$nf/built/$name"
done
notices_run() {
  local name=$1 paths=() record
  shift
  for record in "${records[@]}"; do paths+=("$nf/built/$record"); done
  rm -rf "$nf/$name"
  mkdir -p "$nf/$name"
  nd=$(cd "$nf/$name" && pwd)
  : > "$nf/$name.calls"
  set +e
  out=$(env REAL_JQ="$(command -v jq)" CALLS="$nf/$name.calls" CGO_ENABLED=1 GOOS=plan9 GOARCH=386 \
    LEGION_RELEASE_LDFLAGS="$release_ldflags" PATH="$nf/bin:$PATH" "$@" \
    "$nf/.github/scripts/go-release-notices.sh" "$nf/$name" "${paths[@]}" 2>"$nf/$name.err")
  rc=$?
  set -e
  calls=$(<"$nf/$name.calls")
  err=$(<"$nf/$name.err")
}
written() { find "$nd" -type f | wc -l | tr -d ' '; }

echo "Case: go-release-notices.sh holds release-build-legion.sh's link command to the built legion's, then writes each target's notices"
# Bazel built the binaries before the test, so the script runs no go build: it runs link mode with
# a recording go of its own, which the logging go on PATH never sees.
printf '{"legion":["linux/amd64","darwin/arm64"],"envoy":[]}\n' > "$nf/.github/go-release-targets.json"
records=(legion_linux_amd64 legion_darwin_arm64)
notices_run notices-legion
check "two legion targets with a record each: exits 0 (got $rc: $err)" "$(is "$rc" 0)"
check "each target's notices, with CGO_ENABLED 0 and its GOOS and GOARCH, and no go command (calls: ${calls//$'\n'/; })" \
  "$(is "$calls" "$(printf 'notices 0 linux amd64 %s\nnotices 0 darwin arm64 %s' "$nd/legion-linux-amd64" "$nd/legion-darwin-arm64")")"
check "names each record it read, with its SHA-256" \
  "$(is "$(grep -c "^legion_\(linux_amd64\|darwin_arm64\) sha256:$digest\$" <<<"$out")" 2)"

echo "Case: a link command the built legion does not match stops the script before any notice"
notices_run notices-ldflags LEGION_RELEASE_LDFLAGS="${release_ldflags% -X *}"
check "an -X list without the contract order: exits 1 (got $rc)" "$(is "$rc" 1)"
check "names the link mode and the target" "$(contains "$err" '^::error::go-release-notices\.sh: release-build-legion\.sh link linux/amd64 runs')"
check "shows the release's -X it lacks" "$(contains "$err" 'api\.contractOrder=v1:')"
check "writes no notice and runs no notices script (calls: ${calls//$'\n'/; })" "$(is "$(written)|$calls" '0|')"
notices_run notices-no-ldflags LEGION_RELEASE_LDFLAGS=
check "an empty LEGION_RELEASE_LDFLAGS: exits 1, naming it (got $rc)" \
  "$(is "$rc|$(contains "$err" 'LEGION_RELEASE_LDFLAGS')|$(written)" '1|true|0')"

echo "Case: a target list and the built binaries that differ stop the script before any notice"
records=(legion_linux_amd64)
notices_run notices-missing
check "a legion target with no record: exits 1 (got $rc)" "$(is "$rc" 1)"
check "names the missing binary" "$(contains "$err" '^  legion_darwin_arm64$')"
check "writes no notice (calls: ${calls//$'\n'/; })" "$(is "$(written)|$calls" '0|')"
records=(legion_linux_amd64 legion_darwin_arm64 cipher_darwin_arm64)
notices_run notices-unlisted
check "a record no target list names: exits 1 (got $rc)" "$(is "$rc" 1)"
check "names the unlisted binary" "$(contains "$err" '^  cipher_darwin_arm64$')"
check "writes no notice" "$(is "$(written)" 0)"

echo "Case: each command of packages/envoy/infra/cmd needs its binary for each envoy-infra target"
printf '{"envoy-infra":["linux/amd64"]}\n' > "$nf/.github/envoy-infra-targets.json"
records=(legion_linux_amd64 legion_darwin_arm64 envoy-infra_linux_amd64 pulumi-resource-envoy-infra_linux_amd64)
notices_run notices-infra
check "both listed commands built: exits 0 (got $rc: $err)" "$(is "$rc" 0)"
check "lists the commands, then writes each command's notices with CGO_ENABLED 0 (calls: ${calls//$'\n'/; })" \
  "$(is "$(grep -v '^notices 0 \(linux amd64\|darwin arm64\) .*/legion-' <<<"$calls")" \
    "$(printf 'go -C packages/envoy/infra list ./cmd/...\nnotices 0 linux amd64 %s\nnotices 0 linux amd64 %s' \
      "$nd/pulumi-resource-envoy-infra-linux-amd64" "$nd/envoy-infra-linux-amd64")")"
records=(legion_linux_amd64 legion_darwin_arm64 envoy-infra_linux_amd64)
notices_run notices-infra-missing
check "a listed command with no binary: exits 1, naming it, writing no notice (got $rc)" \
  "$(is "$rc|$(contains "$err" '^  pulumi-resource-envoy-infra_linux_amd64$')|$(written)" '1|true|0')"
printf '{"envoy-infra":[]}\n' > "$nf/.github/envoy-infra-targets.json"

echo "Case: a failed notices write stops the script"
records=(legion_linux_amd64 legion_darwin_arm64)
notices_run notices-fail FAIL_NOTICES=darwin/arm64
check "a failed darwin/arm64 notices write: exits non-zero printing nothing (got $rc|$out)" \
  "$(is "$([ "$rc" -ne 0 ] && echo failed)|$out" 'failed|')"
check "its last call is the failed write (calls: ${calls//$'\n'/; })" \
  "$(is "${calls##*$'\n'}" "notices 0 darwin arm64 $nd/legion-darwin-arm64")"
check "linux/amd64's notices are written, darwin/arm64's are not" \
  "$(is "$([ -f "$nd/legion-linux-amd64" ] && echo written)|$([ -e "$nd/legion-darwin-arm64" ] && echo written)" 'written|')"

echo
echo "Case: no-credential names a reachable credential and never shows it"
nc="$work/nc"
setup "$nc"
mkdir "$nc/home"
no_credential() {
  set +e
  out=$(cd "$nc/a" && env -i PATH="$PATH" HOME="$nc/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    "$@" bash "$release_push" no-credential 2>&1)
  rc=$?
  set -e
}
lacks() { is "$(contains "$out" "$1")" false; }
clean='git config entries matching credential|insteadof|sshcommand|extraheader (names only):
  none
~/.ssh:
  absent
GIT_SSH_COMMAND: unset
SSH_AUTH_SOCK: unset
DEPLOY_KEY: unset
ACTIONS_ID_TOKEN_REQUEST_URL: unset
ACTIONS_ID_TOKEN_REQUEST_TOKEN: unset
no credential reachable'
no_credential
check "a clean job: exits 0" "$(is "$rc" 0)"
check "a clean job: prints none, absent, the five variables unset and no credential reachable" "$(is "$out" "$clean")"
no_credential GIT_SSH_COMMAND=ssh-marker-7f3a
check "GIT_SSH_COMMAND set: exits 1, naming it" \
  "$(is "$rc|$(contains "$out" '^GIT_SSH_COMMAND: set$')|$(contains "$out" '^::error::GIT_SSH_COMMAND is set$')" '1|true|true')"
check "GIT_SSH_COMMAND set: never shows the value" "$(lacks ssh-marker-7f3a)"
check "GIT_SSH_COMMAND set: does not call the job clean" "$(lacks 'no credential reachable')"
no_credential ACTIONS_ID_TOKEN_REQUEST_TOKEN=secret-value-2b7d
check "the OIDC token set: exits 1, naming it" "$(is "$rc|$(contains "$out" '^ACTIONS_ID_TOKEN_REQUEST_TOKEN: set$')" '1|true')"
check "the OIDC token set: never shows the value" "$(lacks secret-value-2b7d)"
no_credential DEPLOY_KEY=keymarker-4e
check "DEPLOY_KEY set: exits 1, naming it" "$(is "$rc|$(contains "$out" '^DEPLOY_KEY: set$')" '1|true')"
check "DEPLOY_KEY set: never shows the value" "$(lacks keymarker-4e)"
git -C "$nc/a" config core.sshCommand 'ssh -i /secret/marker-9c1e'
no_credential
check "core.sshCommand in the clone: exits 1, naming the entry" "$(is "$rc|$(contains "$out" '^  file:.*core\.sshcommand$')" '1|true')"
check "core.sshCommand in the clone: never shows the value" "$(lacks marker-9c1e)"
check "core.sshCommand in the clone: says git holds it" "$(contains "$out" '^::error::git holds credential or SSH configuration$')"
git -C "$nc/a" config --unset core.sshCommand
git -C "$nc/a" config url.git@github.com:.insteadOf https://github.com/
no_credential
check "url.*.insteadOf in the clone: exits 1, naming the entry" "$(is "$rc|$(contains "$out" '^  file:.*url\.git@github\.com:\.insteadof$')" '1|true')"
git -C "$nc/a" config http.https://github.com/.extraheader 'AUTHORIZATION: basic dG9rZW4tbWFya2VyLTZkMQ=='
no_credential
check "http.*.extraheader beside it: exits 1, each entry on its own indented line" \
  "$(is "$rc|$(printf '%s\n' "$out" | grep -c '^  file:')|$(contains "$out" '^  file:.*http\.https://github\.com/\.extraheader$')" '1|2|true')"
check "http.*.extraheader beside it: never shows the header" "$(lacks dG9rZW4)"
git -C "$nc/a" config --unset url.git@github.com:.insteadOf
git -C "$nc/a" config --unset http.https://github.com/.extraheader
git -C "$nc/a" config credential.helper store
no_credential
check "credential.helper in the clone: exits 1, naming the entry" "$(is "$rc|$(contains "$out" '^  file:.*credential\.helper$')" '1|true')"
git -C "$nc/a" config --unset credential.helper
mkdir "$nc/home/.ssh"
printf 'not a key\n' > "$nc/home/.ssh/id_ed25519"
no_credential
check "id_ed25519 in ~/.ssh: exits 1, listing it and naming the directory" \
  "$(is "$rc|$(contains "$out" ' id_ed25519$')|$(contains "$out" '^::error::~/\.ssh holds entries other than known_hosts$')" '1|true|true')"
rm "$nc/home/.ssh/id_ed25519"
: > "$nc/home/.ssh/known_hosts"
no_credential
check "known_hosts alone in ~/.ssh: exits 0, clean" "$(is "$rc|$(contains "$out" '^no credential reachable$')" '0|true')"
# find's status is read: a stub find first on PATH prints nothing and exits 1, as find does over
# a directory it cannot read, and that is no ~/.ssh holding known_hosts alone.
mkdir -p "$work/find-fail-bin"
printf '#!/usr/bin/env bash\necho "find: the stub could not read the directory" >&2\nexit 1\n' > "$work/find-fail-bin/find"
chmod +x "$work/find-fail-bin/find"
no_credential PATH="$work/find-fail-bin:$PATH"
check "known_hosts alone, but find cannot list ~/.ssh: exits 1, naming find's exit code, never clean" \
  "$(is "$rc|$(contains "$out" '^::error::find exited 1 listing ~/\.ssh, so what it holds could not be read$')|$(lacks 'no credential reachable')" '1|true|true')"
rm -r "$nc/home/.ssh"
mkdir "$nc/elsewhere" && printf 'not a key\n' > "$nc/elsewhere/id_rsa" && ln -s "$nc/elsewhere" "$nc/home/.ssh"
no_credential
check "a symlinked .ssh directory holding a key: exits 1, following it" \
  "$(is "$rc|$(contains "$out" ' id_rsa$')|$(contains "$out" '^::error::~/\.ssh holds entries other than known_hosts$')" '1|true|true')"
rm "$nc/home/.ssh"
printf 'not a directory\n' > "$nc/home/.ssh"
no_credential
check "a regular file at .ssh: exits 1, refusing it" "$(is "$rc|$(contains "$out" '^::error::~/\.ssh is not a directory$')" '1|true')"
rm "$nc/home/.ssh"
printf 'not a config [\n' > "$nc/bad.gitconfig"
no_credential GIT_CONFIG_GLOBAL="$nc/bad.gitconfig"
check "an unreadable git configuration: exits 1, naming git config's exit code" \
  "$(is "$rc|$(contains "$out" '^::error::git config --get-regexp exited 128, so the git configuration could not be read$')" '1|true')"

echo
echo "Case: fold-notes refuses a version, a package, a prefix or an entry no release can render"
# The template: clone a, whose main holds packages/rel, released under rel-v, with fragments
# added before, between and after release tags of both shapes; packages/empty, which has a
# changie configuration and no fragment; and packages/nolog, which has a fragment and no
# configuration. The rendering cases below check it out at each release's own commit, detached,
# as that release's build job has it.
u=.changes/unreleased
ft="$work/fold-template"
mkdir -p "$ft/a"
git init -q -b main "$ft/a"
identity "$ft/a"
commit_at() {
  git -C "$ft/a" add -A
  GIT_AUTHOR_DATE=$1 GIT_COMMITTER_DATE=$1 git -C "$ft/a" commit -q -m "$2"
}
# fragment <package> <name> <kind> <body>: write a fragment, as `changie new` would, into the
# template's clone.
fragment() {
  mkdir -p "$ft/a/packages/$1/.changes/unreleased"
  printf 'kind: %s\nbody: %s\n' "$3" "$4" > "$ft/a/packages/$1/.changes/unreleased/$2.yaml"
}
changie_config() {
  cat > "$1/.changie.yaml" <<'CHANGIE'
changesDir: .changes
unreleasedDir: unreleased
changelogPath: CHANGELOG.md
versionExt: md
versionFormat: ''
kindFormat: '### {{.Kind}}'
changeFormat: '- {{.Body}}'
newlines:
  beforeKind: 1
  afterKind: 1
kinds:
  - label: Added
  - label: Changed
  - label: Fixed
CHANGIE
}
mkdir -p "$ft/a/packages/rel" "$ft/a/packages/empty" "$ft/a/packages/nolog"
printf '{"name": "rel", "version": "1.5.0"}\n' > "$ft/a/packages/rel/package.json"
printf 'no changie configuration\n' > "$ft/a/packages/nolog/README.md"
changie_config "$ft/a/packages/rel"
changie_config "$ft/a/packages/empty"
commit_at 2026-02-01T12:00:00+00:00 "chore: seed"
fragment rel INFRA-1-first Added "the first entry"
fragment rel INFRA-1-another Added "another entry"
commit_at 2026-02-10T12:00:00+00:00 "feat: first"
c1=$(git -C "$ft/a" rev-parse HEAD)
# The bump-shaped release tag: on a child of the built commit that main never holds, which
# contains every commit up to the one the release built.
git -C "$ft/a" checkout -q --detach
printf '{"name": "rel", "version": "1.9.0"}\n' > "$ft/a/packages/rel/package.json"
commit_at 2026-03-01T23:30:00-05:00 "chore: release rel v1.9.0 [skip ci]"
git -C "$ft/a" tag rel-v1.9.0
git -C "$ft/a" checkout -q main
fragment rel INFRA-2-second Fixed "the second entry"
# The listener-shaped tag, on the built commit itself.
commit_at 2026-03-05T01:00:00+09:00 "feat: second"
c2=$(git -C "$ft/a" rev-parse HEAD)
git -C "$ft/a" tag rel-v1.10.0
fragment rel INFRA-3-third Added "the third entry"
fragment nolog INFRA-3-nolog Added "an entry of a package with no configuration"
commit_at 2026-04-10T22:15:00-07:00 "feat: third"
c3=$(git -C "$ft/a" rev-parse HEAD)
# A name under the prefix that is no release: it bounds no group and is rendered nowhere.
git -C "$ft/a" tag rel-v1.11.0-rc.1

# notes_run <commit> <version> <package-dir> <tag-prefix>: checks the template's clone out at
# <commit>, detached, and runs fold-notes there into one notes file; leaves rc, out (stdout, the
# `notes=` line), err, wrote (whether the file is there) and notes (its content, empty when none
# was written).
notes_file="$work/fold-notes.md"
notes_run() {
  rm -f "$notes_file"
  git -C "$ft/a" checkout -q --detach "$1"
  set +e
  out=$(cd "$ft/a" && "$release_push" fold-notes "$2" "$notes_file" "$3" "$4" 2>"$work/fold-notes.err")
  rc=$?
  set -e
  err=$(<"$work/fold-notes.err")
  notes='' wrote=false
  [ ! -f "$notes_file" ] || { notes=$(<"$notes_file"); wrote=true; }
}
notes_run "$c3" 1.9 packages/rel rel-v
check "fold-notes: a version that is not X.Y.Z is refused, writing nothing" \
  "$(is "$rc|$wrote|$(contains "$err" '^::error::release-push\.sh fold-notes: the release version 1\.9 is not X\.Y\.Z')" "1|false|true")"
for dir in ../rel /packages/rel 'packages/rel=rel-v'; do
  notes_run "$c3" 1.11.0 "$dir" rel-v
  printf -v shown '%q' "$dir"
  check "fold-notes: the package directory $shown is refused" \
    "$(is "$rc|$wrote|$(contains "$err" '^::error::release-push\.sh fold-notes: package directory .* is not a relative path')" "1|false|true")"
done
for prefix in '' 'rel v' rel/v; do
  notes_run "$c3" 1.11.0 packages/rel "$prefix"
  printf -v shown '%q' "$prefix"
  check "fold-notes: the tag prefix $shown is refused: a release line is what bounds a release" \
    "$(is "$rc|$wrote|$(contains "$err" '^::error::release-push\.sh fold-notes: tag prefix .* holds more than letters, digits')" "1|false|true")"
done
usage_run() {
  set +e
  out=$(cd "$ft/a" && "$release_push" fold-notes "$@" 2>&1)
  rc=$?
  set -e
}
usage='usage: release-push\.sh fold-notes <version> <notes-file> <package-dir> <tag-prefix>'
usage_run 1.11.0 "$notes_file" packages/rel
check "fold-notes: no tag prefix at all is refused, naming the usage" \
  "$(is "$rc|$(contains "$out" "^::error::release-push\.sh fold-notes: $usage\$")" "1|true")"
usage_run 1.11.0 "$notes_file" packages/rel rel-v packages/empty
check "fold-notes: a second package is refused: one release of one package goes into one file" \
  "$(is "$rc|$(contains "$out" "^::error::release-push\.sh fold-notes: $usage\$")" "1|true")"
notes_run "$c3" 1.11.0 packages/nolog rel-v
check "fold-notes: a package whose entries are in the release but holds no .changie.yaml is refused" \
  "$(is "$rc|$wrote|$(contains "$err" '^::error::release-push\.sh fold-notes: packages/nolog holds no \.changie\.yaml at HEAD to render its fragments with$')" "1|false|true")"

# Anything directly in an unreleased directory but a regular file whose name ends in .yaml is
# refused, by name, with nothing rendered: no release would ever render it. Each package of this
# repository holds one fragment and one such entry — a subdirectory, a .yml file, a README.md, a
# symlink — and packages/two holds two of them. fold-check refuses them the same way, from the
# same listing, and neither command reaches changie to do it.
rt="$work/fold-refuse"
git init -q -b main "$rt"
identity "$rt"
for package in sub yml readme link two; do
  mkdir -p "$rt/packages/$package/$u"
  printf 'kind: Added\nbody: fine\n' > "$rt/packages/$package/$u/INFRA-1-fine.yaml"
done
mkdir -p "$rt/packages/sub/$u/sjawhar"
printf 'kind: Added\nbody: nested\n' > "$rt/packages/sub/$u/sjawhar/fix-thing.yaml"
printf 'kind: Added\nbody: yml\n' > "$rt/packages/yml/$u/INFRA-1-a.yml"
printf 'not a fragment\n' > "$rt/packages/readme/$u/README.md"
ln -s INFRA-1-fine.yaml "$rt/packages/link/$u/link.yaml"
printf 'kind: Added\nbody: yml\n' > "$rt/packages/two/$u/INFRA-1-a.yml"
printf 'not a fragment\n' > "$rt/packages/two/$u/README.md"
# packages/quiet holds a .changie.yaml and no fragment: a package with nothing to render.
# packages/plain holds a .changie.yaml and one fragment, which only a render reads.
mkdir -p "$rt/packages/quiet" "$rt/packages/plain/$u"
changie_config "$rt/packages/quiet"
changie_config "$rt/packages/plain"
printf 'kind: Added\nbody: plain\n' > "$rt/packages/plain/$u/INFRA-1-plain.yaml"
git -C "$rt" add -A
git -C "$rt" commit -q -m "feat: odd entries"
refuse_notes="$work/fold-refuse.md"
# A changie that fails if it is ever run, first on PATH for the refusals below: neither command
# reaches changie to make them, and fold-check looks for one before it reads anything, so the
# cases say the same thing whether or not the real changie is installed.
mkdir -p "$work/stub-bin"
cat > "$work/stub-bin/changie" <<'STUB'
#!/usr/bin/env bash
echo "the stub changie was run" >&2
exit 1
STUB
chmod +x "$work/stub-bin/changie"
refuse_run() {
  rm -f "$refuse_notes"
  set +e
  out=$(cd "$rt" && PATH="$work/stub-bin:$PATH" "$release_push" "$@" 2>"$work/fold-refuse.err")
  rc=$?
  set -e
  err=$(<"$work/fold-refuse.err")
}
refused='at HEAD: each entry in a package.s \.changes/unreleased/ must be a regular file whose name ends in \.yaml'
for entry in sub/sjawhar yml/INFRA-1-a.yml readme/README.md link/link.yaml; do
  refuse_run fold-notes 1.0.0 "$refuse_notes" "packages/${entry%%/*}" odd-v
  check "fold-notes: packages/${entry%%/*}/$u/${entry#*/} is refused by name, writing no file" \
    "$(is "$rc|$([ -e "$refuse_notes" ] && echo true || echo false)|$(contains "$err" "^::error::release-push\.sh fold-notes: packages/${entry%%/*}/$u/${entry#*/} $refused")" "1|false|true")"
  refuse_run fold-check "packages/${entry%%/*}"
  check "fold-check: packages/${entry%%/*}/$u/${entry#*/} is refused the same way" \
    "$(is "$rc|$(contains "$err" "^::error::release-push\.sh fold-check: packages/${entry%%/*}/$u/${entry#*/} $refused")" "1|true")"
done
refuse_run fold-notes 1.0.0 "$refuse_notes" packages/two odd-v
check "fold-notes: one error names every refused entry of the package, sorted" \
  "$(is "$rc|$(grep -c '^::error::' <<<"$err")|$(contains "$err" "^::error::release-push\.sh fold-notes: packages/two/$u/INFRA-1-a\.yml packages/two/$u/README\.md $refused")" "1|1|true")"
check "fold-notes: that refusal says to move or rename a fragment in one commit with git mv" \
  "$(contains "$err" 'in one commit, with git mv')"
refuse_run fold-check
check "fold-check: no package directory is refused" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push\.sh fold-check: no package directory given')" "1||true")"

refuse_run fold-check packages/quiet
check "fold-check: a package with a .changie.yaml and no fragment at HEAD exits 0, saying nothing" \
  "$(is "$rc|$out|$err" "0||")"
refuse_run fold-check packages/absent
check "fold-check: a directory holding no .changie.yaml at HEAD is refused, naming it" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: packages/absent at HEAD: each holds no \.changie\.yaml to render its fragments with, so it is no package')" "1|true")"
refuse_run fold-check packages/quiet packages/absent packages/missing
check "fold-check: a list with wrong lines names each in one error, and not the package beside them" \
  "$(is "$rc|$(grep -c '^::error::' <<<"$err")|$(contains "$err" '^::error::release-push\.sh fold-check: packages/absent packages/missing at HEAD: ')|$(contains "$err" 'packages/quiet')" "1|1|true|false")"
refuse_run fold-notes 1.0.0 "$refuse_notes" packages/absent odd-v
check "fold-notes: a directory holding no .changie.yaml at HEAD is refused with no fragment in the release, writing no file" \
  "$(is "$rc|$([ -e "$refuse_notes" ] && echo true || echo false)|$(contains "$err" '^::error::release-push\.sh fold-notes: packages/absent holds no \.changie\.yaml at HEAD to render its fragments with$')" "1|false|true")"

# A copy of the tree with no repository, as `git archive` makes: git lists nothing, and each
# command that reads HEAD's tree is refused rather than passing a tree it never read. fold-check
# reads the copy once without a fragment and once with one planted that changie would refuse.
nr="$work/fold-no-repo"
cp -R "$rt" "$nr"
rm -rf "$nr/.git"
no_repo_run() {
  rm -f "$refuse_notes"
  set +e
  out=$(cd "$nr" && GIT_CEILING_DIRECTORIES="$work" PATH="$work/stub-bin:$PATH" "$release_push" "$@" 2>"$work/fold-no-repo.err")
  rc=$?
  set -e
  err=$(<"$work/fold-no-repo.err")
}
for planted in without with; do
  if [ "$planted" = with ]; then
    mkdir -p "$nr/packages/quiet/$u"
    printf 'kind: Fixd\nbody: a kind no configuration lists\n' > "$nr/packages/quiet/$u/INFRA-30-Fixd.yaml"
  fi
  no_repo_run fold-check packages/quiet
  check "fold-check, no repository, $planted a fragment: refused, naming the package it could not list" \
    "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: listing the fragments of packages/quiet at HEAD failed, so none of them was read$')" "1|true")"
done
no_repo_run fold-orphans packages/quiet
check "fold-orphans, no repository: refused, never an exit 0 over files it never read" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-orphans: listing the files HEAD holds under packages/ failed, so none of them was read$')" "1|true")"
no_repo_run fold-notes 1.0.0 "$refuse_notes" packages/quiet odd-v
check "fold-notes, no repository: refused, writing no file" \
  "$(is "$rc|$([ -e "$refuse_notes" ] && echo true || echo false)|$(contains "$err" '^::error::release-push\.sh fold-notes: listing the fragments of packages/quiet at HEAD failed')" "1|false|true")"

# fold-check without changie: one refusal naming the tool, where rendering each fragment to find
# the refusals would report every one of them refused with `changie: command not found` inside
# the message. The command refuses before it runs anything, so an empty PATH costs it nothing;
# $BASH runs the script, which its `/usr/bin/env bash` could not find there.
mkdir -p "$work/no-tools"
set +e
out=$(cd "$rt" && env PATH="$work/no-tools" "$BASH" "$release_push" fold-check packages/sub 2>&1)
rc=$?
set -e
check "fold-check: with no changie on PATH it refuses once, naming the tool and how to install it" \
  "$(is "$rc|$(grep -c '^::error::' <<<"$out")|$(contains "$out" '^::error::release-push\.sh fold-check: changie is not on PATH,.*install-changie')" "1|1|true")"
check "fold-check: that refusal names no fragment" "$(is "$(contains "$out" 'INFRA-1-fine')" false)"

# A stub git, first on PATH, runs the real one, except that a command line matching the glob
# $GIT_FAIL fails as git does in a repository it cannot read; stub sort and mktemp fail when
# $TOOL_FAIL names them. Each read fold-check, fold-orphans, fold-notes and `version` make
# fails in turn and is refused by name, never read as an empty answer or a changie refusal;
# the same stubs failing nothing change nothing.
mkdir -p "$work/git-fail-bin" "$work/tool-fail-bin"
cat > "$work/git-fail-bin/git" <<'GIT'
#!/usr/bin/env bash
if [ -n "${GIT_FAIL:-}" ] && [[ $* == $GIT_FAIL ]]; then
  echo "fatal: the stub git failed: git $*" >&2
  exit 128
fi
exec "$REAL_GIT" "$@"
GIT
chmod +x "$work/git-fail-bin/git"
REAL_GIT=$(command -v git)
export REAL_GIT
for tool in sort mktemp; do
  printf '#!/usr/bin/env bash\nif [ "${TOOL_FAIL:-}" = %s ]; then echo "%s: the stub failed" >&2; exit 1; fi\nexec %q "$@"\n' \
    "$tool" "$tool" "$(command -v "$tool")" > "$work/tool-fail-bin/$tool"
  chmod +x "$work/tool-fail-bin/$tool"
done
fail_run() {
  local dir=$1 git_fail=$2 tool_fail=$3
  shift 3
  set +e
  out=$(cd "$dir" && GIT_FAIL=$git_fail TOOL_FAIL=$tool_fail \
    PATH="$work/git-fail-bin:$work/tool-fail-bin:$work/stub-bin:$PATH" "$release_push" "$@" 2>"$work/fail-run.err")
  rc=$?
  set -e
  err=$(<"$work/fail-run.err")
}
ran_changie() { contains "$err" 'the stub changie was run'; }
fail_run "$rt" 'show *' '' fold-check packages/plain
check "fold-check, git show failing in the render: refused as what failed, naming no fragment refused, changie not run" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: putting packages/plain.s \.changie\.yaml and fragments, as HEAD holds them, where changie renders them failed, so changie did not run$')|$(contains "$err" 'refuses')|$(ran_changie)" "1|true|false|false")"
fail_run "$rt" '' mktemp fold-check packages/plain
check "fold-check, mktemp failing in the render: refused as what failed, changie not run" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: making a directory to render in failed, so changie did not run$')|$(ran_changie)" "1|true|false")"
fail_run "$rt" '' '' fold-check packages/plain
check "fold-check through the stubs failing nothing: the render runs, and the stub changie's refusal names the fragment" \
  "$(is "$rc|$(ran_changie)|$(contains "$err" 'packages/plain/\.changes/unreleased/INFRA-1-plain\.yaml, where changie said: the stub changie was run')" "1|true|true")"
fail_run "$rt" '' sort fold-check packages/two
check "fold-check, sort failing over refused entries: refused naming the sort" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: sorting the entries of packages/two/\.changes/unreleased/ failed$')" "1|true")"
fail_run "$rt" '' sort fold-orphans packages/quiet
check "fold-orphans, sort failing over the unlisted files: refused naming the sort, never an exit 0" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-orphans: sorting the files under packages/ failed$')" "1|true")"
fail_run "$rt" '' '' fold-orphans packages/quiet
check "fold-orphans through the stubs failing nothing: the unlisted files are refused, sorted, as without them" \
  "$(is "$rc|$(contains "$err" "^::error::release-push\.sh fold-orphans: packages/link/$u/INFRA-1-fine\.yaml .* at HEAD: each is under the \.changes/ of a package this command was not given")" "1|true")"
# Whether HEAD holds a package's .changie.yaml is a read too. The glob fails it under either name
# git gives it (a tree listing of the file, or a test of the object), and that failure is refused
# as what failed, never taken for a directory that is no package. A .changie.yaml whose blob git
# cannot read is still one HEAD's tree holds: the render refuses it by name, and nothing tells
# the reader to mend .github/changelog-packages.
config_read='@(ls-tree HEAD -- */.changie.yaml|cat-file -e HEAD:*/.changie.yaml)'
for command in fold-check fold-notes; do
  args=(packages/plain)
  [ "$command" = fold-check ] || args=(1.0.0 "$refuse_notes" packages/plain odd-v)
  fail_run "$rt" "$config_read" '' "$command" "${args[@]}"
  check "$command, the read of whether HEAD holds the .changie.yaml failing: refused as that read, never as no package" \
    "$(is "$rc|$(contains "$err" "^::error::release-push\.sh $command: reading whether HEAD holds packages/plain/\.changie\.yaml failed\$")|$(contains "$err" 'no \.changie\.yaml')" "1|true|false")"
done
mb="$work/fold-missing-blob"
cp -R "$rt" "$mb"
blob=$(git -C "$mb" rev-parse HEAD:packages/plain/.changie.yaml)
rm "$mb/.git/objects/${blob:0:2}/${blob:2}"
for command in fold-check fold-notes; do
  args=(packages/plain)
  [ "$command" = fold-check ] || args=(1.0.0 "$refuse_notes" packages/plain odd-v)
  rm -f "$refuse_notes"
  fail_run "$mb" '' '' "$command" "${args[@]}"
  check "$command, a .changie.yaml whose blob git cannot read: refused as the render's read, never as no package, changie not run" \
    "$(is "$rc|$(contains "$err" "^::error::release-push\.sh $command: putting packages/plain.s \.changie\.yaml and fragments, as HEAD holds them, where changie renders them failed, so changie did not run\$")|$(contains "$err" 'no \.changie\.yaml')|$(ran_changie)" "1|true|false|false")"
done
git_fail_notes="$work/git-fail.md"
git_fail_run() {
  local commit=$1 git_fail=$2
  shift 2
  rm -f "$git_fail_notes"
  git -C "$ft/a" checkout -q --detach "$commit"
  set +e
  out=$(cd "$ft/a" && GIT_FAIL=$git_fail PATH="$work/git-fail-bin:$PATH" "$release_push" "$@" 2>"$work/git-fail.err")
  rc=$?
  set -e
  err=$(<"$work/git-fail.err")
}
for failing in 'ls-tree|ls-tree *|listing the fragments of packages/rel at HEAD failed' \
  'tag|tag *|listing the rel-v\* tags failed' \
  'rev-list|rev-list *|listing the commits HEAD holds that no lower rel-v tag holds failed' \
  'log|--literal-pathspecs log *|reading the commit that added packages/rel/\.changes/unreleased/INFRA-1-another\.yaml failed' \
  'diff-tree|diff-tree *|reading what commit [0-9a-f]* changed failed' \
  'show|show *|putting packages/rel.s \.changie\.yaml and fragments, as HEAD holds them, where changie renders them failed'; do
  label=${failing%%|*} rest=${failing#*|}
  git_fail_run "$c3" "${rest%%|*}" fold-notes 1.11.0 "$git_fail_notes" packages/rel rel-v
  check "fold-notes, git $label failing: refused by name, writing no file" \
    "$(is "$rc|$out|$([ -e "$git_fail_notes" ] && echo true || echo false)|$(contains "$err" "^::error::release-push\.sh fold-notes: ${rest#*|}")" "1||false|true")"
done
for failing in 'tag|tag *|listing the rel-v\* tags on HEAD failed' \
  'rev-parse of HEAD|rev-parse HEAD|reading HEAD failed' \
  'rev-parse of a tag|rev-parse *^{commit}|reading the commit of tag rel-v.* failed'; do
  label=${failing%%|*} rest=${failing#*|}
  git_fail_run "$c2" "${rest%%|*}" version rel-v -- packages/rel/
  check "version, git $label failing: exits 1 printing nothing, never taken for a checkout no attempt tagged" \
    "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh version: ${rest#*|}\$")" "1||true")"
done
git_fail_run "$c2" '' version rel-v -- packages/rel/
check "version through the stub git failing nothing: releases the tag an earlier attempt pushed, as without it" \
  "$(is "$rc|$out" "0|$(printf 'version=1.10.0\ntag=rel-v1.10.0\nskip=false')")"

# The rendering cases need the real changie, which the release build jobs install with
# .github/actions/install-changie. Without it on PATH they are skipped, not counted.
echo
echo "Case: fold-notes renders the changelog entries a release's own commits added"
if command -v changie >/dev/null; then
  notes_run "$c1" 1.9.0 packages/rel rel-v
  check "fold-notes: the first release of a line, with no tag below it, renders the entries it ships" \
    "$(is "$rc|$out|$(contains "$err" "^Wrote $notes_file from 2 fragments\$")" "0|notes=true|true")"
  check "fold-notes: those notes hold that release's entries under their kind, and no later release's" \
    "$(is "$(contains "$notes" '^### Added$')|$(contains "$notes" '^- the first entry$')|$(contains "$notes" '^- another entry$')|$(contains "$notes" 'the second entry')" "true|true|true|false")"
  notes_run "$c2" 1.10.0 packages/rel rel-v
  check "fold-notes: the next release holds its own entry alone, the bump-shaped tag below it bounding the rest" \
    "$(is "$rc|$out|$(contains "$err" "from 1 fragments\$")|$(contains "$notes" '^- the second entry$')|$(contains "$notes" 'the first entry')" "0|notes=true|true|true|false")"
  rm -rf "$ft/a/.git/objects/info/commit-graph" "$ft/a/.git/objects/info/commit-graphs"
  notes_run "$c3" 1.11.0 packages/rel rel-v
  bloom=$(cd "$ft/a" && GIT_TRACE2_PERF=1 git --literal-pathspecs log -1 --format=%H HEAD -- packages/rel/.changie.yaml 2>&1 >/dev/null | grep -c '"definitely_not"' || true)
  check "fold-notes writes HEAD's commit graph with changed-path filters, which a path-limited log then reads" \
    "$(is "$rc|$([ -e "$ft/a/.git/objects/info/commit-graph" ] && echo graph)|$bloom" "0|graph|1")"
  check "fold-notes: a release with no tag of its own yet holds the entries added since the newest release" \
    "$(is "$rc|$(contains "$notes" '^- the third entry$')|$(contains "$notes" 'the second entry')" "0|true|false")"
  check "fold-notes: rel-v1.11.0-rc.1, a name under the prefix that is no release, bounded nothing" \
    "$(is "$(contains "$notes" '^- the third entry$')" true)"
  git_fail_run "$c3" '' fold-notes 1.11.0 "$git_fail_notes" packages/rel rel-v
  check "fold-notes through the stub git failing nothing: renders the same notes, exiting 0" \
    "$(is "$rc|$out|$(cmp -s "$git_fail_notes" "$notes_file" && echo true || echo false)" "0|notes=true|true")"
  notes_run "$c1" 1.10.0 packages/rel rel-v
  check "fold-notes: a release whose commits a lower tag already holds writes no file, prints notes=false and exits 0" \
    "$(is "$rc|$wrote|$out|$(contains "$err" '^No changelog fragment of packages/rel is new in 1\.10\.0; wrote no notes file$')" "0|false|notes=false|true")"
  notes_run "$c3" 1.11.0 packages/empty rel-v
  check "fold-notes: a package holding no fragment at all writes no file, prints notes=false and exits 0" \
    "$(is "$rc|$wrote|$out|$(contains "$err" '^No changelog fragment of packages/empty is new in 1\.11\.0; wrote no notes file$')" "0|false|notes=false|true")"
  # Only HEAD's tree counts: a file the working tree alone holds is in no release.
  printf 'kind: Added\nbody: untracked\n' > "$ft/a/packages/rel/$u/INFRA-9-untracked.yaml"
  notes_run "$c3" 1.11.0 packages/rel rel-v
  rm -f "$ft/a/packages/rel/$u/INFRA-9-untracked.yaml"
  check "fold-notes: a fragment the working tree alone holds is rendered nowhere" \
    "$(is "$rc|$(contains "$notes" 'untracked')" "0|false")"

  # A fragment name holding a glob character is still one file: the commit that added that very
  # file decides which release ships it, never one that added another file the name matches as a
  # pattern. Here INFRA-7-[a].yaml ships in glob-v1.0.0, and INFRA-7-a.yaml, which `[a]` matches
  # as a glob, is added after it and ships in glob-v1.1.0.
  gt="$work/fold-glob"
  mkdir -p "$gt/packages/glob/$u"
  git init -q -b main "$gt"
  identity "$gt"
  changie_config "$gt/packages/glob"
  printf 'kind: Added\nbody: bracketed\n' > "$gt/packages/glob/$u/INFRA-7-[a].yaml"
  git -C "$gt" add -A
  GIT_COMMITTER_DATE=2026-05-01T12:00:00+00:00 git -C "$gt" commit -q -m "feat: bracketed"
  git -C "$gt" tag glob-v1.0.0
  printf 'kind: Added\nbody: plain\n' > "$gt/packages/glob/$u/INFRA-7-a.yaml"
  git -C "$gt" add -A
  GIT_COMMITTER_DATE=2026-05-02T12:00:00+00:00 git -C "$gt" commit -q -m "feat: plain"
  git -C "$gt" tag glob-v1.1.0
  set +e
  out=$(cd "$gt" && "$release_push" fold-notes 1.1.0 "$work/fold-glob.md" packages/glob glob-v 2>&1)
  rc=$?
  set -e
  glob_notes=$(<"$work/fold-glob.md")
  check "fold-notes: a fragment whose name holds a glob character ships in the release of the commit that added that very file" \
    "$(is "$rc|$(contains "$glob_notes" '^- plain$')|$(contains "$glob_notes" 'bracketed')" "0|true|false")"

  # A fragment renamed with git mv keeps the release that first shipped it. Here sjawhar/fix.yaml
  # ships in ren-v1.0.0; a later commit moves it to sjawhar-fix.yaml, and INFRA-8-later.yaml,
  # alike enough to read to git as a copy of it, is added after that and ships in ren-v1.1.0
  # (`git log --follow` would follow that copy and give it the older release).
  nt="$work/fold-rename"
  mkdir -p "$nt/packages/ren/$u/sjawhar"
  git init -q -b main "$nt"
  identity "$nt"
  changie_config "$nt/packages/ren"
  printf 'kind: Fixed\ntime: 2026-06-01T12:00:00Z\nbody: a nested fix\n' > "$nt/packages/ren/$u/sjawhar/fix.yaml"
  git -C "$nt" add -A
  GIT_COMMITTER_DATE=2026-06-01T12:00:00+00:00 git -C "$nt" commit -q -m "fix: nested"
  git -C "$nt" tag ren-v1.0.0
  git -C "$nt" mv "packages/ren/$u/sjawhar/fix.yaml" "packages/ren/$u/sjawhar-fix.yaml"
  GIT_COMMITTER_DATE=2026-06-02T12:00:00+00:00 git -C "$nt" commit -q -m "chore: move the fragment"
  printf 'kind: Fixed\ntime: 2026-06-03T12:00:00Z\nbody: a later fix\n' > "$nt/packages/ren/$u/INFRA-8-later.yaml"
  git -C "$nt" add -A
  GIT_COMMITTER_DATE=2026-06-03T12:00:00+00:00 git -C "$nt" commit -q -m "fix: later"
  git -C "$nt" tag ren-v1.1.0
  set +e
  out=$(cd "$nt" && "$release_push" fold-notes 1.1.0 "$work/fold-rename.md" packages/ren ren-v 2>&1)
  rc=$?
  set -e
  ren_notes=$(<"$work/fold-rename.md")
  check "fold-notes: a fragment renamed with git mv keeps the release that first shipped it, and one alike enough to read as its copy gets its own" \
    "$(is "$rc|$(contains "$ren_notes" '^- a later fix$')|$(contains "$ren_notes" 'a nested fix')" "0|true|false")"

  # A version field past 2^63 is still a plain number, and higher than any shorter one: a tag
  # big-v9223372036854775808.0.0 is no release below 1.0.0, so it bounds nothing, and 1.0.0 ships
  # the fragment its commit holds. Shell arithmetic would wrap the field below zero and drop it.
  bt="$work/fold-big"
  mkdir -p "$bt/packages/big/$u"
  git init -q -b main "$bt"
  identity "$bt"
  changie_config "$bt/packages/big"
  printf 'kind: Added\nbody: under a long tag\n' > "$bt/packages/big/$u/INFRA-9-long.yaml"
  git -C "$bt" add -A
  GIT_COMMITTER_DATE=2026-06-05T12:00:00+00:00 git -C "$bt" commit -q -m "feat: under a long tag"
  git -C "$bt" tag big-v9223372036854775808.0.0
  set +e
  out=$(cd "$bt" && "$release_push" fold-notes 1.0.0 "$work/fold-big.md" packages/big big-v 2>&1)
  rc=$?
  set -e
  check "fold-notes: a tag whose field is past 2^63 is higher than 1.0.0 and bounds nothing below it" \
    "$(is "$rc|$(contains "$out" '^notes=true$')|$(contains "$(cat "$work/fold-big.md" 2>/dev/null)" '^- under a long tag$')" "0|true|true")"

  echo
  echo "Case: fold-notes renders a package with the shipped packages/pi-legion/.changie.yaml"
  # The configurations above are this file's own, minimal ones; this one is the shipped file
  # itself, copied in beside fragments carrying the custom Issue field it requires, so a bad edit
  # to a real .changie.yaml fails here rather than in a release's build job; the harness's target
  # names that file in its data for this copy.
  sc="$work/fold-shipped-config"
  mkdir -p "$sc/packages/shipped/$u"
  git init -q -b main "$sc"
  identity "$sc"
  cp "$script_dir/../../packages/pi-legion/.changie.yaml" "$sc/packages/shipped/.changie.yaml"
  cat > "$sc/packages/shipped/$u/INFRA-20-Added-20260101-120000.yaml" <<'YAML'
kind: Added
body: a plain addition
time: 2026-01-01T12:00:00Z
custom:
  Issue: INFRA-20
YAML
  cat > "$sc/packages/shipped/$u/INFRA-21-Changed-20260101-130000.yaml" <<'YAML'
kind: Changed
body: |-
  a change whose entry runs
  onto a second line

  and a second paragraph
time: 2026-01-01T13:00:00Z
custom:
  Issue: INFRA-21
YAML
  # packages/quiet holds the same configuration and no fragment: a package with nothing to render.
  mkdir -p "$sc/packages/quiet"
  cp "$script_dir/../../packages/pi-legion/.changie.yaml" "$sc/packages/quiet/.changie.yaml"
  git -C "$sc" add -A
  GIT_COMMITTER_DATE=2026-01-02T12:00:00+00:00 git -C "$sc" commit -q -m "feat: two entries"
  git -C "$sc" tag shipped-v3.1.0
  shipped_notes="$work/notes-shipped.md"
  set +e
  out=$(cd "$sc" && "$release_push" fold-notes 3.1.0 "$shipped_notes" packages/shipped shipped-v 2>&1)
  rc=$?
  set -e
  check "the shipped config: fold-notes exits 0, writing the release's notes file" \
    "$(is "$rc|$([ -f "$shipped_notes" ] && echo true || echo false)" "0|true")"
  printf '\n\n### Added\n\n- a plain addition\n\n### Changed\n\n- a change whose entry runs\n  onto a second line\n\n  and a second paragraph' \
    > "$work/shipped-expected.md"
  check "the shipped config: the entries render under their kind, each body line after the first two spaces under the bullet" \
    "$(cmp -s "$work/shipped-expected.md" "$shipped_notes" && echo true || echo false)"

  echo
  echo "Case: fold-check renders every fragment of a pull request's checkout and names what changie refuses"
  # The pull request's gate, over the same repository and the same shipped configuration: after
  # the merge nothing renders a fragment before the release that first ships it, so a fragment
  # changie refuses would fail that release's build job on every run until a fix merges.
  # check_run <package-dir>...: runs fold-check in that repository; leaves rc and out (combined).
  check_run() {
    set +e
    out=$(cd "$sc" && "$release_push" fold-check "$@" 2>&1)
    rc=$?
    set -e
  }
  check_run packages/shipped
  check "fold-check: a checkout whose every fragment renders exits 0, saying nothing" "$(is "$rc|$out" "0|")"
  check_run packages/shipped packages/quiet
  check "fold-check: a package with a .changie.yaml and no fragment, beside one whose fragments render, exits 0 saying nothing" "$(is "$rc|$out" "0|")"
  check_run packages/shipped=shipped-v
  check "fold-check: a tag prefix on the directory is refused: fold-check reads no release line" \
    "$(is "$rc|$(contains "$out" '^::error::release-push\.sh fold-check: package directory packages/shipped=shipped-v is not a relative path')" "1|true")"
  bad="$sc/packages/shipped/$u/INFRA-22-Fixd-20260101-140000.yaml"
  cat > "$bad" <<'YAML'
kind: Fixd
body: a kind the configuration does not list
time: 2026-01-01T14:00:00Z
custom:
  Issue: INFRA-22
YAML
  git -C "$sc" add -A
  GIT_COMMITTER_DATE=2026-01-03T12:00:00+00:00 git -C "$sc" commit -q -m "feat: a kind changie refuses"
  check_run packages/shipped
  check "fold-check: a kind the configuration does not list fails it, with one ::error:: naming that fragment and what changie said" \
    "$(is "$rc|$(grep -c '^::error::' <<<"$out")|$(contains "$out" "packages/shipped/$u/INFRA-22-Fixd-20260101-140000\.yaml, where changie said: .*Fixd")" "1|1|true")"
  check "fold-check: the error names no fragment changie renders" \
    "$(is "$(contains "$out" 'INFRA-20')|$(contains "$out" 'INFRA-21')" "false|false")"
  cat > "$sc/packages/shipped/$u/INFRA-23-Chnged-20260101-150000.yaml" <<'YAML'
kind: Chnged
body: another kind the configuration does not list
time: 2026-01-01T15:00:00Z
custom:
  Issue: INFRA-23
YAML
  git -C "$sc" add -A
  GIT_COMMITTER_DATE=2026-01-04T12:00:00+00:00 git -C "$sc" commit -q -m "feat: a second kind changie refuses"
  check_run packages/shipped
  check "fold-check: both refused fragments are named, each with what changie said, in the one error" \
    "$(is "$rc|$(grep -c '^::error::' <<<"$out")|$(contains "$out" "INFRA-22-Fixd-20260101-140000\.yaml, where changie said: .*Fixd")|$(contains "$out" "INFRA-23-Chnged-20260101-150000\.yaml, where changie said: .*Chnged")" "1|1|true|true")"
  # What fold-check is there to stop: the release that first ships such a fragment fails its own
  # build job, naming it the same way, on every run until a fix merges.
  set +e
  out=$(cd "$sc" && "$release_push" fold-notes 3.2.0 "$work/notes-refused.md" packages/shipped shipped-v 2>&1)
  rc=$?
  set -e
  check "fold-notes: the release that first ships a fragment changie refuses fails, naming each one" \
    "$(is "$rc|$(contains "$out" "^::error::release-push\.sh fold-notes: changie could not render packages/shipped's notes for 3\.2\.0; refused alone: .*INFRA-22-Fixd.*INFRA-23-Chnged.*; changie said: ")" "1|true")"
else
  echo "  SKIP: the cases that render with changie (changie is not on PATH)"
fi

echo
echo "Case: fold-orphans refuses a fragment of a package it was not given"
# The graph-selected fold-orphans check runs over .github/changelog-packages, so a fragment no
# release renders is caught before it reaches main.
# packages/envoy is released under envoy-v; packages/daemon, which has no .changie.yaml, is not.
ot="$work/fold-orphan"
git init -q -b main "$ot"
identity "$ot"
mkdir -p "$ot/packages/envoy/$u" "$ot/packages/daemon/$u"
printf 'kind: Added\nbody: an envoy entry\n' > "$ot/packages/envoy/$u/pr-1-envoy.yaml"
printf 'kind: Added\nbody: a daemon entry\n' > "$ot/packages/daemon/$u/pr-1-daemon.yaml"
git -C "$ot" add -A
GIT_COMMITTER_DATE=2026-07-01T12:00:00+00:00 git -C "$ot" commit -q -m "feat: two fragments"
git -C "$ot" tag envoy-v1.0.0
orphans_run() {
  set +e
  out=$(cd "$ot" && "$release_push" fold-orphans "$@" 2>"$work/fold-orphans.err")
  rc=$?
  set -e
  err=$(<"$work/fold-orphans.err")
}
orphans_run packages/envoy
before_orphans_checks=$FAIL
check "fold-orphans: the daemon's fragment is refused, with one error naming it and nothing on stdout" \
  "$(is "$rc|$out|$(grep -c "^::error::release-push\.sh fold-orphans: packages/daemon/$u/pr-1-daemon\.yaml at HEAD: " <<<"$err")" "1||1")"
check "fold-orphans: that refusal names the directories it was given and says what to do about the file" \
  "$(is "$(contains "$err" 'here packages/envoy,')|$(contains "$err" 'remove it, or give its package a \.changie\.yaml and a CHANGELOG\.md and add it to \.github/changelog-packages$')" "true|true")"
if [ "$FAIL" -gt "$before_orphans_checks" ]; then
  printf '    rc=%s\n    stdout=%q\n    stderr=%q\n' "$rc" "$out" "$err"
fi
git -C "$ot" rm -q "packages/daemon/$u/pr-1-daemon.yaml"
GIT_COMMITTER_DATE=2026-07-02T12:00:00+00:00 git -C "$ot" commit -q -m "chore: remove the daemon fragment"
orphans_run packages/envoy
check "fold-orphans: with the file removed in a commit, it exits 0 saying nothing" "$(is "$rc|$out|$err" "0||")"
mkdir -p "$ot/packages/daemon/$u"
printf 'kind: Added\nbody: uncommitted\n' > "$ot/packages/daemon/$u/pr-2-daemon.yaml"
orphans_run packages/envoy
check "fold-orphans: a file under .changes/ in the working tree alone is not refused" "$(is "$rc|$out|$err" "0||")"
rm -r "$ot/packages/daemon/.changes"
# Anywhere under .changes/, not only in unreleased/: no release reads anything of that package.
mkdir -p "$ot/packages/daemon/.changes"
printf 'A header\n' > "$ot/packages/daemon/.changes/header.tpl.md"
git -C "$ot" add -A
GIT_COMMITTER_DATE=2026-07-03T12:00:00+00:00 git -C "$ot" commit -q -m "chore: a daemon .changes file"
orphans_run packages/envoy
check "fold-orphans: a file under .changes/ outside unreleased/ is refused too" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh fold-orphans: packages/daemon/\.changes/header\.tpl\.md at HEAD: ")" "1||true")"
orphans_run
check "fold-orphans: no package directory is refused" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push\.sh fold-orphans: no package directory given')" "1||true")"

echo
echo "Case: release-envoy-listener.yaml's 'Determine latest' reads only buildx's own missing-tag line as no image"
# The step's image_digest asks `docker buildx imagetools inspect` for <image>:<tag> and reads a
# refusal as "no such image" only when buildx's last line is the one it prints for a tag the
# registry does not hold: `ERROR: <image>:<tag>: not found` (buildx v0.38.1, for a missing tag of
# ghcr.io/cybermonklabs/legion/envoy and for a missing package alike, measured 2026-11-21). Any
# other refusal ends the step: the job holds release credentials and moves `latest`, so a read it
# could not make must not read as an image that is not there. Driven 2026-11-21 with buildx v0.38.1
# against a local registry: a 404 for the tag prints that line; a 500 or a 503 prints
# `unexpected status from HEAD request to <url>: 500 Internal Server Error` and never the body,
# though the body said "not found" or "manifest unknown"; and a token endpoint answering 404 prints
# `failed to authorize: failed to fetch anonymous token: unexpected status from GET request to
# <url>: 404 Not Found`, which the step's earlier `grep -Eqi 'manifest unknown|name unknown|not
# found'` read as no image. The function is read out of the step's own `run:` text and run with a
# stand-in docker, under `bash -e`: release-envoy-listener.yaml names no shell for the step, nor a
# `defaults.run.shell`, so that is the shell GitHub runs it with.
listener_workflow="$script_dir/../workflows/release-envoy-listener.yaml"
latest_step=$(workflow="$listener_workflow" workflow_step_run release_publish "Determine latest")
image_digest_fn=$(awk '/^image_digest\(\) \{$/ { on = 1 } on { print } on && /^\}$/ { exit }' <<<"$latest_step")
check "the step defines image_digest" "$(contains "$image_digest_fn" '^image_digest() {$')"
mkdir -p "$work/buildx-bin"
cat > "$work/buildx-bin/docker" <<'SH'
#!/usr/bin/env bash
# `docker buildx imagetools inspect ... <ref>`, answered from BUILDX_ANSWER: `digest:<digest>`
# prints the digest; `err:<text>` prints the text on stderr and exits 1, as buildx refuses.
case $BUILDX_ANSWER in
  digest:*) echo "${BUILDX_ANSWER#digest:}" ;;
  err:*) printf '%s\n' "${BUILDX_ANSWER#err:}" >&2; exit 1 ;;
esac
SH
chmod +x "$work/buildx-bin/docker"
latest_read() {
  set +e
  out=$(PATH="$work/buildx-bin:$PATH" IMAGE=ghcr.io/example/repo/envoy BUILDX_ANSWER="$1" \
    bash -e -c "$image_digest_fn"'
if image_digest latest; then echo "found $IMAGE_DIGEST"; else echo "no latest image"; fi' 2>&1)
  rc=$?
  set -e
}
latest_read "digest:sha256:$(printf 'e%.0s' $(seq 64))"
check "an image there: its digest" "$(is "$rc|$out" "0|found sha256:$(printf 'e%.0s' $(seq 64))")"
latest_read "err:ERROR: ghcr.io/example/repo/envoy:latest: not found"
check "buildx's missing-tag line: no latest image, and the step goes on" "$(is "$rc|$out" "0|no latest image")"
latest_read "err:ERROR: failed to authorize: failed to fetch anonymous token: unexpected status from GET request to https://ghcr.io/token?scope=repository%3Aexample%2Frepo%2Fenvoy%3Apull: 404 Not Found"
check "a refusal quoting another request's 404: the step fails, showing buildx's words" \
  "$(is "$rc|$(contains "$out" '^no latest image$')|$(contains "$out" '404 Not Found$')" "1|false|true")"
latest_read "err:ERROR: ghcr.io/example/repo/envoy:sha-1: not found"
check "the missing-tag line of another reference is no answer about this one" \
  "$(is "$rc|$(contains "$out" '^no latest image$')" "1|false")"

echo
echo "Case: the version tag steps and the index step read what they wrote again until the registry shows it"
# release-envoy-listener.yaml's 'Tag the Envoy image with the release version' and release.yaml's
# 'Tag the worker image with the legion version' write the version tag with `docker buildx
# imagetools create` and read it back, failing unless it names the digest they tagged; the index
# step the three index jobs of release-envoy-listener.yaml share writes the index and reads it
# back by its digest. A registry can answer "not found", or the digest a tag named before, for a
# moment after it writes a reference, so each step reads up to six times, with waits of 1, 2, 4,
# 8 and 16 seconds between the reads, fails unless one of them shows what it wrote, and writes
# once. Each step's `run:` is read out of its workflow by name and run under `bash -e`, as GitHub
# runs it, with a stand-in docker whose reads answer the case's list in order and refuse a read of
# any reference but the one the step wrote, a stand-in gh for the Envoy step's attestation check,
# and a stand-in sleep that waits for nothing and logs each wait. buildx's words for a reference
# the registry does not hold are the ones the 'Determine latest' case above records.
mkdir -p "$work/readback-bin"
cat > "$work/readback-bin/docker" <<'SH'
#!/usr/bin/env bash
# `docker buildx imagetools create …` writes, putting READBACK_INDEX in its --metadata-file where
# one is given. `docker buildx imagetools inspect …` refuses any arguments but READBACK_READ, and
# answers the next line of $READBACK_DIR/answers, the last one again once they run out:
# `digest:<digest>` prints the digest; `err:<text>` prints the text on stderr and exits 1, as
# buildx refuses; any other line is refused.
printf '%s\n' "$*" >> "$READBACK_DIR/calls"
[ "$1 $2" = "buildx imagetools" ] || { echo "unexpected docker call: $*" >&2; exit 3; }
case $3 in
  create)
    shift 3
    while [ $# -gt 1 ]; do
      [ "$1" != --metadata-file ] || printf '{"containerimage.descriptor":{"digest":"%s"}}\n' "$READBACK_INDEX" > "$2"
      shift
    done
    ;;
  inspect)
    [ "${*:4}" = "$READBACK_READ" ] || { echo "unexpected read: ${*:4}" >&2; exit 3; }
    reads=$(grep -c '^buildx imagetools inspect' "$READBACK_DIR/calls")
    answers=$(wc -l < "$READBACK_DIR/answers")
    answer=$(sed -n "$((reads < answers ? reads : answers))p" "$READBACK_DIR/answers")
    case $answer in
      digest:*) echo "${answer#digest:}" ;;
      err:*) printf '%s\n' "${answer#err:}" >&2; exit 1 ;;
      *) echo "unknown answer: $answer" >&2; exit 3 ;;
    esac
    ;;
  *) echo "unexpected docker call: $*" >&2; exit 3 ;;
esac
SH
cat > "$work/readback-bin/gh" <<'SH'
#!/usr/bin/env bash
[ "$1 $2" = "attestation verify" ] || { echo "unexpected gh call: $*" >&2; exit 3; }
SH
cat > "$work/readback-bin/sleep" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$1" >> "$READBACK_DIR/sleeps"
SH
chmod +x "$work/readback-bin/docker" "$work/readback-bin/gh" "$work/readback-bin/sleep"
readback_image=ghcr.io/example/repo/envoy
readback_digest=sha256:$(printf '4%.0s' $(seq 64))
readback_other=sha256:$(printf '5%.0s' $(seq 64))
# readback_run <step body> <read> <answer>...: that body under `bash -e` with the environment its
# job gives it, the stand-ins first on PATH and the stand-in docker's reads, of <read> alone,
# answering the <answer>s in order; leaves rc, out (combined), writes (how many `imagetools create`
# it ran) and sleeps (each wait, a space after each).
readback_run() {
  local body=$1 read=$2 dir="$work/readback"
  shift 2
  rm -rf "$dir"
  mkdir -p "$dir/temp/digests"
  touch "$dir/temp/digests/$(printf '6%.0s' $(seq 64))" "$dir/temp/digests/$(printf '7%.0s' $(seq 64))"
  printf '%s\n' "$@" > "$dir/answers"
  : > "$dir/calls"
  : > "$dir/sleeps"
  set +e
  out=$(cd "$dir" && env GITHUB_REPOSITORY=example/repo GITHUB_SERVER_URL=https://github.com \
    GITHUB_SHA=8888888888888888888888888888888888888888 SHA=8888888888888888888888888888888888888888 \
    GITHUB_OUTPUT="$dir/output" RUNNER_TEMP="$dir/temp" IMAGE="$readback_image" \
    DIGEST="$readback_digest" VERSION=1.2.3 READBACK_DIR="$dir" READBACK_INDEX="$readback_digest" \
    READBACK_READ="$read" \
    PATH="$work/readback-bin:$PATH" bash -e -c "$body" 2>&1)
  rc=$?
  set -e
  writes=$(grep -c '^buildx imagetools create' "$dir/calls" || true)
  sleeps=$(tr '\n' ' ' < "$dir/sleeps")
}
tag_read="--format {{.Manifest.Digest}} $readback_image:1.2.3"
tag_missing="err:ERROR: $readback_image:1.2.3: not found"
for tag_step in \
  "release-envoy-listener.yaml|release_publish|Tag the Envoy image with the release version" \
  "release.yaml|worker_image_release|Tag the worker image with the legion version"; do
  IFS='|' read -r file job name <<<"$tag_step"
  body=$(workflow="$script_dir/../workflows/$file" workflow_step_run "$job" "$name")
  check "$file's '$name' step writes the version tag" \
    "$(contains "$body" 'docker buildx imagetools create --prefer-index=false --tag "\$IMAGE:\$VERSION" "\$IMAGE@\$DIGEST"')"
  readback_run "$body" "$tag_read" "digest:$readback_digest"
  check "  a tag the first read finds: exit 0 after one write and no wait" \
    "$(is "$rc|$writes|$sleeps|$(contains "$out" "^$readback_image:1\.2\.3 names $readback_digest$")" "0|1||true")"
  readback_run "$body" "$tag_read" "$tag_missing" "digest:$readback_digest"
  check "  a tag the first read does not find: read again after a second and not written again, exit 0" \
    "$(is "$rc|$writes|$sleeps|$(contains "$out" "^$readback_image:1\.2\.3 names $readback_digest$")" "0|1|1 |true")"
  readback_run "$body" "$tag_read" "digest:$readback_other" "digest:$readback_digest"
  check "  a tag the first read finds at the digest it named before: read again after a second, exit 0" \
    "$(is "$rc|$writes|$sleeps|$(contains "$out" "^$readback_image:1\.2\.3 names $readback_other yet; reading it again in 1s$")" \
      "0|1|1 |true")"
  readback_run "$body" "$tag_read" "$tag_missing" "$tag_missing" "$tag_missing" "$tag_missing" \
    "$tag_missing" "digest:$readback_digest"
  check "  a tag the sixth read finds: exit 0 after waits of 1, 2, 4, 8 and 16 seconds" \
    "$(is "$rc|$writes|$sleeps" "0|1|1 2 4 8 16 ")"
  readback_run "$body" "$tag_read" "$tag_missing"
  check "  a tag no read finds: exit 1 after those waits, naming the tag beside buildx's words" \
    "$(is "$rc|$sleeps|$(contains "$out" "^::error::$readback_image:1\.2\.3 names nothing buildx could read (its words are above), not $readback_digest, ")|$(contains "$out" "^ERROR: $readback_image:1\.2\.3: not found$")" \
      "1|1 2 4 8 16 |true|true")"
  readback_run "$body" "$tag_read" "digest:$readback_other"
  check "  a tag that names another digest at every read: exit 1 after those waits, naming that digest" \
    "$(is "$rc|$sleeps|$(contains "$out" "^::error::$readback_image:1\.2\.3 names $readback_other, not $readback_digest, ")" \
      "1|1 2 4 8 16 |true")"
done
index_body=$(workflow="$listener_workflow" workflow_step_run image_index "Create the image index")
index_read="$readback_image@$readback_digest"
index_missing="err:ERROR: $readback_image@$readback_digest: not found"
check "release-envoy-listener.yaml's index step writes the index" \
  "$(contains "$index_body" 'docker buildx imagetools create --metadata-file')"
readback_run "$index_body" "$index_read" "digest:$readback_digest"
check "  an index the first read finds: exit 0 after one write and no wait, its digest the step's output" \
  "$(is "$rc|$writes|$sleeps|$(<"$work/readback/output")" "0|1||digest=$readback_digest")"
readback_run "$index_body" "$index_read" "$index_missing" "digest:$readback_digest"
check "  an index the first read does not find: read again after a second and not written again, exit 0" \
  "$(is "$rc|$writes|$sleeps" "0|1|1 ")"
readback_run "$index_body" "$index_read" "$index_missing"
check "  an index no read finds: exit 1 after waits of 1, 2, 4, 8 and 16 seconds, naming it" \
  "$(is "$rc|$sleeps|$(contains "$out" "^::error::buildx could not read $readback_image@$readback_digest, the index this step pushed")" \
    "1|1 2 4 8 16 |true")"

summary "release-push.sh version, tagged, tag, pair-version, release, add-asset, release-gaps, release-section, aws-provider-decision, aws-provider-notes, push-tag, push-pin, pin-commit, the leak guard over all eight of their writes to GitHub, check-built, extract-built, handed, hand-over, plugin-pair, legion-targets, legion-assets, no-credential, fold-notes, fold-check and fold-orphans, release.yaml's hand-over, plugin pair, legion archive check and worker_image_release steps and attestation gate, go-release-notices.sh's legion read, its checks of the built release binaries and its notices writes, the image read of release-envoy-listener.yaml's Determine latest step, and the read-back of the two version tag steps and the index step"
