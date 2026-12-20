#!/usr/bin/env bash
# Publishes one green omp-bun.yml run of cybermonklabs/legion as a release of cybermonklabs/bun, by hand from the pod,
# in three steps, so that the token record and the release's names are recorded and checked before anything is written.
#
#   publish.sh prepare <run id> <scan record> <dir>
#   publish.sh identify <dir> <profile> <identity> <grant id> <grant session> <issued at>
#   publish.sh release <dir> <profile>
#   publish.sh check-kind <release json> final|prerelease|stub-draft
#
# The three steps run from a checkout of this branch with no changed files. prepare records its commit as scripts_sha,
# and identify and release refuse another commit. A stub draft is made with its own run's scripts; README.md says which
# scripts publish any other run.
#
# prepare reads cybermonklabs/legion with the caller's own gh configuration and writes nothing to GitHub. It downloads
# the run with download-run.sh into <dir>/run and refuses unless:
#   - the run is a completed, successful push run of omp-bun.yml on legion/INFRA-8096-bun-build, and every job of its
#     last attempt succeeded;
#   - `target.sh read` accepts the run's omp-ci/target.json, and its mode is member or stub (a port run publishes
#     nothing);
#   - a stub run's branch commit is scripts_sha;
#   - <scan record> is check-output-names.py's passing record, with the deployment's terms read, and covers each
#     artifact ZIP by name and SHA-256 and each attempt's logs ZIP by name;
#   - each bun-<platform> artifact's build-info.txt names this run, its commit, and the target's commit and mode, and
#     each zip's SHA-256 is the one build-info.txt and the scan record give it;
#   - on the builds Job route, the linux-x64 build fetched the Job's zip, whose SHA-256 the target gives.
# It stages the zips and SHASUMS256.txt over them in <dir>/stage, and writes <dir>/prepared.txt with BUN-REL's commit
# as `target.sh read` prints it and the release_kind that the target alone gives:
#   final       a member run of a member commit: a final release, not marked latest;
#   prerelease  a member run of BUN-REL's own commit, BUN-SRC, a control build of the official base that nothing pins;
#   stub-draft  a stub run, whose target always names BUN-REL's commit: a pre-release draft.
# No argument sets the kind, and identify and release refuse a stored kind that the stored mode and commit do not give.
#
# identify and release run inside `agent-secrets <profile> --target cybermonklabs/bun -- …`. They read the token from
# the variable <profile> names, hand it to gh as GH_TOKEN for cybermonklabs/bun alone, and never print it. identify
# asks GitHub who the token authenticates as, refuses unless that is <identity>, and writes <dir>/token-record.txt: the
# profile, that identity, and the broker grant (its id, the session that requested it and when it was issued, as the
# caller passes them), never the token. It then writes <dir>/body.md and <dir>/release-preview.json, the release's
# tag, name, body and asset names and labels, which `private-names-scan.sh release` checks before the release is made.
# A final release's and BUN-SRC's body, not a stub draft's, whose zips are BUN-REL's own builds, holds the line saying
# that the build links without Bun's symbol order file, with the start difference measured on BUN-SRC. identify writes
# nothing to GitHub.
#
# release checks that the token still authenticates as the token record's identity, that the staged files and the body
# are the ones identify saw, and that release-preview.json holds the order-file line where the kind needs it. It then
# makes the release, at the commit, by one create call whose flags come from the kind: --latest=false for final,
# --prerelease for prerelease, --draft --prerelease for stub-draft.
#   member: omp-bun-1.4.5-<first 12 hex of the commit>, refused when a release of that tag exists. On the builds Job
#     route it creates nothing: it completes only the pre-release that names the Job's uid and the commit and holds
#     the Job's zip with the target's SHA-256 and nothing else; it uploads the other files beside that zip, puts this
#     run's body above the Job's, and marks the release final. Any other existing release is refused, and no asset is
#     overwritten.
#   stub: omp-bun-stub-<run id>-<attempt>, after deleting the drafts an earlier publish of this run left; after the
#     read-back it deletes the draft and checks that it and its tag are gone.
# The read-back saves the release as <dir>/release.json before any check, for `private-names-scan.sh release`, then
# runs check-kind on it and checks the tag, the target, each asset's digest and downloaded SHA-256, and that the token
# record's identity is the release's author and each asset's uploader. A release whose read-back fails stays as it is:
# publish.sh neither deletes nor redoes it, apart from a stub draft, which the next publish of its run deletes.
# <dir>/publish-record.txt holds the token record, the run's branch_sha and scripts_sha, the release's kind, and the
# release's and each asset's created_at.
#
# check-kind checks a release's JSON against a kind and writes nothing: a final release has neither the draft nor the
# prerelease flag, BUN-SRC's pre-release has prerelease alone, and a stub draft has both.
set -euo pipefail

run_repo=cybermonklabs/legion
release_repo=cybermonklabs/bun
branch=legion/INFRA-8096-bun-build
readonly order_file_line="This build links without Bun's symbol order file: on this workflow's build of official Bun 1.4.5's own commit (run 50651561659), in 5 alternating pairs in the builds Job infra-8096-fork-vehicle-6vhng, \`bun -e 0\` started about 0.35 ms (6%) slower than official Bun 1.4.5 (median 6.098 ms against 5.749 ms), and a source Oh My Pi \`--smoke-test\` start showed no difference within the pairs' spread."
here=$(cd "$(dirname "$0")" && pwd)

die() {
  echo "publish.sh: $*" >&2
  exit 1
}

sha256() {
  sha256sum "$1" | cut -d' ' -f1
}

now() {
  date -u +%Y-%m-%dT%H:%M:%SZ
}

# Reads KEY=VALUE file $1 into variables named $2_<key>, for the keys $3...; any other key, or one given twice, fails.
read_record() {
  local file=$1 prefix=$2 line key n=0 seen=" "
  shift 2
  [ -f "$file" ] || die "no $file"
  while IFS= read -r line || [ -n "$line" ]; do
    n=$((n + 1))
    [ -n "$line" ] || continue
    [[ $line =~ ^([a-z_0-9]+)=(.*)$ ]] || die "$file:$n is not KEY=VALUE"
    key=${BASH_REMATCH[1]}
    [[ " $* " == *" $key "* ]] || die "$file:$n: $key is no key of this record"
    [[ $seen != *" $key "* ]] || die "$file:$n gives $key a second time"
    seen+="$key "
    printf -v "${prefix}_$key" '%s' "${BASH_REMATCH[2]}"
  done <"$file"
}

# The commit of the checkout that holds this script, which must have no changed files.
scripts_commit() {
  local changes
  changes=$(git -C "$here" status --porcelain) || die "$here is not in a git checkout"
  [ -z "$changes" ] || die "the checkout of $here has changed files:
$changes"
  git -C "$here" rev-parse HEAD
}

# The release kind of a run in mode $1 of Bun commit $2, where BUN-REL's commit is $3.
kind_of() {
  if [ "$1" = stub ]; then
    echo stub-draft
  elif [ "$2" = "$3" ]; then
    echo prerelease
  else
    echo final
  fi
}

# Fails unless release JSON file $1 has the flags of kind $2. Writes nothing.
check_kind() {
  local file=$1 kind=$2 want got
  case $kind in
    final) want="draft=false prerelease=false" ;;
    prerelease) want="draft=false prerelease=true" ;;
    stub-draft) want="draft=true prerelease=true" ;;
    *) die "the kind is final, prerelease or stub-draft, not $kind" ;;
  esac
  got=$(jq -r '"draft=\(.draft) prerelease=\(.prerelease)"' "$file") || die "$file is not a release's JSON"
  [ "$got" = "$want" ] || die "$file has $got, and the kind $kind has $want"
  echo "publish.sh: $file has $got, as the kind $kind has"
}

state_keys=(run_id run_attempt run_url branch_sha scripts_sha tree_sha bun_rel mode tag release_kind job_name job_uid
  job_asset_name job_asset_sha256)
token_keys=(profile grant_id grant_session issued_at identity read_at body_sha256 job_release_id)
s_run_id="" s_run_attempt="" s_run_url="" s_branch_sha="" s_scripts_sha="" s_tree_sha="" s_bun_rel="" s_mode=""
s_tag="" s_release_kind="" s_job_name="" s_job_uid="" s_job_asset_name="" s_job_asset_sha256=""
t_profile="" t_grant_id="" t_grant_session="" t_issued_at="" t_identity="" t_read_at="" t_body_sha256=""
t_job_release_id=""

load_state() {
  local scripts_sha
  read_record "$1/prepared.txt" s "${state_keys[@]}"
  [[ $s_run_id =~ ^[1-9][0-9]*$ && $s_run_attempt =~ ^[1-9][0-9]*$ ]] || die "prepared.txt has no run and attempt"
  [[ $s_tree_sha =~ ^[0-9a-f]{40}$ && $s_branch_sha =~ ^[0-9a-f]{40}$ && $s_scripts_sha =~ ^[0-9a-f]{40}$ &&
    $s_bun_rel =~ ^[0-9a-f]{40}$ ]] || die "prepared.txt has malformed commits"
  [ "$s_mode" = member ] || [ "$s_mode" = stub ] || die "prepared.txt has no publishable mode"
  [ "$s_release_kind" = "$(kind_of "$s_mode" "$s_tree_sha" "$s_bun_rel")" ] ||
    die "prepared.txt has release_kind '$s_release_kind', which its mode $s_mode and commit $s_tree_sha do not give"
  scripts_sha=$(scripts_commit)
  [ "$scripts_sha" = "$s_scripts_sha" ] || die "these scripts are at $scripts_sha, and prepare ran from $s_scripts_sha"
}

load_token_record() {
  read_record "$1/token-record.txt" t "${token_keys[@]}"
  [[ $t_grant_id =~ ^[A-Za-z0-9._:-]+$ && $t_grant_session =~ ^[A-Za-z0-9._:-]+$ ]] ||
    die "token-record.txt has no broker grant id or requesting session"
  [[ $t_issued_at =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
    die "token-record.txt has no grant issue time"
  [[ $t_read_at =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
    die "token-record.txt has no identity-read time"
  [ -n "$t_identity" ] && [ -n "$t_profile" ] || die "token-record.txt has no identity or profile"
}

# Sets token from the variable $1 names.
take_token() {
  [[ $1 =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || die "the profile is not a variable name"
  [ -n "${!1:-}" ] || die "$1 is unset or empty: run this step inside agent-secrets $1 --target $release_repo -- …"
  token=${!1}
}

# gh against the release repository with the publishing token.
bun_gh() {
  GH_TOKEN=$token gh "$@"
}

viewer() {
  bun_gh api graphql -f query='query { viewer { login } }' --jq .data.viewer.login
}

# The value of key $2 in build-info.txt $1.
info() {
  sed -n "s/^$2=//p" "$1"
}

# Fails unless key $2 of build-info.txt $1 is $3.
expect_info() {
  local got
  got=$(info "$1" "$2")
  [ "$got" = "$3" ] || die "$1 has $2=$got, and should have $3"
}

prepare() {
  [ $# -eq 3 ] || die "usage: publish.sh prepare <run id> <scan record> <dir>"
  local run_id=$1 scan=$2 dir=$3 run attempts head_sha failed mode="" commit="" bun_rel="" key value platform triplet
  local file name sha job_name="" job_uid="" asset_name="" asset_url="" asset_sha="" archive attempt kind scripts_sha
  local release_kind
  [[ $run_id =~ ^[1-9][0-9]*$ ]] || die "not a run id: $run_id"
  [ -f "$scan" ] || die "no scan record at $scan"
  [ ! -e "$dir" ] || die "$dir exists"
  scripts_sha=$(scripts_commit)
  mkdir -p "$dir"
  "$here/download-run.sh" "$run_id" "$dir/run"
  run=$dir/run/run.json
  [ "$(jq -r .repository.full_name "$run")" = "$run_repo" ] || die "run $run_id is not a run of $run_repo"
  [ "$(jq -r .path "$run")" = .github/workflows/omp-bun.yml ] || die "run $run_id is not a run of omp-bun.yml"
  [ "$(jq -r .event "$run")" = push ] || die "run $run_id was not started by a push"
  [ "$(jq -r .head_branch "$run")" = "$branch" ] || die "run $run_id is not a run of $branch"
  [ "$(jq -r .status "$run")" = completed ] || die "run $run_id has not completed"
  [ "$(jq -r .conclusion "$run")" = success ] || die "run $run_id did not succeed"
  attempts=$(jq -r .run_attempt "$run")
  head_sha=$(jq -r .head_sha "$run")
  [ "$(jq -r '.jobs | length' "$dir/run/jobs.json")" -gt 0 ] || die "attempt $attempts of run $run_id has no jobs"
  failed=$(jq -r '.jobs[] | select(.conclusion != "success") | .name' "$dir/run/jobs.json")
  [ -z "$failed" ] || die "these jobs of attempt $attempts did not succeed: $(tr '\n' ',' <<<"$failed")"

  while IFS='=' read -r key value; do
    case $key in
      OMP_MODE) mode=$value ;;
      OMP_TREE_SHA) commit=$value ;;
      OMP_BUN_REL) bun_rel=$value ;;
      OMP_JOB_NAME) job_name=$value ;;
      OMP_JOB_UID) job_uid=$value ;;
      OMP_ASSET_NAME) asset_name=$value ;;
      OMP_ASSET_URL) asset_url=$value ;;
      OMP_ASSET_SHA256) asset_sha=$value ;;
    esac
  done < <("$here/target.sh" read "$dir/run/target.json" || echo "BAD=")
  [ -n "$mode" ] && [ -n "$commit" ] && [ -n "$bun_rel" ] || die "the run's target.json is not valid"
  [ "$mode" != port ] || die "run $run_id is a port run, which publishes nothing"
  [ "$mode" != stub ] || [ "$head_sha" = "$scripts_sha" ] ||
    die "a stub draft is made with its own run's scripts: run $run_id is at $head_sha, and these scripts at $scripts_sha"

  # GitHub records a digest for each artifact ZIP and none for a logs ZIP, so a fresh download of the logs need not
  # match the bytes scanned: the logs are matched by name, the artifacts by every byte.
  for attempt in $(seq "$attempts"); do
    jq -e --arg n "logs-attempt-$attempt.zip" '[.archives[] | select(.name == $n)] | length == 1' "$scan" >/dev/null ||
      die "the scan record does not cover the logs of attempt $attempt"
  done
  python3 "$here/check-output-names.py" --verify --record "$scan" "$dir/run/artifacts"/*.zip ||
    die "the scan record $scan does not cover every artifact, member and payload of run $run_id"

  mkdir -p "$dir/stage" "$dir/unpacked"
  for platform in linux-x64:bun-linux-x64 darwin-arm64:bun-darwin-aarch64; do
    archive="bun-${platform%%:*}.zip"
    triplet=${platform#*:}
    [ -f "$dir/run/artifacts/$archive" ] || die "run $run_id has no artifact ${archive%.zip}"
    unzip -q "$dir/run/artifacts/$archive" -d "$dir/unpacked/${archive%.zip}"
    file="$dir/unpacked/${archive%.zip}/build-info.txt"
    [ -f "$file" ] || die "artifact ${archive%.zip} holds no build-info.txt"
    expect_info "$file" triplet "$triplet"
    expect_info "$file" repository "$run_repo"
    expect_info "$file" run_id "$run_id"
    expect_info "$file" branch_sha "$head_sha"
    expect_info "$file" commit "$commit"
    expect_info "$file" target_mode "$mode"
    kind=build
    if [ "$mode" = stub ]; then kind=stub; elif [ -n "$asset_url" ] && [ "$triplet" = bun-linux-x64 ]; then kind=fetch; fi
    expect_info "$file" mode "$kind"
    if [ "$kind" = fetch ]; then
      expect_info "$file" fetched_url "$asset_url"
      expect_info "$file" fetched_sha256 "$asset_sha"
      expect_info "$file" "zip.$asset_name" "$asset_sha"
    fi
    while IFS='=' read -r key sha; do
      name=${key#zip.}
      [ -f "$dir/unpacked/${archive%.zip}/$name" ] || die "artifact ${archive%.zip} holds no $name"
      [ "$(sha256 "$dir/unpacked/${archive%.zip}/$name")" = "$sha" ] || die "$name has another sha256 than build-info.txt's $sha"
      [ ! -e "$dir/stage/$name" ] || die "two builds made $name"
      cp "$dir/unpacked/${archive%.zip}/$name" "$dir/stage/$name"
    done < <(grep '^zip\.' "$file")
  done
  (cd "$dir/stage" && sha256sum -- *.zip >SHASUMS256.txt)
  cat "$dir/stage/SHASUMS256.txt"

  local tag="omp-bun-1.4.5-${commit:0:12}"
  [ "$mode" = member ] || tag="omp-bun-stub-$run_id-$attempts"
  release_kind=$(kind_of "$mode" "$commit" "$bun_rel")
  {
    echo "run_id=$run_id"
    echo "run_attempt=$attempts"
    echo "run_url=https://github.com/$run_repo/actions/runs/$run_id"
    echo "branch_sha=$head_sha"
    echo "scripts_sha=$scripts_sha"
    echo "tree_sha=$commit"
    echo "bun_rel=$bun_rel"
    echo "mode=$mode"
    echo "tag=$tag"
    echo "release_kind=$release_kind"
    echo "job_name=$job_name"
    echo "job_uid=$job_uid"
    echo "job_asset_name=$asset_name"
    echo "job_asset_sha256=$asset_sha"
  } >"$dir/prepared.txt"
  echo "publish.sh: prepared $mode run $run_id (attempt $attempts) for $tag, release_kind $release_kind, with the" \
    "scripts of $scripts_sha in $dir; nothing is written to GitHub yet"
}

# Fails unless release JSON $1 is the Job's pre-release: final in nothing, naming the Job's uid and the commit, and
# holding the Job's zip alone.
check_job_prerelease() {
  local release=$1 body assets
  [ "$(jq -r .draft <<<"$release")" = false ] && [ "$(jq -r .prerelease <<<"$release")" = true ] ||
    die "release $s_tag exists and is not the Job's pre-release; nothing is changed"
  body=$(jq -r .body <<<"$release")
  if ! grep -qF "$s_job_uid" <<<"$body" || ! grep -qF "$s_tree_sha" <<<"$body"; then
    die "pre-release $s_tag does not name Job uid $s_job_uid and commit $s_tree_sha; nothing is changed"
  fi
  assets=$(jq -r '.assets[] | "\(.name) \(.digest)"' <<<"$release")
  [ "$assets" = "$s_job_asset_name sha256:$s_job_asset_sha256" ] ||
    die "pre-release $s_tag holds other assets than the Job's $s_job_asset_name; nothing is changed"
}

identify() {
  [ $# -eq 6 ] || die "usage: publish.sh identify <dir> <profile> <identity> <grant id> <grant session> <issued at>"
  local dir=$1 profile=$2 expected=$3 grant_id=$4 grant_session=$5 issued_at=$6 identity existing="" release_id="" file
  load_state "$dir"
  [ ! -e "$dir/token-record.txt" ] || die "$dir/token-record.txt exists"
  [[ $grant_id =~ ^[A-Za-z0-9._:-]+$ ]] || die "not a grant id: $grant_id"
  [[ $grant_session =~ ^[A-Za-z0-9._:-]+$ ]] || die "not a session id: $grant_session"
  [[ $issued_at =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
    die "the issue time is not YYYY-MM-DDTHH:MM:SSZ: $issued_at"
  take_token "$profile"
  identity=$(viewer) || die "GitHub did not say who the token in $profile authenticates as"
  [ -n "$identity" ] || die "GitHub did not say who the token in $profile authenticates as"
  [ "$identity" = "$expected" ] || die "the token in $profile authenticates as $identity, not $expected"

  if [ "$s_mode" = member ]; then
    if existing=$(bun_gh api "repos/$release_repo/releases/tags/$s_tag" 2>/dev/null); then
      [ -n "$s_job_uid" ] || die "release $s_tag exists; nothing is changed"
      check_job_prerelease "$existing"
      release_id=$(jq -r .id <<<"$existing")
    else
      # gh prints GitHub's error body, a 404's too, on stdout.
      existing=""
      [ -z "$s_job_uid" ] || die "there is no pre-release $s_tag of Job $s_job_name to complete"
    fi
  fi

  {
    local info_files=("$dir/unpacked/bun-linux-x64/build-info.txt" "$dir/unpacked/bun-darwin-arm64/build-info.txt")
    echo "Bun $(info "${info_files[0]}" version) from commit [$s_tree_sha](https://github.com/$release_repo/commit/$s_tree_sha), built by \`omp-bun.yml\` of $run_repo at commit [$s_branch_sha](https://github.com/$run_repo/commit/$s_branch_sha)."
    if [ "$s_mode" = stub ]; then
      echo
      echo "Stub run: BUN-REL's own zips, downloaded and checked, in place of a build, as a draft that is deleted once read back."
    fi
    if [ -n "$s_job_uid" ]; then
      echo
      echo "\`bun-linux-x64.zip\` is the builds Job $s_job_name's (uid $s_job_uid), which the run's build linux-x64 job fetched and checked; its record follows below."
    fi
    echo
    echo "Run: $s_run_url (attempt $s_run_attempt)."
    echo
    echo "Published by \`$identity\` with \`omp-ci/publish.sh\` from the run's artifacts. No job of the run holds a credential that can write here."
    echo
    echo "| Asset | SHA-256 |"
    echo "| --- | --- |"
    while read -r sha name; do
      echo "| \`$name\` | \`$sha\` |"
    done <"$dir/stage/SHASUMS256.txt"
    echo
    echo "| Build | \`bun --version\` | \`bun --revision\` | WebKit | WebKit SHA-256 |"
    echo "| --- | --- | --- | --- | --- |"
    for file in "${info_files[@]}"; do
      echo "| $(info "$file" triplet) | $(info "$file" version) | $(info "$file" revision) | $(info "$file" webkit_url) | \`$(info "$file" webkit_sha256)\` |"
    done
    echo
    for file in "${info_files[@]}"; do
      echo "- $(info "$file" triplet): \`$(info "$file" command)\`"
    done
    if [ "$s_release_kind" != stub-draft ]; then
      echo
      echo "$order_file_line"
    fi
    if [ -n "$existing" ]; then
      echo
      echo "---"
      echo
      jq -r .body <<<"$existing"
    fi
  } >"$dir/body.md"

  {
    echo "profile=$profile"
    echo "grant_id=$grant_id"
    echo "grant_session=$grant_session"
    echo "issued_at=$issued_at"
    echo "identity=$identity"
    echo "read_at=$(now)"
    echo "body_sha256=$(sha256 "$dir/body.md")"
    echo "job_release_id=$release_id"
  } >"$dir/token-record.txt"

  (cd "$dir/stage" && ls -1 -- *.zip SHASUMS256.txt) | jq -R . | jq -s \
    --arg tag "$s_tag" --rawfile body "$dir/body.md" '{tag_name: $tag, name: $tag, body: $body, assets: [.[] | {name: ., label: ""}]}' \
    >"$dir/release-preview.json"
  cat "$dir/token-record.txt"
  echo "publish.sh: the token authenticates as $identity; check $dir/release-preview.json with private-names-scan.sh release, then run publish.sh release"
}

# Checks <dir>/release.json, the release as read back, against the prepared kind, the staged files and the token
# record, and writes the publish record.
read_back() {
  local dir=$1 release want got name id downloaded uploaders
  release=$(cat "$dir/release.json")
  check_kind "$dir/release.json" "$s_release_kind"
  want=$(cd "$dir/stage" && for name in *.zip SHASUMS256.txt; do echo "$name sha256:$(sha256 "$name")"; done | sort)
  got=$(jq -r '.assets[] | "\(.name) \(.digest)"' <<<"$release" | sort)
  [ "$got" = "$want" ] || die "the release holds
$got
and should hold
$want"
  mkdir -p "$dir/downloaded"
  while IFS=$'\t' read -r id name; do
    bun_gh api -H "Accept: application/octet-stream" "repos/$release_repo/releases/assets/$id" >"$dir/downloaded/$name"
    downloaded=$(sha256 "$dir/downloaded/$name")
    [ "$downloaded" = "$(sha256 "$dir/stage/$name")" ] || die "$name downloads with sha256 $downloaded, not the staged file's"
  done < <(jq -r '.assets[] | [(.id | tostring), .name] | @tsv' <<<"$release")
  [ "$(jq -r .tag_name <<<"$release")" = "$s_tag" ] || die "the release's tag is not $s_tag"
  [ "$(jq -r .target_commitish <<<"$release")" = "$s_tree_sha" ] || die "the release's target is not $s_tree_sha"
  grep -qF "$s_run_url" <<<"$(jq -r .body <<<"$release")" || die "the release's body does not name the run"
  [ "$(jq -r .author.login <<<"$release")" = "$t_identity" ] ||
    die "the release's author is $(jq -r .author.login <<<"$release"), not the token's identity $t_identity"
  uploaders=$(jq -r '.assets[] | .uploader.login' <<<"$release" | sort -u)
  [ "$uploaders" = "$t_identity" ] || die "the release's assets were uploaded by $(tr '\n' ' ' <<<"$uploaders")and not only by $t_identity"
  {
    cat "$dir/token-record.txt"
    echo "run_id=$s_run_id"
    echo "run_attempt=$s_run_attempt"
    echo "run_url=$s_run_url"
    echo "branch_sha=$s_branch_sha"
    echo "scripts_sha=$s_scripts_sha"
    echo "tree_sha=$s_tree_sha"
    echo "mode=$s_mode"
    echo "release_kind=$s_release_kind"
    echo "job_name=$s_job_name"
    echo "job_uid=$s_job_uid"
    echo "repository=$release_repo"
    echo "tag=$s_tag"
    echo "release_id=$(jq -r .id <<<"$release")"
    echo "release_url=$(jq -r .html_url <<<"$release")"
    echo "release_draft=$(jq -r .draft <<<"$release")"
    echo "release_prerelease=$(jq -r .prerelease <<<"$release")"
    echo "release_author=$(jq -r .author.login <<<"$release")"
    echo "release_created_at=$(jq -r .created_at <<<"$release")"
    jq -r '.assets[] | "asset.\(.name).uploader=\(.uploader.login)", "asset.\(.name).digest=\(.digest)",
      "asset.\(.name).created_at=\(.created_at)"' <<<"$release"
    for name in "$dir/downloaded"/*; do echo "asset.${name##*/}.downloaded_sha256=$(sha256 "$name")"; done
  } >"$dir/publish-record.txt"
  echo "publish.sh: read back $(jq -r .html_url <<<"$release"): each asset downloads with the staged file's SHA-256, and $t_identity made the release and uploaded each asset"
}

release() {
  [ $# -eq 2 ] || die "usage: publish.sh release <dir> <profile>"
  local dir=$1 profile=$2 identity existing json target ids id name body files=() others=() kind_flags=()
  load_state "$dir"
  load_token_record "$dir"
  [ ! -e "$dir/publish-record.txt" ] || die "$dir/publish-record.txt exists: this run was published from $dir"
  [ "$profile" = "$t_profile" ] || die "the token record names profile $t_profile, not $profile"
  [ -f "$dir/release-preview.json.names-scan" ] || die "the release metadata has no completed private-names scan"
  grep -qx "sha256=$(sha256 "$dir/release-preview.json")" "$dir/release-preview.json.names-scan" ||
    die "the private-names scan does not cover this release preview"
  grep -qE '^check-private-names: PRIVATE_NAME_TERMS: [1-9][0-9]* terms? read$' \
    "$dir/release-preview.json.names-scan" || die "the release metadata scan read no deployment terms"
  if [ "$s_release_kind" != stub-draft ]; then
    body=$(jq -r .body "$dir/release-preview.json")
    grep -qxF "$order_file_line" <<<"$body" ||
      die "release-preview.json's body has no line saying that the build links without Bun's symbol order file"
  fi
  take_token "$profile"
  identity=$(viewer) || die "GitHub did not say who the token in $profile authenticates as"
  [ "$identity" = "$t_identity" ] || die "the token authenticates as $identity, and the token record says $t_identity"
  (cd "$dir/stage" && sha256sum --quiet -c SHASUMS256.txt) || die "the staged zips are not the ones prepare checked"
  [ "$(sha256 "$dir/body.md")" = "$t_body_sha256" ] || die "body.md is not the one identify wrote"
  files=("$dir/stage"/*.zip "$dir/stage/SHASUMS256.txt")
  case $s_release_kind in
    final) kind_flags=(--latest=false) ;;
    prerelease) kind_flags=(--prerelease) ;;
    stub-draft) kind_flags=(--draft --prerelease) ;;
  esac

  if [ "$s_mode" = stub ]; then
    # Assigned before the loop, so that a failed call, whose error body gh prints on stdout, stops the publish.
    ids=$(bun_gh api "repos/$release_repo/releases" --paginate \
      --jq ".[] | select(.draft and (.tag_name | startswith(\"omp-bun-stub-$s_run_id-\"))) | .id")
    for id in $ids; do
      bun_gh api -X DELETE "repos/$release_repo/releases/$id"
    done
  elif [ -n "$s_job_uid" ]; then
    existing=$(bun_gh api "repos/$release_repo/releases/tags/$s_tag") || die "there is no pre-release $s_tag to complete"
    check_job_prerelease "$existing"
    [ "$(jq -r .id <<<"$existing")" = "$t_job_release_id" ] || die "pre-release $s_tag is not the one identify read"
    for name in "${files[@]}"; do
      [ "${name##*/}" = "$s_job_asset_name" ] || others+=("$name")
    done
    bun_gh release upload "$s_tag" "${others[@]}" --repo "$release_repo"
    bun_gh release edit "$s_tag" --repo "$release_repo" --notes-file "$dir/body.md" --prerelease=false --latest=false
  elif bun_gh api "repos/$release_repo/releases/tags/$s_tag" >/dev/null 2>&1; then
    die "release $s_tag exists; nothing is changed"
  fi
  if [ -z "$s_job_uid" ]; then
    bun_gh release create "$s_tag" "${files[@]}" --repo "$release_repo" --target "$s_tree_sha" --title "$s_tag" \
      --notes-file "$dir/body.md" "${kind_flags[@]}"
  fi

  if [ "$s_mode" = stub ]; then
    ids=$(bun_gh api "repos/$release_repo/releases" --paginate --jq ".[] | select(.draft and .tag_name == \"$s_tag\") | .id")
    [ "$(grep -c . <<<"$ids")" -eq 1 ] || die "expected one draft of $s_tag, found: $ids"
    json=$(bun_gh api "repos/$release_repo/releases/$ids")
  else
    json=$(bun_gh api "repos/$release_repo/releases/tags/$s_tag")
  fi
  printf '%s\n' "$json" >"$dir/release.json"
  if [ -n "$s_job_uid" ]; then
    [ "$(jq -r --arg n "$s_job_asset_name" '.assets[] | select(.name == $n) | "\(.id) \(.created_at)"' <<<"$json")" = \
      "$(jq -r --arg n "$s_job_asset_name" '.assets[] | select(.name == $n) | "\(.id) \(.created_at)"' <<<"$existing")" ] ||
      die "the Job's $s_job_asset_name is not the asset the pre-release held"
    [[ $(jq -r .body <<<"$json") == *"$(jq -r .body <<<"$existing")"* ]] ||
      die "release $s_tag no longer holds the Job's own record in its body"
  fi
  read_back "$dir"

  if [ "$s_mode" = stub ]; then
    bun_gh api -X DELETE "repos/$release_repo/releases/$ids"
    if bun_gh api "repos/$release_repo/releases/$ids" >/dev/null 2>&1; then die "draft $ids of $s_tag is still there"; fi
    if bun_gh api "repos/$release_repo/git/ref/tags/$s_tag" >/dev/null 2>&1; then
      die "tag $s_tag exists, and a draft should make none"
    fi
    echo "deleted_at=$(now)" >>"$dir/publish-record.txt"
    echo "publish.sh: draft $s_tag made, read back and deleted; no tag was made; the publish record is $dir/publish-record.txt"
  else
    target=$(bun_gh api "repos/$release_repo/git/ref/tags/$s_tag" --jq .object.sha)
    [ "$target" = "$s_tree_sha" ] || die "tag $s_tag points at $target, not $s_tree_sha"
    echo "tag_target=$target" >>"$dir/publish-record.txt"
    echo "publish.sh: release $s_tag is made at $s_tree_sha; the publish record is $dir/publish-record.txt"
  fi
}

case "${1:-}" in
  prepare | identify | release)
    step=$1
    shift
    "$step" "$@"
    ;;
  check-kind)
    [ $# -eq 3 ] || die "usage: publish.sh check-kind <release json> final|prerelease|stub-draft"
    check_kind "$2" "$3"
    ;;
  *) die "usage: publish.sh prepare <run id> <scan record> <dir> | identify <dir> <profile> <identity> <grant id> <grant session> <issued at> | release <dir> <profile> | check-kind <release json> final|prerelease|stub-draft" ;;
esac
