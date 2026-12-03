#!/usr/bin/env bash
# The daemon boot qualification of the newest Legion release's worker image, which release.yaml's
# daemon_boot job runs through .github/workflows/daemon-boot.yaml. .github/ci-notes/daemon-boot.md
# says why each rule is as it is; this header says what each command does. Every command runs at
# the root of a checkout of this repository.
#
#   recipe     print the recipe digest: the SHA-256 of the "<SHA-256>  <path>" lines sha256sum
#              prints for the files .github/daemon-boot-recipe.json lists, in the list's order. The
#              list names itself first; every path it names is a file git tracks, named once.
#   name <ref> <source> <recipe>
#              print the result's name: legion-daemon-boot-v1- and the SHA-256 of the four lines
#              "legion-daemon-boot/v1", "image <ref>", "source <source>" and "recipe <recipe>",
#              each ended by a line feed. A reader that knows the three values computes the name
#              and looks the result up by it.
#   select     print the selection as key=value lines for $GITHUB_OUTPUT: qualify, why, ref,
#              source, release, recipe and name. The release is the newest legion-v<X.Y.Z> tag, of
#              the newest 30, whose GitHub release is published, neither a draft nor a prerelease,
#              as the pin mover reads it; its commit must be in $GITHUB_SHA's history. Its body's
#              "## Worker image" section names at most one image of this repository's worker
#              image (none: nothing qualifies yet). That image qualifies, at the release's commit
#              and under the recipe of $GITHUB_SHA, unless a result of its name is in place: an
#              unexpired artifact of a run of release.yaml on main whose "daemon_boot / boot" job
#              succeeded and was running when the artifact was made. A release read that fails is
#              UNKNOWN and fails the command; a read of the results that fails is UNKNOWN, and the
#              image qualifies.
#   modules    fill the Go module cache with what the boot driver's offline build at $SOURCE reads.
#   boot <evidence>
#              run scripts/e2e/test-daemon-image-boot.sh on $REF, its driver built from $SOURCE,
#              for each case the recipe names, each case's evidence in <evidence>/<case>; exit 1
#              when any case's expectation did not hold.
#   result <evidence> <out>
#              check each case's evidence against $REF, $SOURCE, $RECIPE and $NAME and the run
#              against release.yaml on main. When every check holds, write <out> (result.json, and
#              each case's observations.json and verdict.json under <out>/<case>) and print
#              name=$NAME. When any fails, write nothing and exit 1.
#   failed <evidence>
#              name the image and each case's failed stage: a Markdown list on stdout, for the job
#              summary, and one ::error:: line per case on stderr.
#
# select reads GITHUB_REPOSITORY and GITHUB_SHA and reaches GitHub with gh through gh-read.sh
# (GH_TOKEN, JOB_TIMEOUT_MINUTES). modules, boot, result and failed read the selection: REF,
# SOURCE, RELEASE, RECIPE and NAME. result also reads the run's GITHUB_* variables, ImageOS and
# ImageVersion, and the versions docker and go print, for the record.
# Exit 0: done. Exit 1: refused or failed, named on stderr. Exit 2: a usage error.
#
# Run from the root of a checkout: .github/scripts/daemon-boot.sh <command> [<argument>...]
# .github/scripts/daemon-boot.test.sh is its test; CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

scripts=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
command=${1:-}
[ $# -eq 0 ] || shift

RECIPE_LIST=.github/daemon-boot-recipe.json
RECIPE_SCHEMA=legion-daemon-boot-recipe/v1
RESULT_SCHEMA=legion-daemon-boot-result/v1
NAME_HEADER=legion-daemon-boot/v1
NAME_PREFIX=legion-daemon-boot-v1-
RELEASE_WORKFLOW=.github/workflows/release.yaml
BOOT_JOB='daemon_boot / boot'
FIXTURE=scripts/e2e/test-daemon-image-boot.sh
VERDICT=scripts/e2e/lib/image-boot-verdict.jq
# The files the boot script hashes into its own out/recipe.sha256. The recipe lists each, and a
# boot's evidence must hash each to the bytes the checkout holds.
FIXTURE_HASHED=(
  packages/daemon/internal/daemon/image_boot_fixture_live_test.go
  scripts/e2e/lib/image-boot-agent.py
  scripts/e2e/test-daemon-image-boot.sh
  scripts/e2e/lib/image-boot-verdict.jq
)
# What a result does not prove, written into each one.
LIMITS='One start of the image by digest in an internal Docker network of a GitHub-hosted runner, on synthetic durable state, with a scripted agent and local stand-ins for Dispatch, Envoy and the GitHub API. It proves nothing of Kubernetes, production credentials, production configuration, production state or production load.'

REF_RE='^[a-z0-9][a-z0-9./_-]*@sha256:[0-9a-f]{64}$'
COMMIT_RE='^[0-9a-f]{40}$'
SHA256_RE='^[0-9a-f]{64}$'
RELEASE_RE='^legion-v[0-9]+\.[0-9]+\.[0-9]+$'
NAME_RE='^legion-daemon-boot-v1-[0-9a-f]{64}$'
PATH_RE='^(\.github/)?[A-Za-z0-9_][A-Za-z0-9._/-]*$'
REPOSITORY_RE='^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$'
TIME_RE='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$'

fail() {
  echo "::error::daemon-boot.sh $command: $*" >&2
  exit 1
}
usage() {
  echo "::error::daemon-boot.sh: $*; usage: daemon-boot.sh recipe | name <ref> <source> <recipe> | select | modules | boot <evidence> | result <evidence> <out> | failed <evidence>" >&2
  exit 2
}

# recipe_read: recipe_files and recipe_cases, the recipe list's two lists, each checked.
recipe_read() {
  local listed cases file seen=' '
  [ -f "$RECIPE_LIST" ] || fail "$RECIPE_LIST is not in $(pwd), which is then no checkout this script reads"
  jq -e --arg schema "$RECIPE_SCHEMA" '.schema == $schema' "$RECIPE_LIST" > /dev/null 2>&1 ||
    fail "$RECIPE_LIST is no JSON object of schema $RECIPE_SCHEMA"
  listed=$(jq -r '.files | if type == "array" and length > 0 and all(.[]; type == "string") then .[] else error("files") end' "$RECIPE_LIST" 2> /dev/null) ||
    fail "$RECIPE_LIST's files is not a list of paths"
  cases=$(jq -r '.cases | if type == "array" and length > 0 and all(.[]; type == "string") then .[] else error("cases") end' "$RECIPE_LIST" 2> /dev/null) ||
    fail "$RECIPE_LIST's cases is not a list of case names"
  mapfile -t recipe_files <<< "$listed"
  mapfile -t recipe_cases <<< "$cases"
  [ "${recipe_files[0]}" = "$RECIPE_LIST" ] || fail "$RECIPE_LIST names ${recipe_files[0]} first, not itself"
  for file in "${recipe_files[@]}"; do
    [[ $file =~ $PATH_RE && $file != *..* ]] || fail "$RECIPE_LIST names '$file', which is no plain path from the checkout's root"
    [[ $seen != *" $file "* ]] || fail "$RECIPE_LIST names $file twice"
    seen+="$file "
    git ls-files --error-unmatch -- "$file" > /dev/null 2>&1 || fail "$RECIPE_LIST names $file, which git does not track here"
    if [ ! -f "$file" ] || [ -L "$file" ]; then
      fail "$RECIPE_LIST names $file, which is no regular file here"
    fi
  done
  for file in "${FIXTURE_HASHED[@]}"; do
    [[ $seen == *" $file "* ]] || fail "$RECIPE_LIST leaves out $file, which the boot script hashes as part of itself"
  done
  seen=' '
  for file in "${recipe_cases[@]}"; do
    [[ $file =~ ^[a-z0-9][a-z0-9-]*$ ]] || fail "$RECIPE_LIST names the case '$file', which is no case name"
    [[ $seen != *" $file "* ]] || fail "$RECIPE_LIST names the case $file twice"
    seen+="$file "
  done
}

# recipe_digest: prints the recipe digest of the checkout.
recipe_digest() {
  local lines
  recipe_read
  lines=$(sha256sum -- "${recipe_files[@]}") || fail "sha256sum could not read the recipe's files"
  printf '%s\n' "$lines" | sha256sum | cut -c1-64
}

# name_of <ref> <source> <recipe>: prints the result's name.
name_of() {
  local key
  [[ $1 =~ $REF_RE ]] || fail "'$1' is no image named by digest, <repository>@sha256:<64 hex>"
  [[ $2 =~ $COMMIT_RE ]] || fail "'$2' is no full commit"
  [[ $3 =~ $SHA256_RE ]] || fail "'$3' is no recipe digest"
  key=$(printf '%s\nimage %s\nsource %s\nrecipe %s\n' "$NAME_HEADER" "$1" "$2" "$3" | sha256sum | cut -c1-64)
  printf '%s%s\n' "$NAME_PREFIX" "$key"
}

# epoch <time>: the seconds since the epoch of a time GitHub writes, 2026-11-30T12:00:00Z.
epoch() { date -u -d "$1" +%s; }

# result_in_place <repository> <name>: returns 0 when a result of that name is in place (its run
# in in_place_run), 1 when none is, and 2 when GitHub's answers cannot tell (in_place_why says
# which answer). Calls no fail, so its caller decides what an answer it cannot read means.
result_in_place() {
  local repository=$1 name=$2 artifacts run created about jobs started completed made from to
  in_place_run='' in_place_why=''
  if ! artifacts=$(gh_read gh api "repos/$repository/actions/artifacts?name=$name&per_page=100" \
    --jq '(if .total_count > 100 then error("more than 100 artifacts") else empty end),
          (.artifacts[] | select(.expired == false and .workflow_run.head_branch == "main")
           | [(.workflow_run.id | tostring), .created_at] | @tsv)' < /dev/null); then
    in_place_why="gh could not list the artifacts named $name"
    return 2
  fi
  while IFS=$'\t' read -r run created; do
    [ -n "$run" ] || continue
    if ! [[ $run =~ ^[1-9][0-9]*$ && $created =~ $TIME_RE ]]; then
      in_place_why="an artifact named $name names run '$run' and creation time '$created'"
      return 2
    fi
    if ! about=$(gh_read gh api "repos/$repository/actions/runs/$run" \
      --jq '[.path, .head_branch, .repository.full_name, .head_repository.full_name, .event] | @tsv' < /dev/null); then
      in_place_why="gh could not read run $run"
      return 2
    fi
    case "$about" in
      "$RELEASE_WORKFLOW"$'\t'main$'\t'"$repository"$'\t'"$repository"$'\t'push | \
      "$RELEASE_WORKFLOW"$'\t'main$'\t'"$repository"$'\t'"$repository"$'\t'workflow_dispatch) ;;
      *) continue ;;
    esac
    if ! jobs=$(gh_read gh api "repos/$repository/actions/runs/$run/jobs?filter=all&per_page=100" \
      --jq "(if .total_count > 100 then error(\"more than 100 jobs\") else empty end),
            (.jobs[] | select(.name == \"$BOOT_JOB\" and .conclusion == \"success\") | [.started_at, .completed_at] | @tsv)" \
      < /dev/null); then
      in_place_why="gh could not list the jobs of run $run"
      return 2
    fi
    made=$(epoch "$created") || { in_place_why="date could not read $created"; return 2; }
    while IFS=$'\t' read -r started completed; do
      [ -n "$started" ] || continue
      if ! [[ $started =~ $TIME_RE && $completed =~ $TIME_RE ]]; then
        in_place_why="run $run's $BOOT_JOB job ran from '$started' to '$completed'"
        return 2
      fi
      if ! from=$(epoch "$started") || ! to=$(epoch "$completed"); then
        in_place_why="date could not read run $run's job times"
        return 2
      fi
      if [ "$from" -le "$made" ] && [ "$made" -le "$to" ]; then
        in_place_run=$run
        return 0
      fi
    done <<< "$jobs"
  done <<< "$artifacts"
  return 1
}

select_release() {
  local repository head image recipe tags tag answer state commit='' body='' release='' n=0 named count
  local ref='' name='' qualify why found=0 work
  [[ ${GITHUB_REPOSITORY:-} =~ $REPOSITORY_RE ]] || fail "GITHUB_REPOSITORY is '${GITHUB_REPOSITORY:-}', not <owner>/<name>"
  [[ ${GITHUB_SHA:-} =~ $COMMIT_RE ]] || fail "GITHUB_SHA is '${GITHUB_SHA:-}', not a full commit"
  repository=$GITHUB_REPOSITORY head=$GITHUB_SHA
  image=$("$scripts/repo-paths.sh" worker_image) || fail "repo-paths.sh could not derive $repository's worker image"
  recipe=$(recipe_digest)
  # shellcheck source=.github/scripts/gh-read.sh
  source "$scripts/gh-read.sh"
  work=$(mktemp -d)
  # shellcheck disable=SC2064 # the directory is this call's own, fixed now
  trap "rm -rf '$work'" EXIT
  tags=$(git tag --list 'legion-v*' --sort=-v:refname) || fail "git could not list the legion-v tags"
  while IFS= read -r tag; do
    [[ $tag =~ $RELEASE_RE ]] || continue
    n=$((n + 1))
    [ "$n" -le 30 ] || break
    if ! answer=$(gh_wait_reset --stderr "$work/stderr" gh api "repos/$repository/releases/tags/$tag" \
      --jq '[.draft, .prerelease, (.body // "")] | @json' < /dev/null); then
      grep -q 'HTTP 404' "$work/stderr" ||
        fail "UNKNOWN: gh could not read the release $tag of $repository, so the newest release cannot be told: $(tr '\n' ' ' < "$work/stderr")"
      continue
    fi
    state=$(jq -r '.[0:2] | map(tostring) | join(" ")' <<< "$answer") ||
      fail "UNKNOWN: the release $tag of $repository answered no draft and prerelease state"
    [ "$state" = "false false" ] || continue
    commit=$(git rev-parse --verify --quiet "$tag^{commit}") || fail "git could not read the commit of $tag"
    git merge-base --is-ancestor "$commit" "$head" ||
      fail "the newest release $tag names the commit $commit, which is not in the history of $head: a pin names a build of main alone"
    body=$(jq -r '.[2]' <<< "$answer")
    release=$tag
    break
  done <<< "$tags"
  [ -n "$release" ] || fail "none of the newest 30 legion-v<X.Y.Z> tags is a published release, neither a draft nor a prerelease"

  # The first "## Worker image" section, to the next "## " heading, as the pin mover reads it. awk
  # reads the whole body rather than leaving at that heading, so the writer before it never loses
  # its pipe.
  named=$(tr -d '\r' <<< "$body" |
    awk '/^## Worker image[[:space:]]*$/ { if (!done) on = 1; next } /^## / { if (on) done = 1; on = 0 } on { print }' |
    { grep -o -E "${image//./\\.}@sha256:[0-9a-f]{64}" || true; } | sort -u)
  count=0
  [ -z "$named" ] || count=$(grep -c . <<< "$named")
  case $count in
    0)
      qualify=false
      why="the newest release $release names no worker image of $image under \"## Worker image\" yet, so nothing qualifies until it does"
      ;;
    1)
      ref=$named
      name=$(name_of "$ref" "$commit" "$recipe")
      result_in_place "$repository" "$name" || found=$?
      case $found in
        0)
          qualify=false
          why="$name already holds a boot result of $ref at $commit under the recipe $recipe, from run $in_place_run"
          ;;
        1)
          qualify=true
          why="no boot result of $ref at $commit ($release) under the recipe $recipe is in place"
          ;;
        *)
          qualify=true
          why="UNKNOWN whether a boot result of $ref at $commit under the recipe $recipe is in place ($in_place_why), so it boots"
          echo "::warning::daemon-boot.sh select: $why" >&2
          ;;
      esac
      ;;
    *)
      fail "the newest release $release names more than one worker image of $image under \"## Worker image\": $(tr '\n' ' ' <<< "$named")"
      ;;
  esac
  printf 'qualify=%s\nwhy=%s\nref=%s\nsource=%s\nrelease=%s\nrecipe=%s\nname=%s\n' \
    "$qualify" "$why" "$ref" "$commit" "$release" "$recipe" "$name"
  echo "::notice::daemon-boot.sh select: qualify=$qualify: $why" >&2
}

# check_selection: REF, SOURCE, RELEASE, RECIPE and NAME, as select printed them.
check_selection() {
  [[ ${REF:-} =~ $REF_RE ]] || fail "REF is '${REF:-}', not an image named by digest"
  [[ ${SOURCE:-} =~ $COMMIT_RE ]] || fail "SOURCE is '${SOURCE:-}', not a full commit"
  [[ ${RELEASE:-} =~ $RELEASE_RE ]] || fail "RELEASE is '${RELEASE:-}', not legion-v<X.Y.Z>"
  [[ ${RECIPE:-} =~ $SHA256_RE ]] || fail "RECIPE is '${RECIPE:-}', not a recipe digest"
  [[ ${NAME:-} =~ $NAME_RE ]] || fail "NAME is '${NAME:-}', not a result's name"
}

# check_run: the run is a run of release.yaml on main, and this job is daemon-boot.yaml's boot.
check_run() {
  [[ ${GITHUB_REPOSITORY:-} =~ $REPOSITORY_RE ]] || fail "GITHUB_REPOSITORY is '${GITHUB_REPOSITORY:-}', not <owner>/<name>"
  [ "${GITHUB_REF:-}" = refs/heads/main ] ||
    fail "the run is on '${GITHUB_REF:-}', not refs/heads/main: only a run on main writes a boot result"
  [ "${GITHUB_WORKFLOW_REF:-}" = "$GITHUB_REPOSITORY/$RELEASE_WORKFLOW@refs/heads/main" ] ||
    fail "the run's workflow is '${GITHUB_WORKFLOW_REF:-}', not $GITHUB_REPOSITORY/$RELEASE_WORKFLOW@refs/heads/main"
  [[ ${GITHUB_WORKFLOW_SHA:-} =~ $COMMIT_RE ]] || fail "GITHUB_WORKFLOW_SHA is '${GITHUB_WORKFLOW_SHA:-}', not a full commit"
  [[ ${GITHUB_SHA:-} =~ $COMMIT_RE ]] || fail "GITHUB_SHA is '${GITHUB_SHA:-}', not a full commit"
  [[ ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]*$ ]] || fail "GITHUB_RUN_ID is '${GITHUB_RUN_ID:-}', not a run id"
  [[ ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]*$ ]] || fail "GITHUB_RUN_ATTEMPT is '${GITHUB_RUN_ATTEMPT:-}', not an attempt"
  case ${GITHUB_EVENT_NAME:-} in
    push | workflow_dispatch) ;;
    *) fail "the run's event is '${GITHUB_EVENT_NAME:-}', not a push or a workflow_dispatch of main" ;;
  esac
  [ "${GITHUB_JOB:-}" = boot ] || fail "the job is '${GITHUB_JOB:-}', not daemon-boot.yaml's boot"
}

fill_modules() {
  local dir
  [[ ${SOURCE:-} =~ $COMMIT_RE ]] || fail "SOURCE is '${SOURCE:-}', not a full commit"
  dir=$(mktemp -d)
  git archive --format=tar "$SOURCE" go.work go.work.sum packages/daemon packages/envoy | tar -x -C "$dir" ||
    fail "git could not archive the boot driver's source at $SOURCE"
  cp packages/daemon/internal/daemon/image_boot_fixture_live_test.go "$dir/packages/daemon/internal/daemon/"
  # The packages the boot script's offline go test -c -tags e2e ./internal/daemon compiles, in the
  # environment it compiles them in, so every module they read is in the cache before it runs.
  CGO_ENABLED=0 GOTOOLCHAIN=local go -C "$dir/packages/daemon" list -deps -test -tags e2e ./internal/daemon > /dev/null ||
    fail "go could not load the boot driver's packages at $SOURCE"
  rm -rf "$dir"
}

boot_cases() {
  local root=$1 status=0 case
  check_selection
  recipe_read
  mkdir -p "$root"
  for case in "${recipe_cases[@]}"; do
    echo "== $case of $REF, its driver built from $SOURCE"
    LEGION_BOOT_IMAGE="$REF" LEGION_BOOT_SOURCE="$SOURCE" LEGION_BOOT_EVIDENCE_DIR="$root/$case" \
      bash "$FIXTURE" "$case" || status=1
  done
  return "$status"
}

# is_recipe_file <path>: whether the recipe lists <path>.
is_recipe_file() {
  local file
  for file in "${recipe_files[@]}"; do
    [ "$file" != "$1" ] || return 0
  done
  return 1
}

# check_hashes <case> <recipe.sha256>: every line of the boot's own recipe hashes names a recipe
# file of this checkout with that file's hash, and every file the boot script hashes is there.
check_hashes() {
  local case=$1 hashes=$2 line hash path seen=' ' file
  [ -s "$hashes" ] || fail "the $case boot of $REF left no recipe.sha256, so it names no recipe it ran"
  while IFS= read -r line; do
    [[ $line =~ ^([0-9a-f]{64})\ \ (/.+)$ ]] || fail "the $case boot's recipe.sha256 holds '$line', not '<SHA-256>  <absolute path>'"
    hash=${BASH_REMATCH[1]} path=${BASH_REMATCH[2]}
    if [ "${path#"$PWD"/}" != "$path" ]; then
      path=${path#"$PWD"/}
    elif [ "${path#"$(pwd -P)"/}" != "$path" ]; then
      path=${path#"$(pwd -P)"/}
    else
      fail "the $case boot hashed $path, which is outside this checkout"
    fi
    is_recipe_file "$path" || fail "the $case boot hashed $path, which the recipe does not list"
    [ "$hash" = "$(sha256sum < "$path" | cut -c1-64)" ] ||
      fail "the $case boot ran $path with the hash $hash, which is not the hash of the checkout's $path"
    seen+="$path "
  done < "$hashes"
  for file in "${FIXTURE_HASHED[@]}"; do
    [[ $seen == *" $file "* ]] || fail "the $case boot's recipe.sha256 names no $file, so it does not say which one ran"
  done
}

write_result() {
  local root=$1 out=$2 top recipe name image go_version docker_version stage case dir observations verdict
  local recomputed seeded entry cases='[]' files
  check_selection
  check_run
  if [ -e "$out" ] || [ -L "$out" ]; then
    fail "$out is there already; a result is written once, into a directory that is not there yet"
  fi
  top=$(git rev-parse --show-toplevel) || fail "$(pwd) is no git checkout"
  [ "$top" = "$(pwd -P)" ] || fail "this runs at the checkout's root, $top, not in $(pwd)"
  recipe=$(recipe_digest)
  [ "$recipe" = "$RECIPE" ] || fail "the checkout's recipe is $recipe, not the selection's $RECIPE"
  recipe_read
  name=$(name_of "$REF" "$SOURCE" "$RECIPE")
  [ "$name" = "$NAME" ] || fail "$NAME is not the name of $REF at $SOURCE under the recipe $RECIPE, which is $name"
  image=$("$scripts/repo-paths.sh" worker_image) || fail "repo-paths.sh could not derive $GITHUB_REPOSITORY's worker image"
  [ "${REF%@*}" = "$image" ] || fail "$REF is no image of $image, this repository's worker image"
  go_version=$(go env GOVERSION) || fail "go could not name its version"
  docker_version=$(docker version --format '{{.Server.Version}}') || fail "docker could not name its server's version"
  if [ -z "${ImageOS:-}" ] || [ -z "${ImageVersion:-}" ]; then
    fail "ImageOS and ImageVersion name no runner image"
  fi

  for case in "${recipe_cases[@]}"; do
    dir="$root/$case/out"
    observations="$dir/observations.json" verdict="$dir/verdict.json"
    if [ ! -s "$observations" ] || [ ! -s "$verdict" ]; then
      fail "the $case boot of $REF left no observations.json and verdict.json in $dir, so it has no result"
    fi
    recomputed=$(jq -c -f "$VERDICT" "$observations") || fail "$VERDICT could not read $observations"
    [ "$(jq -cS . <<< "$recomputed")" = "$(jq -cS . "$verdict" 2> /dev/null || true)" ] ||
      fail "$verdict is not the verdict $VERDICT gives $observations"
    jq -e '.verdict == "pass" and .held == true and .expected == "pass" and .stage == null and .reasons == []' \
      <<< "$recomputed" > /dev/null ||
      fail "the $case boot of $REF did not pass: stage $(jq -r '.stage // "none"' <<< "$recomputed"): $(jq -r '.reasons | join("; ")' <<< "$recomputed")"
    jq -e --arg case "$case" --arg ref "$REF" --arg digest "${REF#*@}" --arg source "$SOURCE" '
      .case == $case and .expect == "pass"
      and .image.ref == $ref and .image.digest == $digest and any(.image.repoDigests[]?; . == $ref)
      and (.image.imageId | type) == "string" and .image.imageId != "" and .image.imageId == .image.containerImageId
      and .image.revision == $source and .image.seedRevision == $source and .image.platform == "linux/amd64"
      and .process.starts == 1 and .process.restartCount == 0 and .ready.readyz == 200
      and (.seed.heldRows | type) == "number" and .seed.heldRows >= 1
      and ((.restoration.placed // 0) + (.restoration.released // 0)) >= 1
      and .task.confirmed == true and .task.retired == true and .task.claimState == "idle"
      and (.task.deliveryId | type) == "string" and .task.deliveryId != ""' "$observations" > /dev/null ||
      fail "the $case observations do not bind $REF at $SOURCE: they name $(jq -r '"\(.case) \(.image.ref) at \(.image.revision), seeded from \(.image.seedRevision), \(.process.starts) starts"' "$observations")"
    seeded=$(cat "$dir/seed-revision" 2> /dev/null || true)
    [ "$seeded" = "$SOURCE" ] || fail "the $case boot seeded its store from '$seeded', not $SOURCE"
    check_hashes "$case" "$dir/recipe.sha256"
  done

  stage=$(mktemp -d "$out.partial.XXXXXXXX")
  # shellcheck disable=SC2064 # the directory is this call's own, fixed now
  trap "rm -rf '$stage'" EXIT
  for case in "${recipe_cases[@]}"; do
    mkdir "$stage/$case"
    cp "$root/$case/out/observations.json" "$root/$case/out/verdict.json" "$stage/$case/"
    entry=$(jq -c --arg case "$case" \
      --arg observations "$(sha256sum < "$stage/$case/observations.json" | cut -c1-64)" \
      --arg verdict "$(sha256sum < "$stage/$case/verdict.json" | cut -c1-64)" \
      '{case: $case, verdict: "pass", observations_sha256: $observations, verdict_sha256: $verdict,
        delivery: .task.deliveryId, held_rows: .seed.heldRows, placed: .restoration.placed,
        released: .restoration.released, starts: .process.starts, restart_count: .process.restartCount}' \
      "$stage/$case/observations.json")
    cases=$(jq -c --argjson entry "$entry" '. + [$entry]' <<< "$cases")
  done
  files=$(for file in "${recipe_files[@]}"; do
    jq -cn --arg path "$file" --arg sha256 "$(sha256sum < "$file" | cut -c1-64)" '{path: $path, sha256: $sha256}'
  done | jq -cs .)
  jq -n --arg schema "$RESULT_SCHEMA" --arg name "$NAME" --arg key "${NAME#"$NAME_PREFIX"}" \
    --arg image "$image" --arg digest "${REF#*@}" --arg ref "$REF" \
    --arg repository "$GITHUB_REPOSITORY" --arg source "$SOURCE" --arg release "$RELEASE" \
    --arg recipe "$RECIPE" --arg list "$RECIPE_LIST" --arg commit "$GITHUB_SHA" --argjson files "$files" \
    --arg workflow "$RELEASE_WORKFLOW" --arg workflow_ref "$GITHUB_WORKFLOW_REF" \
    --arg workflow_sha "$GITHUB_WORKFLOW_SHA" --arg on "$GITHUB_REF" --arg event "$GITHUB_EVENT_NAME" \
    --argjson run_id "$GITHUB_RUN_ID" --argjson run_attempt "$GITHUB_RUN_ATTEMPT" --arg job "$BOOT_JOB" \
    --argjson cases "$cases" --arg runner "$ImageOS $ImageVersion" --arg go "$go_version" \
    --arg docker "$docker_version" --arg limits "$LIMITS" '{
      schema: $schema, name: $name, key: $key, verdict: "pass",
      subject: {image: $image, digest: $digest, ref: $ref, platform: "linux/amd64"},
      source: {repository: $repository, commit: $source, release: $release},
      recipe: {sha256: $recipe, list: $list, commit: $commit, files: $files},
      producer: {repository: $repository, workflow: $workflow, workflow_ref: $workflow_ref,
                 workflow_sha: $workflow_sha, ref: $on, event: $event, sha: $commit,
                 run_id: $run_id, run_attempt: $run_attempt, job: $job},
      cases: $cases,
      environment: {runner: $runner, go: $go, docker: $docker},
      limits: $limits
    }' > "$stage/result.json"
  mv "$stage" "$out"
  trap - EXIT
  printf 'name=%s\n' "$NAME"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '### Daemon boot result\n\n- image %s\n- source %s, %s\n- recipe %s at %s\n- artifact %s of run %s, attempt %s\n' \
      "$REF" "$SOURCE" "$RELEASE" "$RECIPE" "$GITHUB_SHA" "$NAME" "$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT" >> "$GITHUB_STEP_SUMMARY"
  fi
}

name_failures() {
  local root=$1 case verdict stage reasons
  recipe_read
  printf '### The daemon boot of %s wrote no result\n\n' "${REF:-the selected image}"
  for case in "${recipe_cases[@]}"; do
    verdict="$root/$case/out/verdict.json"
    if [ -s "$verdict" ] && stage=$(jq -r 'if .held and .stage == null then "none" else (.stage // "not observed") end' "$verdict" 2> /dev/null) &&
      reasons=$(jq -r '.reasons | join("; ")' "$verdict" 2> /dev/null); then
      [ "$stage" != none ] || reasons="the boot passed; the result step's error names what it refused"
    else
      stage="no verdict" reasons="the boot left no verdict.json in $root/$case/out"
    fi
    printf -- '- %s of %s, its driver built from %s: stage %s: %s\n' "$case" "${REF:-?}" "${SOURCE:-?}" "$stage" "$reasons"
    echo "::error::daemon boot $case of ${REF:-?}: stage $stage: $reasons" >&2
  done
}

case $command in
  recipe)
    [ $# -eq 0 ] || usage "recipe takes no argument"
    recipe_digest
    ;;
  name)
    [ $# -eq 3 ] || usage "name takes <ref> <source> <recipe>"
    name_of "$@"
    ;;
  select)
    [ $# -eq 0 ] || usage "select takes no argument"
    select_release
    ;;
  modules)
    [ $# -eq 0 ] || usage "modules takes no argument"
    fill_modules
    ;;
  boot)
    [ $# -eq 1 ] || usage "boot takes the evidence directory"
    boot_cases "$1"
    ;;
  result)
    [ $# -eq 2 ] || usage "result takes the evidence directory and the result directory"
    write_result "$1" "$2"
    ;;
  failed)
    [ $# -eq 1 ] || usage "failed takes the evidence directory"
    name_failures "$1"
    ;;
  '') usage "name a command" ;;
  *) usage "unknown command '$command'" ;;
esac
