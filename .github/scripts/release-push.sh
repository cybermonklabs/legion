#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit lastpipe

command=${1:?usage: release-push.sh version <tag-prefix> [--first-npm <npm package>] [--expect <X.Y.Z>] [--patch-path <path>]... -- <paths>... | release-push.sh version-paths <tag-prefix> [--first-npm <npm package>] [--expect <X.Y.Z>] [--patch-path <path>]... -- <paths>... | release-push.sh tag <version> <tag> | release-push.sh tagged <tag-prefix> | release-push.sh pair-version <tag-prefix> [<released version>] | release-push.sh plugin-pair | release-push.sh release [--notes <text>] [--upload-to-published] <tag> <title> <asset>... | release-push.sh add-asset <tag> <asset> | release-push.sh release-gaps <tag> <dir> <file>... | release-push.sh release-section [--after <heading> <sha256>] <tag> <heading> <content-file> | release-push.sh section-sha256 <content-file> | release-push.sh aws-provider-decision <tag> <identity> <record> <file>... | release-push.sh aws-provider-wanted <tag> <identity> <record> <file>... | release-push.sh aws-provider-notes <tag> | release-push.sh push-tag <tag> | release-push.sh push-pin <tag> | release-push.sh pin-commit <tag> | release-push.sh check-built <tar> | release-push.sh extract-built <tar> | release-push.sh handed <tag-prefix> <version> <dir> <file>... | release-push.sh hand-over <manifest> <tag-prefix> <version> <dir> | release-push.sh legion-targets | release-push.sh legion-assets <version> <dir> | release-push.sh fold-orphans <package-dir>... | release-push.sh fold-notes <version> <notes-file> <package-dir> <tag-prefix> | release-push.sh fold-check <package-dir>... | release-push.sh no-credential}

is_plain_version() { [[ $1 =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; }

provider_prefix=envoy-infra-aws-v

is_provider_version() { [[ $1 =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-infra8591\.[1-9][0-9]*$ ]]; }

is_release_version() {
  if [ "$1" = "$provider_prefix" ]; then is_provider_version "$2"; else is_plain_version "$2"; fi
}
version_shape() {
  if [ "$1" = "$provider_prefix" ]; then echo X.Y.Z-infra8591.N; else echo X.Y.Z; fi
}
version_rule() {
  if [ "$1" = "$provider_prefix" ]; then
    echo 'X.Y.Z-infra8591.N, each field a number without leading zeros and N above 0'
  else
    echo 'X.Y.Z, each field a number without leading zeros'
  fi
}

is_commit_sha() { [[ $1 =~ ^[0-9a-f]{40}$ ]]; }

quote_all() {
  local quoted
  printf -v quoted '%q ' "$@"
  printf '%s' "${quoted% }"
}

github_known_hosts() {
  cat <<'KNOWN_HOSTS'
github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=
github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=
KNOWN_HOSTS
}

fail_error() {
  echo "::error::release-push.sh $command: $1" >&2
  exit 1
}

exit_removes=()
on_exit_remove() {
  exit_removes+=("$1")
  trap 'rm -rf "${exit_removes[@]}"' EXIT
}

leak_engine_url=https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_x64.tar.gz
leak_engine_sha256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
leak_found=7
leak_rules=''
leak_engine=''

leak_guard() {
  local write=$1 assets=() texts=() asset listed material='' dir archive cached='' reused=false status=0 index=0
  local setup="the leak guard could not run, so $write is refused and nothing was written:"
  shift
  while [ $# -gt 0 ]; do
    case $1 in
      --) shift; texts=("$@"); break ;;
      *) assets+=("$1"); shift ;;
    esac
  done
  if [ -z "$leak_engine" ]; then
    leak_rules="$(dirname -- "${BASH_SOURCE[0]}")/../private-names.toml"
    [ -f "$leak_rules" ] ||
      fail_error "$setup the rule file .github/private-names.toml is not in this checkout"
    if [ -n "${RELEASE_PUSH_LEAK_ENGINE:-}" ]; then
      leak_engine=$RELEASE_PUSH_LEAK_ENGINE
    else
      if [ "${GITHUB_ACTIONS:-}" = true ] && [ -n "${RUNNER_TEMP:-}" ]; then
        dir=$(mktemp -d "$RUNNER_TEMP/release-push.XXXXXXXX")
        cached="$RUNNER_TEMP/release-push-gitleaks-$leak_engine_sha256.tar.gz"
      else
        dir=$(mktemp -d)
      fi
      on_exit_remove "$dir"
      archive=$dir/gitleaks.tar.gz
      if [ -n "$cached" ] && { [ -e "$cached" ] || [ -L "$cached" ]; }; then
        [ -f "$cached" ] && [ ! -L "$cached" ] && cp -- "$cached" "$archive" ||
          fail_error "$setup the job's scanner archive could not be read"
        reused=true
      else
        curl --fail --silent --show-error --location --retry 3 --retry-all-errors --max-time 120 \
          --output "$archive" "$leak_engine_url" ||
          fail_error "$setup $leak_engine_url could not be fetched"
      fi
      printf '%s  %s\n' "$leak_engine_sha256" "$archive" > "$dir/SHA256SUMS"
      sha256sum --check --strict "$dir/SHA256SUMS" > /dev/null ||
        fail_error "$setup the scanner archive is not the pinned bytes, sha256 $leak_engine_sha256"
      if [ -n "$cached" ] && ! "$reused"; then
        ln -T -- "$archive" "$cached" ||
          fail_error "$setup the verified scanner archive could not be saved for the job"
      fi
      tar -xzf "$archive" -C "$dir" gitleaks ||
        fail_error "$setup the fetched archive holds no gitleaks binary"
      leak_engine=$dir/gitleaks
    fi
    printf 'release-push.sh leak guard probe\n' |
      "$leak_engine" stdin --config "$leak_rules" --no-banner \
        --ignore-gitleaks-allow --exit-code "$leak_found" > /dev/null 2>&1 ||
      status=$?
    [ "$status" = 0 ] ||
      fail_error "$setup gitleaks exited $status over a text no rule matches, so the rule file .github/private-names.toml does not parse, or this gitleaks refused it"
  fi
  for asset in "${texts[@]}"; do material+=$asset$'\n'; done
  for asset in "${assets[@]}"; do
    index=$((index + 1))
    material+=$asset$'\n'
    case $asset in
      *.tgz | *.tar.gz)
        listed=$(tar -tzf "$asset" 2> /dev/null) ||
          fail_error "$setup asset $index of ${#assets[@]} could not be listed as a gzipped tar" ;;
      *.zip)
        listed=$(unzip -Z1 "$asset" 2> /dev/null) ||
          fail_error "$setup asset $index of ${#assets[@]} could not be listed as a zip" ;;
      *)
        listed=$(cat -- "$asset" 2> /dev/null) ||
          fail_error "$setup asset $index of ${#assets[@]} is no archive this lane lists and could not be read" ;;
    esac
    material+=$listed$'\n'
  done
  status=0
  printf '%s' "$material" |
    "$leak_engine" stdin --config "$leak_rules" --no-banner \
      --ignore-gitleaks-allow --exit-code "$leak_found" > /dev/null 2>&1 ||
    status=$?
  case $status in
    0) ;;
    "$leak_found")
      fail_error "this repository's private-name rules refused $write, so nothing was written. Neither the text that matched nor the class it matched is printed here: this repository's Actions log is world-readable. Run .github/scripts/check-private-names.sh over what this step publishes, where a person alone reads it, to find it." ;;
    *) fail_error "$setup gitleaks exited $status over the material of $write" ;;
  esac
}

ssh_dir=''

deploy_key_env() {
  local key known_hosts
  [ -z "$ssh_dir" ] || return 0
  [ -n "${DEPLOY_KEY:-}" ] || fail_error "DEPLOY_KEY holds the deploy key to reach GitHub with; it is unset or empty."
  [ -n "${GITHUB_REPOSITORY:-}" ] || fail_error "GITHUB_REPOSITORY names the repository on GitHub; it is unset or empty."
  ssh_dir=$(mktemp -d)
  on_exit_remove "$ssh_dir"
  (
    umask 077
    printf '%s\n' "$DEPLOY_KEY" > "$ssh_dir/key"
    github_known_hosts > "$ssh_dir/known_hosts"
  )
  printf -v key '%q' "$ssh_dir/key"
  printf -v known_hosts '%q' "$ssh_dir/known_hosts"
  export GIT_SSH_COMMAND="ssh -F /dev/null -i $key -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=$known_hosts -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes"
  remote="git@github.com:$GITHUB_REPOSITORY.git"
}

version_gt() {
  local -a a b
  local i
  IFS=. read -ra a <<<"$1"
  IFS=. read -ra b <<<"$2"
  for i in 0 1 2; do
    if [ "${#a[i]}" != "${#b[i]}" ]; then
      [ "${#a[i]}" -gt "${#b[i]}" ]
      return
    fi
    if [ "${a[i]}" != "${b[i]}" ]; then
      [[ ${a[i]} > ${b[i]} ]]
      return
    fi
  done
  return 1
}

newest_tag() {
  git for-each-ref --count=1 --sort=-v:refname --format='%(refname:strip=2)' "refs/tags/$1*"
}

pair_version() {
  local prefix=$1 released=$2 tag version
  if [ -n "$released" ]; then
    is_plain_version "$released" ||
      fail_error "the released version $(quote_all "$released") is not X.Y.Z, each field a number without leading zeros; refusing it"
    printf '%s\n' "$released"
  else
    tag=$(newest_tag "$prefix")
    version=${tag#"$prefix"}
    if is_plain_version "$version"; then
      printf '%s\n' "$version"
    fi
  fi
}

pair_member() {
  local released=''
  [ "$1" = success ] || return 0
  if [ "$2" != true ]; then
    [ "$3" = success ] || return 0
    released=$4
  fi
  pair_version "$5" "$released"
}

pushed_tag() {
  local prefix=$1 head tags candidate commit shown
  head=$(git rev-parse HEAD) || fail_error "reading HEAD failed"
  tags=$(git tag --list "$prefix*" --contains HEAD --sort=-v:refname) ||
    fail_error "listing the $prefix* tags on HEAD failed"
  for candidate in $tags; do
    commit=$(git rev-parse "$candidate^{commit}") ||
      fail_error "reading the commit of tag $(quote_all "$candidate") failed"
    if [ "$commit" = "$head" ]; then
      if ! is_release_version "$prefix" "${candidate#"$prefix"}"; then
        printf -v shown '%q' "$candidate"
        echo "::error::release-push.sh $command: $shown, the release tag for this checkout, is not ${prefix}$(version_shape "$prefix"); refusing it" >&2
        return 1
      fi
      echo "$candidate"
      return 0
    fi
  done
}

built_roles=(architect planner implementer tester reviewer merger controller)
built_plugins='legion|superpowers|compound-engineering'
declare -A skill_scripts=(
  [executing-plans]='task-done task-start'
  [subagent-driven-development]='review-package sdd-workspace task-brief'
)
declare -A skill_siblings=([executing-plans]='subagent-driven-development')

check_built() {
  local tar_file=$1 shown_tar names listing i member mode shown need role skill sibling script roles root
  local -a members modes
  local -A regular=() executable=() role_agents=()
  roles=$(IFS='|' && printf '%s' "${built_roles[*]}")
  root="legion/roles/($roles)"
  shown_tar=$(quote_all "$tar_file")
  names=$(tar -tf "$tar_file") || fail_error "listing $shown_tar failed"
  listing=$(tar -tvf "$tar_file") || fail_error "listing $shown_tar failed"
  [ -n "$names" ] || fail_error "$shown_tar holds no member"
  mapfile -t members <<<"$names"
  mapfile -t modes <<<"$listing"
  if [ "${#members[@]}" != "${#modes[@]}" ]; then
    fail_error "$shown_tar lists ${#members[@]} names but ${#modes[@]} entries; refusing it"
  fi
  for i in "${!members[@]}"; do
    member=${members[i]} mode=${modes[i]%% *}
    shown="member $(quote_all "$member") of $shown_tar"
    case $mode in
      -* | d*) ;;
      l*) fail_error "$shown is a symlink; only regular files and directories are accepted" ;;
      h*) fail_error "$shown is a hard link; only regular files and directories are accepted" ;;
      *) fail_error "$shown is of type '${mode:0:1}', not a regular file or a directory" ;;
    esac
    if [[ $member == /* ]]; then
      fail_error "$shown is an absolute path"
    fi
    if [[ /$member/ == */../* ]]; then
      fail_error "$shown has a '..' component"
    fi
    if ! [[ $member =~ ^(dist|legion)(/[A-Za-z0-9._-]+)*/?$ ]]; then
      fail_error "$shown is not dist, legion or a path under them in letters, digits, '.', '_' and '-'"
    fi
    if [[ $member == legion/* ]] && ! {
      [[ $member =~ ^legion/(roles/(($roles)/)?)?$ ]] ||
        [[ $member =~ ^$root/($built_plugins)/(\.claude-plugin/(plugin\.json)?|skills/.*)?$ ]] ||
        [[ $member =~ ^$root/legion/(agents/.*|hooks/(hooks\.json)?)$ ]] ||
        [[ $member =~ ^$root/(superpowers|compound-engineering)/LICENSE$ ]]
    }; then
      fail_error "$shown is no part of a role's generated plugins, legion/roles/<role>/<plugin>: each plugin's .claude-plugin/plugin.json and skills/, legion's agents/ and hooks/hooks.json, and another plugin's LICENSE"
    fi
    if [[ $mode == -* ]]; then
      if [ "${mode:3:1}${mode:6:1}${mode:9:1}" != --- ]; then
        if [ "$mode" != -rwxr-xr-x ] ||
          ! [[ $member =~ ^$root/superpowers/skills/([a-z-]+)/scripts/([a-z-]+)$ ]] ||
          [[ " ${skill_scripts[${BASH_REMATCH[2]}]:-} " != *" ${BASH_REMATCH[3]} "* ]]; then
          fail_error "$shown has the mode $mode, with an execute, setuid, setgid or sticky bit; no file of the plugin is executable but a script a skill runs by its path, which is -rwxr-xr-x"
        fi
        executable[$member]=1
      fi
      [[ $member =~ ^legion/roles/([^/]+)/legion/agents/ ]] && role_agents[${BASH_REMATCH[1]}]=1
      regular[$member]=1
    fi
  done
  for need in dist/envoy-channel.js dist/session-hook.js dist/session-title-hook.js dist/dispatch.js \
    dist/THIRD_PARTY_NOTICES; do
    if [ -z "${regular[$need]:-}" ]; then
      fail_error "$shown_tar lacks $need, a file every build of the plugin holds"
    fi
  done
  for role in "${built_roles[@]}"; do
    for need in "legion/roles/$role/"{legion,superpowers,compound-engineering}/.claude-plugin/plugin.json \
      "legion/roles/$role/"{superpowers,compound-engineering}/LICENSE "legion/roles/$role/legion/hooks/hooks.json"; do
      if [ -z "${regular[$need]:-}" ]; then
        fail_error "$shown_tar lacks $need, a file every build of the plugin holds"
      fi
    done
    if [ -z "${role_agents[$role]:-}" ]; then
      fail_error "$shown_tar holds no file under legion/roles/$role/legion/agents/, which every build of the plugin fills"
    fi
    for skill in "${!skill_scripts[@]}"; do
      [ -n "${regular[legion/roles/$role/superpowers/skills/$skill/SKILL.md]:-}" ] || continue
      for sibling in ${skill_siblings[$skill]:-}; do
        if [ -z "${regular[legion/roles/$role/superpowers/skills/$sibling/SKILL.md]:-}" ]; then
          fail_error "$shown_tar gives the $role the superpowers skill $skill without $sibling, whose scripts it runs by their path"
        fi
      done
      for script in ${skill_scripts[$skill]}; do
        need=legion/roles/$role/superpowers/skills/$skill/scripts/$script
        if [ -z "${executable[$need]:-}" ]; then
          fail_error "$shown_tar lacks $need as a file every user may execute (-rwxr-xr-x), which the $skill skill of the $role's row runs by its path"
        fi
      done
    done
  done
}

extract_built() {
  local tar_file=$1 root shown_tar
  case $tar_file in /*) ;; *) tar_file=$PWD/$tar_file ;; esac
  shown_tar=$(quote_all "$tar_file")
  root=$(git rev-parse --show-toplevel) || fail_error "finding the repository's root failed"
  cd "$root"
  check_built "$tar_file"
  rm -rf packages/claude-envoy/dist packages/claude-envoy/legion
  tar -xf "$tar_file" -C packages/claude-envoy --no-same-owner || fail_error "extracting $shown_tar into packages/claude-envoy failed"
}

legion_targets() {
  local file listed entry
  local -a entries targets=()
  file="$(dirname -- "${BASH_SOURCE[0]}")/../go-release-targets.json"
  if ! listed=$(jq -r '.legion | if type == "array" then .[] | tojson else error("its legion key is no list") end' "$file" 2>&1); then
    echo "::error file=.github/go-release-targets.json::release-push.sh legion-targets: could not read the legion targets of $file: $listed" >&2
    exit 1
  fi
  if [ -z "$listed" ]; then
    echo "::error file=.github/go-release-targets.json::release-push.sh legion-targets: .github/go-release-targets.json lists no legion target; refusing the list" >&2
    exit 1
  fi
  mapfile -t entries <<<"$listed"
  for entry in "${entries[@]}"; do
    if ! [[ $entry =~ ^\"([a-z0-9]+/[a-z0-9]+)\"$ ]]; then
      echo "::error file=.github/go-release-targets.json::release-push.sh legion-targets: the legion target $entry is not <os>/<arch>, two names of lower-case letters and digits on each side of one /; refusing the list" >&2
      exit 1
    fi
    targets+=("${BASH_REMATCH[1]}")
  done
  printf '%s\n' "${targets[@]}"
}

check_hand_over() {
  local dir=$1 what=$2 file entry listed refused=false missing=() irregular=() unlisted=()
  shift 2
  for file in "$@"; do
    if [ -z "$file" ] || [ "$file" = . ] || [ "$file" = .. ] || [[ $file == */* ]]; then
      fail_error "$(quote_all "$file") is not a file name: each <file> is a name in <dir>, with no /"
    fi
  done
  if [ ! -d "$dir" ] || [ -L "$dir" ]; then
    fail_error "$(quote_all "$dir") is not a directory"
  fi

  for file in "$@"; do
    if [ -L "$dir/$file" ] || { [ -e "$dir/$file" ] && [ ! -f "$dir/$file" ]; }; then
      irregular+=("$file")
    elif [ ! -e "$dir/$file" ]; then
      missing+=("$file")
    fi
  done
  if ! find "$dir" -mindepth 1 -print0 | sort -z |
    while IFS= read -r -d '' entry; do
      entry=${entry#"$dir"/}
      listed=false
      for file in "$@"; do
        [ "$file" != "$entry" ] || listed=true
      done
      "$listed" || unlisted+=("$entry")
    done; then
    fail_error "listing $(quote_all "$dir") failed"
  fi

  if [ ${#missing[@]} -gt 0 ]; then
    echo "::error::release-push.sh $command: $(quote_all "$dir") lacks $(quote_all "${missing[@]}")" >&2
    refused=true
  fi
  for file in "${irregular[@]}"; do
    echo "::error::release-push.sh $command: $(quote_all "$file") in $(quote_all "$dir") is not a regular file" >&2
    refused=true
  done
  if [ ${#unlisted[@]} -gt 0 ]; then
    echo "::error::release-push.sh $command: $(quote_all "$dir") holds what $what: $(quote_all "${unlisted[@]}")" >&2
    refused=true
  fi
  if "$refused"; then
    exit 1
  fi
}

handed_version() {
  is_release_version "$1" "$2" ||
    fail_error "version $(quote_all "$2") is not $(version_rule "$1"); refusing it"
}

handed_tag() {
  local prefix=$1 version=$2 dir=${3%/}
  shift 3
  check_hand_over "$dir" "the release does not ship" "$@"
  printf '%s\n' "$prefix$version"
}

run_commit_sha() {
  is_commit_sha "${GITHUB_SHA:-}" ||
    fail_error "GITHUB_SHA names the commit this run releases; $(quote_all "${GITHUB_SHA:-}") is not 40 lower-case hex"
  local sha=${RELEASE_SHA:-$GITHUB_SHA}
  [[ "$sha" == "$GITHUB_SHA" ]] ||
    fail_error "RELEASE_SHA does not match GITHUB_SHA, the run's source commit"
  printf '%s\n' "$sha"
}

readonly pin_branch=release-pin
readonly pins_file=packages/envoy/scripts/dispatch-build-pins.txt
readonly pin_tag_prefix=legion-envoy-v

pin_commit_for() {
  local tag=$1 listed mode text blob scratch tree date
  release_commit=$(git rev-parse -q --verify "refs/tags/$tag^{commit}") ||
    fail_error "this clone has no tag $(quote_all "$tag")"
  [ -z "${2:-}" ] || [ "$release_commit" = "$2" ] ||
    fail_error "the tag $(quote_all "$tag") names $release_commit, not the run's commit $2"
  listed=$(git ls-tree "$release_commit" -- "$pins_file") || fail_error "reading $pins_file at $release_commit failed"
  [[ $listed =~ ^(100644|100755)\ blob\ [0-9a-f]{40}$'\t' ]] ||
    fail_error "$release_commit holds no regular file $pins_file"
  mode=${listed%% *}
  text=$(git cat-file blob "$release_commit:$pins_file") || fail_error "reading $pins_file at $release_commit failed"
  pinned=$(printf '%s\n' "$text" | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p')
  is_commit_sha "$pinned" ||
    fail_error "$pins_file at $release_commit gives PREVIOUS_RELEASE_COMMIT no single commit of 40 lower-case hex"
  pin_message="ci(dispatch): the two-build tests' previous release is $tag"
  blob=$(printf '%s\n' "$text" | sed "s/^PREVIOUS_RELEASE_COMMIT=.*/PREVIOUS_RELEASE_COMMIT=$release_commit/" |
    git hash-object -w --stdin) || fail_error "writing the moved $pins_file failed"
  scratch=$(mktemp -d)
  on_exit_remove "$scratch"
  GIT_INDEX_FILE=$scratch/index git read-tree "$release_commit" || fail_error "reading the tree of $release_commit failed"
  GIT_INDEX_FILE=$scratch/index git update-index --cacheinfo "$mode,$blob,$pins_file" || fail_error "moving $pins_file in the index failed"
  tree=$(GIT_INDEX_FILE=$scratch/index git write-tree) || fail_error "writing the tree failed"
  rm -rf -- "$scratch"
  date=$(git -c log.showSignature=false log -1 --format=%cI "$release_commit") || fail_error "reading the date of $release_commit failed"
  pin_commit=$(GIT_AUTHOR_NAME='github-actions[bot]' GIT_AUTHOR_EMAIL='41898282+github-actions[bot]@users.noreply.github.com' \
    GIT_COMMITTER_NAME='github-actions[bot]' GIT_COMMITTER_EMAIL='41898282+github-actions[bot]@users.noreply.github.com' \
    GIT_AUTHOR_DATE=$date GIT_COMMITTER_DATE=$date \
    git -c i18n.commitEncoding=UTF-8 commit-tree --no-gpg-sign "$tree" -p "$release_commit" -m "$pin_message") ||
    fail_error "writing the commit failed"
}

genuine_pin() {
  local head=$1 held=$2 candidate expected
  while IFS= read -r candidate; do
    expected=$( (exit_removes=(); pin_commit_for "$candidate" && printf '%s\n' "$pin_commit") 2> /dev/null) || continue
    [ "$expected" = "$head" ] && return 0
  done < <(git tag --points-at "$held" --list "$pin_tag_prefix*")
  return 1
}

checkout_run_commit() {
  local sha
  sha=$(run_commit_sha)
  git checkout --force --detach "$sha" >&2
  git clean -ffdx >&2
}

added_in_group() {
  local path=$1 rev=HEAD commit status from to renamed
  while :; do
    commit=$(git --literal-pathspecs log -1 --diff-filter=A --format=%H "$rev" -- "$path") ||
      fail_error "reading the commit that added $(quote_all "$path") failed"
    if [ -n "$commit" ] && [ -z "${in_group[$commit]:-}" ]; then
      return 1
    fi
    renamed=''
    if ! git diff-tree -r -z -M --root --no-commit-id --name-status "$commit" |
      while IFS= read -r -d '' status; do
        if [[ $status == R* ]]; then
          IFS= read -r -d '' from && IFS= read -r -d '' to
          [[ $to != "$path" ]] || renamed=$from
        else
          IFS= read -r -d '' to
        fi
      done; then
      fail_error "reading what commit $commit changed failed"
    fi
    [ -n "$renamed" ] || return 0
    path=$renamed rev=$commit^
  done
}

package_dir_re='^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$'

tag_prefix_re='^[A-Za-z0-9._-]+$'

check_package_dirs() {
  local dir
  [ $# -gt 0 ] || fail_error "no package directory given; each is a relative path of letters, digits, '.', '_' and '-'"
  for dir in "$@"; do
    if ! [[ $dir =~ $package_dir_re ]]; then
      fail_error "package directory $(quote_all "$dir") is not a relative path of letters, digits, '.', '_' and '-'"
    fi
  done
}

declare -A in_group=()

group_commits() {
  local prefix=$1 version=$2 tags candidate tag_version commit
  local -a lower=()
  in_group=()
  tags=$(git tag --list "$prefix*") || fail_error "listing the $prefix* tags failed"
  for candidate in $tags; do
    tag_version=${candidate#"$prefix"}
    is_plain_version "$tag_version" || continue
    version_gt "$version" "$tag_version" || continue
    lower+=("$candidate")
  done
  if ! git rev-list HEAD --not "${lower[@]}" | while IFS= read -r commit; do in_group[$commit]=1; done; then
    fail_error "listing the commits HEAD holds that no lower $prefix tag holds failed"
  fi
}

changie_config_at_head() {
  local listed
  listed=$(git ls-tree HEAD -- "$1/.changie.yaml") ||
    fail_error "reading whether HEAD holds $1/.changie.yaml failed"
  [ -n "$listed" ]
}

fragments_of() {
  local dir=$1 entry meta path
  local -a unexpected=()
  fragments=()
  if ! git ls-tree -z HEAD -- "$dir/.changes/unreleased/" |
    while IFS= read -r -d '' entry; do
      meta=${entry%%$'\t'*} path=${entry#*$'\t'}
      if ! [[ $meta == 100644\ blob\ * || $meta == 100755\ blob\ * ]] || [[ $path != *.yaml ]]; then
        unexpected+=("$path")
        continue
      fi
      [[ $path != *[$'\t\n']* ]] || fail_error "fragment $(quote_all "$path") has a tab or a newline in its name; rename it"
      fragments+=("$path")
    done; then
    fail_error "listing the fragments of $dir at HEAD failed, so none of them was read"
  fi
  if [ ${#unexpected[@]} -gt 0 ]; then
    printf '%s\0' "${unexpected[@]}" | LC_ALL=C sort -z | mapfile -d '' -t unexpected ||
      fail_error "sorting the entries of $dir/.changes/unreleased/ failed"
    fail_error "$(quote_all "${unexpected[@]}") at HEAD: each entry in a package's .changes/unreleased/ must be a regular file whose name ends in .yaml, a changie fragment, or no release renders it; move it, rename it or remove it. Move or rename a fragment in one commit, with git mv: a fragment removed in one commit and added again in another is a new entry, which the release after it ships"
  fi
}

unlisted_files() {
  local dir path listed=' '
  unlisted=()
  for dir in "$@"; do
    listed+="$dir "
  done
  if ! git ls-tree -r -z --name-only HEAD -- packages/ |
    while IFS= read -r -d '' path; do
      [[ $path =~ ^(packages/[^/]+)/\.changes/ ]] || continue
      [[ $listed == *" ${BASH_REMATCH[1]} "* ]] || unlisted+=("$path")
    done; then
    fail_error "listing the files HEAD holds under packages/ failed, so none of them was read"
  fi
  if [ ${#unlisted[@]} -gt 0 ]; then
    printf '%s\0' "${unlisted[@]}" | LC_ALL=C sort -z | mapfile -d '' -t unlisted ||
      fail_error "sorting the files under packages/ failed"
  fi
}

unlisted_message() {
  printf '%s at HEAD: each is under the .changes/ of a package this command was not given, here %s, and it reads the fragments of the packages it is given alone, so no release renders it and it stays where it is; remove it, or give its package a .changie.yaml and a CHANGELOG.md and add it to .github/changelog-packages' "$(quote_all "${unlisted[@]}")" "$(quote_all "$@")"
}

render_notes() {
  local package_dir=$1 out=$2 fragment render status=0
  shift 2
  render=$(mktemp -d) || {
    changie_output='making a directory to render in failed, so changie did not run'
    return 2
  }
  mkdir -p "$render/.changes/unreleased" || status=2
  git show "HEAD:$package_dir/.changie.yaml" > "$render/.changie.yaml" || status=2
  for fragment in "$@"; do
    git show "HEAD:$fragment" > "$render/.changes/unreleased/${fragment##*/}" || status=2
  done
  if [ "$status" != 0 ]; then
    changie_output="putting $package_dir's .changie.yaml and fragments, as HEAD holds them, where changie renders them failed, so changie did not run"
  elif changie_output=$(cd "$render" && changie batch 0.0.0 2>&1 </dev/null); then
    if [ -n "$out" ] && ! cp "$render/.changes/0.0.0.md" "$out"; then
      changie_output="copying the notes changie rendered to $out failed"
      status=2
    fi
  else
    status=1
  fi
  rm -rf "$render"
  return "$status"
}

provider_pins=packages/envoy/infra/aws-provider/pins.json

provider_version_at() {
  local listed found
  listed=$(git ls-tree "$1" -- "$provider_pins") ||
    fail_error "reading whether $1 holds $provider_pins failed"
  [ -n "$listed" ] || return 0
  found=$(git show "$1:$provider_pins" | jq -er '.version | strings') ||
    fail_error "reading the version of $provider_pins at $1 failed"
  is_provider_version "$found" ||
    fail_error "$provider_pins at $1 holds the version $(quote_all "$found"), not $(version_rule "$provider_prefix")"
  printf '%s\n' "$found"
}

provider_readme=packages/envoy/infra/README.md

provider_contract() {
  local readme text status=0
  readme=$(git show "$1:$provider_readme") || fail_error "reading $provider_readme at $1 failed"
  text=$(awk '
    found && /^```/ { fence = !fence }
    found && !fence && /^(#|##|###|####) / { exit }
    found { if (NF == 0) { if (started) blank++; next } for (; blank > 0; blank--) print ""; print; started = 1; next }
    $0 == "#### The consumer contract" { found = 1 }
    END { if (!found) exit 3 }
  ' <<<"$readme") || status=$?
  [ "$status" != 3 ] ||
    fail_error "$provider_readme at $1 holds no heading line '#### The consumer contract', the text an AWS provider section copies"
  [ "$status" = 0 ] || fail_error "reading the consumer contract of $provider_readme at $1 failed"
  [ -n "$text" ] || fail_error "the '#### The consumer contract' section of $provider_readme at $1 holds no text"
  printf '%s\n' "$text"
}

version_args() {
  local usage="usage: release-push.sh $command <tag-prefix> [--first-npm <npm package>] [--expect <X.Y.Z>] [--patch-path <path>]... -- <paths>..."
  if [ $# -lt 1 ] || [[ $1 == -* ]]; then
    echo "::error::release-push.sh $command: a tag prefix is needed; $usage" >&2
    exit 2
  fi
  prefix=$1
  shift
  if ! [[ $prefix =~ $tag_prefix_re ]]; then
    echo "::error::release-push.sh $command: tag prefix $(quote_all "$prefix") holds more than letters, digits, '.', '_' and '-'; refusing it" >&2
    exit 2
  fi
  first_npm='' expect=''
  bump_args=()
  while [ $# -gt 0 ]; do
    case $1 in
      --first-npm | --expect | --patch-path)
        if [ $# -lt 2 ]; then
          echo "::error::release-push.sh $command: $1 needs a value; $usage" >&2
          exit 2
        fi
        case $1 in
          --first-npm) first_npm=$2 ;;
          --expect)
            if ! is_plain_version "$2"; then
              echo "::error::release-push.sh $command: --expect $(quote_all "$2") is not X.Y.Z, each field a number without leading zeros; refusing it" >&2
              exit 2
            fi
            expect=$2
            ;;
          --patch-path) bump_args+=(--patch-path "$2") ;;
        esac
        shift 2
        ;;
      --) shift; break ;;
      *) echo "::error::release-push.sh $command: unknown option $(quote_all "$1"); $usage" >&2; exit 2 ;;
    esac
  done
  paths=("$@")
}

section_sha256() {
  awk '
    { sub(/\r$/, ""); lines[NR] = $0 }
    END {
      first = 1
      while (first <= NR && lines[first] ~ /^[ \t]*$/) first++
      last = NR
      while (last >= first && lines[last] ~ /^[ \t]*$/) last--
      for (i = first; i <= last; i++) print lines[i]
    }
  ' "$1" | sha256sum | cut -d' ' -f1
}

body_section() {
  section_heading=$1 awk '
    { line = $0; sub(/[ \t\r]+$/, "", line) }
    on && /^##? / { exit }
    on { print }
    line == ENVIRON["section_heading"] { on = 1 }
  ' "$2"
}

case "$command" in
  tag)
    version=${2:?version}
    tag=${3:?tag}
    prefix=''
    [[ $tag != "$provider_prefix"* ]] || prefix=$provider_prefix
    is_release_version "$prefix" "$version" ||
      fail_error "the release version $(quote_all "$version") is not $(version_rule "$prefix"); refusing it"
    [ -z "$prefix" ] || [ "$tag" = "$prefix$version" ] ||
      fail_error "the tag $(quote_all "$tag") is not $prefix$version, the tag of version $version; refusing it"
    sha=$(run_commit_sha)
    git fetch origin 'refs/tags/*:refs/tags/*'
    if git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
      tagged_commit=$(git rev-parse "$tag^{commit}")
      if [ "$tagged_commit" != "$sha" ]; then
        fail_error "tag $tag already exists on $tagged_commit, not $sha, the commit this run releases"
      fi
      echo "Tag $tag already exists for version $version; reusing it"
    else
      git tag "$tag" "$sha"
    fi
    ;;
  tagged)
    pushed_tag "${2:?tag prefix}"
    ;;
  pair-version)
    [ $# -ge 2 ] && [ $# -le 3 ] ||
      fail_error "usage: release-push.sh pair-version <tag-prefix> [<released version>]"
    pair_version "$2" "${3:-}"
    ;;
  plugin-pair)
    [ $# -eq 1 ] ||
      fail_error "takes no argument, reading PI_ENVOY_* and PI_LEGION_* from the environment; usage: release-push.sh plugin-pair"
    pi_envoy=$(pair_member "${PI_ENVOY_RESULT:-}" "${PI_ENVOY_SKIP:-}" "${PI_ENVOY_RELEASED:-}" "${PI_ENVOY_VERSION:-}" pi-envoy-v)
    pi_legion=$(pair_member "${PI_LEGION_RESULT:-}" "${PI_LEGION_SKIP:-}" "${PI_LEGION_RELEASED:-}" "${PI_LEGION_VERSION:-}" pi-legion-v)
    ok=true
    if [ -z "$pi_envoy" ]; then
      echo "::warning::@sjawhar/pi-envoy had a release in this run that did not publish, so legion is not released and the worker image is not attested" >&2
      ok=false
    fi
    if [ -z "$pi_legion" ]; then
      echo "::warning::@sjawhar/pi-legion had a release in this run that did not publish, so legion is not released and the worker image is not attested" >&2
      ok=false
    fi
    printf 'ok=%s\npi_envoy_version=%s\npi_legion_version=%s\n' "$ok" "$pi_envoy" "$pi_legion"
    ;;
  version)
    shift
    version_args "$@"
    summary_line='' on_head=false
    tag=$(pushed_tag "$prefix")
    if [ -n "$tag" ]; then
      version=${tag#"$prefix"}
      skip=false on_head=true
      log="Releasing $tag, already pushed for this checkout"
    else
      prev_tag=$(newest_tag "$prefix")
      if [ -n "$prev_tag" ]; then
        prev_version=${prev_tag#"$prefix"}
        range="$prev_tag..HEAD"
      elif [ -n "$first_npm" ]; then
        command -v jq >/dev/null ||
          fail_error "jq is not on PATH, and this command reads npm's JSON answer with it, so npm was not asked for $first_npm's version"
        npm_out=$(mktemp)
        on_exit_remove "$npm_out"
        npm_err=$(mktemp)
        on_exit_remove "$npm_err"
        if npm view --json "$first_npm" version >"$npm_out" 2>"$npm_err"; then
          prev_version=$(jq -er 'if type == "string" then . else error("no version string") end' "$npm_out") || {
            echo "::error::release-push.sh version: npm view --json $first_npm answered no version string, so the version npm carries is unknown; its answer follows" >&2
            cat "$npm_out" >&2
            exit 1
          }
        else
          npm_code=$(jq -r '.error.code // empty' "$npm_out" 2>/dev/null) || npm_code=''
          if [ "$npm_code" = E404 ]; then
            prev_version=0.0.0
          else
            echo "::error::release-push.sh version: npm view $first_npm failed with ${npm_code:-no error code in its JSON answer}, not E404, so the version npm carries is unknown; npm's own output follows" >&2
            cat "$npm_out" "$npm_err" >&2
            exit 1
          fi
        fi
        range=HEAD
      else
        echo "::error::release-push.sh version: no $prefix* tag; a release line starts from a tag (push ${prefix}0.0.0 on the first release's parent commit)" >&2
        exit 1
      fi
      next=$("$(dirname "${BASH_SOURCE[0]}")/release-bump.sh" "$prev_version" "$range" "${bump_args[@]}" -- "${paths[@]}") || {
        status=$?
        case $status in 3 | 4) exit 1 ;; *) exit "$status" ;; esac
      }
      since=${prev_tag:-the beginning}
      case $next in
        empty)
          version='' tag='' skip=true
          log="No commits in the release's paths since $since"
          ;;
        none)
          version='' tag='' skip=true
          log="::notice title=No release published::No version-bumping commits since $since"
          summary_line="**No release published** — No version-bumping commits since $since"
          ;;
        *)
          version=$next tag=$prefix$next skip=false
          log="Bumping ${prev_tag:-v$prev_version} -> $prefix$next"
          ;;
      esac
    fi
    if [ -n "$expect" ]; then
      if $skip; then result='nothing to release'; else result=$version; fi
      if [ "$result" != "$expect" ]; then
        lead="release-push.sh version: the build job handed v$expect"
        if $skip; then
          echo "::notice title=Nothing left to release::$lead; the tags now give nothing to release: another run took the tag first, and nothing of this checkout is left to release" >&2
          exit 3
        elif $on_head; then
          echo "::notice title=Released by another run::$lead; another run took the tag first and released this checkout as $tag" >&2
          exit 3
        fi
        echo "::notice title=Version taken by another run::$lead; the tags now give $version: another run took the tag first, and this checkout holds commits no release holds yet, so a new run must compute the version again and build them" >&2
        exit 4
      fi
    fi
    if [ -n "$version" ] && ! is_plain_version "$version"; then
      echo "::error::release-push.sh version: the version $(quote_all "$version") is not X.Y.Z; refusing it" >&2
      exit 1
    fi
    echo "$log" >&2
    if [ -n "$summary_line" ] && [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
      printf '%s\n' "$summary_line" >> "$GITHUB_STEP_SUMMARY"
    fi
    printf 'version=%s\ntag=%s\nskip=%s\n' "$version" "$tag" "$skip"
    ;;
  version-paths)
    shift
    version_args "$@"
    if [ ${#paths[@]} -gt 0 ]; then
      printf '%s\0' "${paths[@]}"
    fi
    ;;
  release)
    shift
    usage='usage: release-push.sh release [--notes <text>] [--upload-to-published] <tag> <title> <asset>...'
    notes=(--generate-notes)
    upload_to_published=false
    while [ $# -gt 0 ]; do
      case $1 in
        --notes)
          if [ $# -lt 2 ]; then
            echo "::error::release-push.sh release: --notes needs a text; $usage"
            exit 2
          fi
          notes=(--notes "$2")
          shift 2
          ;;
        --upload-to-published) upload_to_published=true; shift ;;
        -*) echo "::error::release-push.sh release: unknown option $1; $usage"; exit 2 ;;
        *) break ;;
      esac
    done
    if [ $# -lt 3 ]; then
      echo "::error::release-push.sh release: a tag, a title and at least one asset are needed; $usage"
      exit 2
    fi
    tag=$1 title=$2
    shift 2
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    is_draft=$(gh_wait_reset --stderr /dev/null gh api "repos/$repo/releases/tags/$tag" --jq .draft) &&
      viewed=0 || viewed=$?
    [ "$viewed" -ne 75 ] || exit 1
    if [ "$viewed" -ne 0 ]; then
      is_draft=$(gh_wait_reset --stderr /dev/null gh api graphql \
        -f query='query($owner: String!, $name: String!, $tag: String!) { repository(owner: $owner, name: $name) { release(tagName: $tag) { isDraft } } }' \
        -f owner="${repo%%/*}" -f name="${repo#*/}" -f tag="$tag" \
        --jq '.data.repository.release | if . == null then "none" else .isDraft end') && viewed=0 || viewed=$?
      [ "$viewed" -ne 75 ] || exit 1
    fi
    if [ "$viewed" -ne 0 ] || [ "$is_draft" = none ]; then
      leak_guard 'the release create' "$@" -- "$tag" "$title" "${notes[@]}"
      gh_wait_reset gh release create "$tag" "$@" --repo "$repo" --title "$title" "${notes[@]}" \
        --verify-tag
      exit 0
    fi
    case $is_draft in
      true)
        leak_guard 'the asset upload to the draft release' "$@" --
        gh_wait_reset gh release upload "$tag" "$@" --repo "$repo" --clobber || {
          echo "::error::Uploading this run's assets to the draft release $tag failed; the draft is left unpublished."
          exit 1
        }
        draft=$(gh_wait_reset gh release view "$tag" --repo "$repo" --json name,body -q '.name, .body') || {
          echo "::error::Reading the draft release $tag back before publishing it failed; it is left unpublished."
          exit 1
        }
        leak_guard 'the draft release publish' -- "$draft"
        gh_wait_reset gh release edit "$tag" --repo "$repo" --draft=false || {
          echo "::error::Publishing the draft release $tag failed; it holds this run's assets and is still a draft."
          exit 1
        }
        echo "Published the draft release $tag with this run's assets"
        ;;
      false)
        if [ "$upload_to_published" = true ]; then
          leak_guard 'the asset upload to the published release' "$@" --
          gh_wait_reset gh release upload "$tag" "$@" --repo "$repo" --clobber || {
            echo "::error::Uploading this run's assets to the published release $tag failed."
            exit 1
          }
          echo "Release $tag already exists; uploaded this run's assets over its own"
        else
          echo "Release $tag already exists; reusing it"
        fi
        ;;
      *)
        printf -v shown '%q' "$is_draft"
        echo "::error::GitHub's release lookup for $tag answered $shown for isDraft, not true or false"
        exit 1
        ;;
    esac
    ;;
  add-asset)
    usage='usage: release-push.sh add-asset <tag> <asset>'
    if [ $# -ne 3 ]; then
      echo "::error::release-push.sh add-asset: a tag and one asset are needed; $usage" >&2
      exit 2
    fi
    tag=$2 asset=$3 name=${3##*/}
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    answers=$(mktemp -d)
    on_exit_remove "$answers"
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    draft=$(gh_wait_reset --stderr "$answers/read" gh api "repos/$repo/releases/tags/$tag" --jq .draft) &&
      looked=0 || looked=$?
    if [ "$looked" -ne 0 ]; then
      if grep -qF '(HTTP 404)' "$answers/read"; then
        fail_error "$tag is no published release, so nothing was put on it"
      fi
      cat "$answers/read" >&2
      fail_error "GitHub's release lookup for $tag failed, as gh says above, so nothing was put on it"
    fi
    [ "$draft" = false ] ||
      fail_error "GitHub's release lookup for $tag answered $(quote_all "$draft") for draft, not false, so nothing was put on it"
    leak_guard 'the new asset upload to the published release' "$asset" --
    uploaded=0
    gh_wait_reset gh release upload "$tag" "$asset" --repo "$repo" || uploaded=$?
    if [ "$uploaded" -eq 0 ]; then
      echo "Put $name on the published release $tag"
      exit 0
    fi
    names=$(gh_wait_reset gh api "repos/$repo/releases/tags/$tag" --jq '.assets[].name') &&
      looked=0 || looked=$?
    if [ "$looked" -eq 0 ] && grep -qxF -- "$name" <<< "$names"; then
      echo "release-push.sh add-asset: $tag holds an asset named $name already, and it was not replaced; compare it with $(quote_all "$asset")" >&2
      exit 3
    fi
    fail_error "uploading $name to the published release $tag failed, as gh says above"
    ;;
  release-gaps)
    usage='usage: release-push.sh release-gaps <tag> <dir> <file>...'
    [ $# -ge 4 ] || fail_error "a tag, a directory and at least one file are needed; $usage"
    tag=$2 dir=${3%/}
    shift 3
    for name in "$@"; do
      { [[ $name =~ ^[A-Za-z0-9._-]+$ ]] && [ "$name" != SHA256SUMS ]; } ||
        fail_error "$(quote_all "$name") is not a file name of letters, digits, '.', '_' and '-' other than SHA256SUMS, which this command writes; refusing it"
      [ -f "$dir/$name" ] && [ ! -L "$dir/$name" ] || fail_error "$(quote_all "$dir/$name") is not a regular file"
    done
    [ ! -e "$dir/SHA256SUMS" ] || fail_error "$(quote_all "$dir") already holds a SHA256SUMS, which this command writes"
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    answers=$(mktemp -d)
    on_exit_remove "$answers"
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    held=$(gh_wait_reset --stderr "$answers/read" gh api "repos/$repo/releases/tags/$tag" --jq '.draft, .assets[].name') &&
      looked=0 || looked=$?
    if [ "$looked" -ne 0 ]; then
      if ! grep -qF '(HTTP 404)' "$answers/read"; then
        cat "$answers/read" >&2
        fail_error "GitHub's release lookup for $tag failed, as gh says above, so nothing was written"
      fi
      (cd "$dir" && sha256sum -- "$@" > SHA256SUMS)
      published=false subjects=("$@") uploads=("$@" SHA256SUMS)
    else
      mapfile -t lines <<<"$held"
      [ "${lines[0]}" = false ] ||
        fail_error "GitHub's release lookup for $tag answered $(quote_all "${lines[0]}") for draft, not false"
      declare -A held_names=()
      for name in "${lines[@]:1}"; do
        held_names[$name]=1
      done
      missing=() present=()
      for name in "$@"; do
        if [ -n "${held_names[$name]:-}" ]; then present+=("$name"); else missing+=("$name"); fi
      done
      published=true subjects=("${missing[@]}") uploads=("${missing[@]}")
      if [ -n "${held_names[SHA256SUMS]:-}" ]; then
        gh_wait_reset gh release download "$tag" --repo "$repo" --dir "$answers/sums" --pattern SHA256SUMS >&2 ||
          fail_error "downloading SHA256SUMS of the release $tag failed, as gh says above"
        refused=()
        for name in "${missing[@]}"; do
          listed=$(awk -v n="$name" '$2 == n { print $1 }' "$answers/sums/SHA256SUMS")
          built=$(sha256sum -- "$dir/$name" | cut -d' ' -f1)
          if [ -z "$listed" ] || [[ $listed == *$'\n'* ]]; then
            refused+=("$name, which it does not list once")
          elif [ "$listed" != "$built" ]; then
            refused+=("$name, which it lists as $listed and this run built as $built")
          fi
        done
        if [ ${#refused[@]} -gt 0 ]; then
          joined=$(printf '%s; ' "${refused[@]}")
          fail_error "the published release $tag holds a SHA256SUMS, which is never changed, and it does not hold this run's ${joined%; }: nothing was uploaded"
        fi
      else
        if [ ${#present[@]} -gt 0 ]; then
          patterns=()
          for name in "${present[@]}"; do
            patterns+=(--pattern "$name")
          done
          gh_wait_reset gh release download "$tag" --repo "$repo" --dir "$answers/published" "${patterns[@]}" >&2 ||
            fail_error "downloading the files the published release $tag holds, to write its SHA256SUMS, failed, as gh says above"
        fi
        for name in "$@"; do
          if [ -n "${held_names[$name]:-}" ]; then
            printf '%s  %s\n' "$(sha256sum -- "$answers/published/$name" | cut -d' ' -f1)" "$name"
          else
            printf '%s  %s\n' "$(sha256sum -- "$dir/$name" | cut -d' ' -f1)" "$name"
          fi
        done > "$dir/SHA256SUMS"
        uploads+=(SHA256SUMS)
      fi
    fi
    echo "published=$published"
    echo "subjects<<SUBJECTS"
    [ ${#subjects[@]} -eq 0 ] || printf '%s\n' "${subjects[@]/#/$dir/}"
    echo "SUBJECTS"
    echo "files<<FILES"
    [ ${#uploads[@]} -eq 0 ] || printf '%s\n' "${uploads[@]/#/$dir/}"
    echo "FILES"
    ;;
  release-section)
    shift
    usage='usage: release-push.sh release-section [--after <heading> <sha256>] <tag> <heading> <content-file>'
    afters=()
    if [ "${1:-}" = --after ] && [ $# -ge 3 ]; then
      afters=("$2")
      after_sha256=$3
      shift 3
    fi
    if [ $# -ne 3 ]; then
      echo "::error::release-push.sh release-section: a tag, a heading and a content file are needed; $usage" >&2
      exit 2
    fi
    tag=$1 heading=$2 content=$3
    after=${afters[0]-}
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    for line in "$heading" "${afters[@]}"; do
      if [[ $line != '## '[^[:space:]]* ]] || [[ $line == *[[:space:]] ]] || [[ $line == *[$'\n\r']* ]]; then
        echo "::error::release-push.sh release-section: the heading $(quote_all "$line") is not a level-two heading line ('## ' and a title); refusing it" >&2
        exit 2
      fi
    done
    if [ -n "$after" ] && [[ ! $after_sha256 =~ ^[0-9a-f]{64}$ ]]; then
      echo "::error::release-push.sh release-section: --after $(quote_all "$after") names the digest $(quote_all "$after_sha256"), not 64 lower-case hex; refusing it" >&2
      exit 2
    fi
    if [ -n "$after" ] && [ "$after_sha256" = "$(sha256sum < /dev/null | cut -d' ' -f1)" ]; then
      echo "::error::release-push.sh release-section: --after $(quote_all "$after") names the digest of no text, which a body without that section matches too; refusing it" >&2
      exit 2
    fi
    section_dir=$(mktemp -d)
    on_exit_remove "$section_dir"
    if [ "$content" = - ]; then
      shown='standard input'
      content=$section_dir/content.md
      cat > "$content"
    else
      shown=$(quote_all "$content")
    fi
    [ -s "$content" ] ||
      fail_error "nothing to write into the $heading section of release $tag: $shown holds no content"
    body=$section_dir/body.md new=$section_dir/new-body.md held=$section_dir/held.md
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    for wait in 1 2 4 8 16 0; do
      if gh_wait_reset gh release view "$tag" --repo "$repo" --json body -q .body > "$body"; then
        [ -z "$after" ] && break
        body_section "$after" "$body" > "$held"
        [ "$(section_sha256 "$held")" = "$after_sha256" ] && break
        why="the $after section of the body GitHub gives is not the one an earlier step wrote (sha256 $after_sha256)"
      else
        why="GitHub's read of the release failed, as gh says above"
      fi
      if [ "$wait" = 0 ]; then
        fail_error "$why, in six reads with waits of 1, 2, 4, 8 and 16 seconds between them, so nothing was written into the $heading section of release $tag"
      fi
      echo "Release $tag: $why; reading it again in ${wait}s"
      sleep "$wait"
    done
    rest=$(section_heading=$heading awk '
      { line = $0; sub(/[ \t\r]+$/, "", line) }
      line == ENVIRON["section_heading"] { skip = 1; next }
      skip && /^##? / { skip = 0 }
      !skip
    ' "$body")
    if [ -n "$rest" ]; then
      printf '%s\n\n' "$rest" > "$new"
    else
      : > "$new"
    fi
    { printf '%s\n\n' "$heading"; cat "$content"; } >> "$new"
    if [ "$(<"$body")" = "$(<"$new")" ]; then
      echo "Release $tag already holds this $heading section"
      exit 0
    fi
    leak_guard 'the release-section body write' -- "$(<"$new")"
    gh_wait_reset gh release edit "$tag" --repo "$repo" --notes-file "$new"
    echo "Wrote the $heading section into the body of release $tag"
    ;;
  section-sha256)
    [ $# -eq 2 ] && awk '/[^[:space:]]/ { text = 1; exit } END { exit !text }' "$2" ||
      fail_error "usage: release-push.sh section-sha256 <content-file>, a file that holds a line of text"
    ! awk '/^##? / { found = 1; exit } END { exit !found }' "$2" ||
      fail_error "$(quote_all "$2") holds a line starting '# ' or '## ', which would end its section in a release body before its content ends; refusing it"
    section_sha256 "$2"
    ;;
  aws-provider-decision | aws-provider-wanted)
    usage="usage: release-push.sh $command <tag> <identity> <record> <file>..."
    [ $# -ge 5 ] || fail_error "a tag, a source identity, a record and at least one file are needed; $usage"
    tag=$2 identity=$3 record=$4
    shift 4
    { [[ $tag == "$provider_prefix"* ]] && is_provider_version "${tag#"$provider_prefix"}"; } ||
      fail_error "the tag $(quote_all "$tag") is not $provider_prefix$(version_shape "$provider_prefix"); refusing it"
    [[ $identity =~ ^[0-9a-f]{64}$ ]] ||
      fail_error "the source identity $(quote_all "$identity") is not 64 lower-case hex; refusing it"
    for name in "$record" "$@"; do
      [[ $name =~ ^[A-Za-z0-9._-]+$ ]] ||
        fail_error "$(quote_all "$name") is not a file name of letters, digits, '.', '_' and '-'; refusing it"
    done
    run_commit_sha >/dev/null
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    git fetch --tags origin >&2 || fail_error "fetching the tags of origin failed"
    tagged_commit=''
    if git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
      tagged_commit=$(git rev-parse "$tag^{commit}") || fail_error "reading the commit of tag $tag failed"
    fi
    if [ -z "$tagged_commit" ]; then
      echo "No tag $tag yet: this run builds its release" >&2
      echo action=build
      exit 0
    fi
    answers=$(mktemp -d)
    on_exit_remove "$answers"
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    held=$(gh_wait_reset --stderr "$answers/read" gh api "repos/$repo/releases/tags/$tag" --jq '.draft, .assets[].name') &&
      looked=0 || looked=$?
    if [ "$looked" -ne 0 ]; then
      if ! grep -qF '(HTTP 404)' "$answers/read"; then
        cat "$answers/read" >&2
        fail_error "GitHub's release lookup for $tag failed, as gh says above, so nothing was decided"
      fi
      if [ "$tagged_commit" != "$GITHUB_SHA" ]; then
        if [ "$command" = aws-provider-wanted ]; then
          echo "Tag $tag names $tagged_commit, not $GITHUB_SHA, and has no published release: release-aws-provider.yaml decides what to do with it" >&2
          echo action=finish
          exit 0
        fi
        fail_error "tag $tag names $tagged_commit, not $GITHUB_SHA, the commit this run builds, and has no published release: only a run at $tagged_commit finishes it, so nothing was built"
      fi
      echo "Tag $tag names this commit and has no published release: this run builds it and finishes that release" >&2
      echo action=finish
      exit 0
    fi
    mapfile -t lines <<<"$held"
    [ "${lines[0]}" = false ] ||
      fail_error "GitHub's release lookup for $tag answered $(quote_all "${lines[0]}") for draft, not false"
    declare -A held_names=()
    for name in "${lines[@]:1}"; do
      held_names[$name]=1
    done
    missing=()
    for name in "$@" "$record" SHA256SUMS; do
      [ -n "${held_names[$name]:-}" ] || missing+=("$name")
    done
    patterns=()
    for name in "$record" SHA256SUMS; do
      [ -z "${held_names[$name]:-}" ] || patterns+=(--pattern "$name")
    done
    if [ ${#patterns[@]} -gt 0 ]; then
      gh_wait_reset gh release download "$tag" --repo "$repo" --dir "$answers/files" "${patterns[@]}" >&2 ||
        fail_error "downloading $record and SHA256SUMS of the release $tag, those it holds, failed, as gh says above"
    fi
    sums=$answers/files/SHA256SUMS
    if [ -n "${held_names[SHA256SUMS]:-}" ]; then
      for name in "$@" "$record"; do
        count=$(awk -v n="$name" '$2 == n' "$sums" | wc -l)
        [ "$count" -eq 1 ] || fail_error "the SHA256SUMS of the release $tag lists $name $count times, not once, and a published checksum file is never changed: give pins.json a version no release holds; nothing was built"
      done
      if [ -n "${held_names[$record]:-}" ]; then
        [ "$(awk -v n="$record" '$2 == n { print $1 }' "$sums")" = "$(sha256sum "$answers/files/$record" | cut -d' ' -f1)" ] ||
          fail_error "$record of the release $tag is not the file its SHA256SUMS lists"
      fi
    fi
    if [ -n "${held_names[$record]:-}" ]; then
      recorded=$(jq -er '.identity | strings' "$answers/files/$record") ||
        fail_error "$record of the release $tag records no source identity"
      [ "$recorded" = "$identity" ] ||
        fail_error "the release $tag records the source identity $recorded, and this checkout's is $identity: the build inputs changed under a version a release holds, so give pins.json a new version; nothing was built"
    fi
    if [ ${#missing[@]} -eq 0 ]; then
      echo "The release $tag is complete and records this checkout's source identity: nothing to build" >&2
      echo action=none
      exit 0
    fi
    if [ "$tagged_commit" != "$GITHUB_SHA" ]; then
      if [ "$command" = aws-provider-wanted ]; then
        echo "Tag $tag names $tagged_commit, not $GITHUB_SHA, and its published release lacks $(quote_all "${missing[@]}"): release-aws-provider.yaml decides what to do with it" >&2
        echo action=finish
        exit 0
      fi
      fail_error "tag $tag names $tagged_commit, not $GITHUB_SHA, the commit this run builds, and its published release lacks $(quote_all "${missing[@]}"): only a run at $tagged_commit finishes it, so nothing was built"
    fi
    echo "The published release $tag lacks $(quote_all "${missing[@]}"): this run builds it at its tag's commit and uploads those files alone" >&2
    echo action=finish
    ;;
  aws-provider-notes)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh aws-provider-notes <tag>"
    tag=$2
    { [[ $tag == envoy-infra-v* ]] && is_plain_version "${tag#envoy-infra-v}"; } ||
      fail_error "the tag $(quote_all "$tag") is not envoy-infra-vX.Y.Z; refusing it"
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    git rev-parse -q --verify "refs/tags/$tag" >/dev/null || fail_error "this checkout holds no tag $tag"
    current=$(provider_version_at "$tag")
    if [ -z "$current" ]; then
      echo "$tag accepts no AWS provider version, so it carries no AWS provider section" >&2
      exit 0
    fi
    version=${tag#envoy-infra-v}
    tags=$(git for-each-ref --sort=-v:refname --format='%(refname:strip=2)' 'refs/tags/envoy-infra-v*') ||
      fail_error "listing the envoy-infra-v* tags failed"
    previous_tag=''
    for candidate in $tags; do
      if is_plain_version "${candidate#envoy-infra-v}" && version_gt "$version" "${candidate#envoy-infra-v}"; then
        previous_tag=$candidate
        break
      fi
    done
    previous=''
    [ -z "$previous_tag" ] || previous=$(provider_version_at "$previous_tag")
    if [ "$current" = "$previous" ]; then
      echo "$tag accepts the AWS provider $current, as $previous_tag did, so it carries no AWS provider section" >&2
      exit 0
    fi
    if [ -z "$previous_tag" ]; then
      before='No earlier envoy-infra release exists.'
    elif [ -z "$previous" ]; then
      before="The previous release, $previous_tag, accepted no corrected AWS provider."
    else
      before="The previous release, $previous_tag, accepted $previous."
    fi
    provider_tag=$provider_prefix$current
    contract=$(provider_contract "$tag")
    contract=${contract//"${provider_prefix}<version>"/"$provider_tag"}
    # shellcheck disable=SC2016 # Pulumi's placeholder as README.md writes it, which the notes name concretely
    contract=${contract//'${VERSION}'/"$current"}
    printf 'This release'\''s `aws:NatsService` accepts the corrected AWS provider plugin pulumi-resource-aws `%s` alone. %s\n\n' \
      "$current" "$before"
    printf -- '- version: `%s`\n' "$current"
    printf -- '- provider release: [%s](https://github.com/%s/releases/tag/%s)\n' "$provider_tag" "$repo" "$provider_tag"
    printf -- '- download URL: `https://github.com/%s/releases/download/%s`\n\n%s\n' "$repo" "$provider_tag" "$contract"
    ;;
  push-tag)
    tag=${2:?tag}
    leak_guard 'the tag push' -- "$tag"
    deploy_key_env
    git push "$remote" "refs/tags/$tag"
    ;;
  push-pin)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh push-pin <tag>"
    tag=$2
    [[ $tag == "$pin_tag_prefix"* ]] ||
      fail_error "the tag $(quote_all "$tag") is no $pin_tag_prefix* release: release-pin pins the previous Dispatch release alone"
    run_commit_sha
    pin_commit_for "$tag" "$GITHUB_SHA"
    leak_guard 'the pin push' -- "$pin_branch" "$pin_message"
    commit=$pin_commit
    deploy_key_env
    main_head=$(git ls-remote "$remote" refs/heads/main | cut -f1) || fail_error "reading main's head failed"
    if [ -n "$main_head" ]; then
      git fetch -q --no-tags --no-write-fetch-head "$remote" "$main_head" ||
        fail_error "fetching main's head $main_head failed"
      main_pin=$(git cat-file blob "$main_head:$pins_file" 2> /dev/null | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p') || main_pin=
      if is_commit_sha "$main_pin" && git merge-base --is-ancestor "$GITHUB_SHA" "$main_pin" 2> /dev/null; then
        echo "::notice::main already pins $main_pin, which holds this release's $GITHUB_SHA, so $pin_branch is left as it is"
        exit 0
      fi
    fi
    branch_head=$(git ls-remote "$remote" "refs/heads/$pin_branch" | cut -f1) ||
      fail_error "reading the head of $pin_branch failed"
    if [ -n "$branch_head" ]; then
      git fetch -q --no-tags --no-write-fetch-head "$remote" "$branch_head" ||
        fail_error "fetching $pin_branch's head $branch_head failed"
      held=$(git cat-file blob "$branch_head:$pins_file" 2> /dev/null | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p') || held=
      if is_commit_sha "$held" && [ "$held" != "$GITHUB_SHA" ] &&
        git merge-base --is-ancestor "$GITHUB_SHA" "$held" 2> /dev/null && genuine_pin "$branch_head" "$held"; then
        echo "::notice::$pin_branch already pins $held, a later release than this release's $GITHUB_SHA, so it stays at $branch_head"
        exit 0
      fi
    fi
    if ! git push --force "$remote" "$commit:refs/heads/$pin_branch"; then
      head=$(git ls-remote "$remote" "refs/heads/$pin_branch" | cut -f1)
      fail_error "pushing $pin_branch was refused; its head is $(quote_all "${head:-none}"), not this job's commit $commit"
    fi
    head=$(git ls-remote "$remote" "refs/heads/$pin_branch" | cut -f1)
    [ "$head" = "$commit" ] ||
      fail_error "after the push, $pin_branch holds $(quote_all "${head:-none}"), not this job's commit $commit"
    echo "pushed $pin_branch at $commit, which moves PREVIOUS_RELEASE_COMMIT from $pinned to $GITHUB_SHA"
    ;;
  pin-commit)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh pin-commit <tag>"
    pin_commit_for "$2"
    printf '%s\n' "$pin_commit"
    ;;
  check-built)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh check-built <tar>"
    check_built "$2"
    ;;
  extract-built)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh extract-built <tar>"
    extract_built "$2"
    ;;
  handed)
    if [ $# -lt 5 ]; then
      echo "::error::release-push.sh handed: usage: release-push.sh handed <tag-prefix> <version> <dir> <file>..." >&2
      exit 1
    fi
    handed_version "$2" "$3"
    handed_tag "$2" "$3" "$4" "${@:5}"
    ;;
  hand-over)
    [ $# -eq 5 ] ||
      fail_error "usage: release-push.sh hand-over <manifest> <tag-prefix> <version> <dir>"
    manifest=$2
    prefix=$3
    version=$4
    dir=$5
    handed_version "$prefix" "$version"
    checkout_run_commit
    name=$(jq -r .name "$manifest") ||
      fail_error "reading the package name of $(quote_all "$manifest") failed"
    stem=${name#@}
    stem="${stem//\//-}-$version"
    tag=$(handed_tag "$prefix" "$version" "$dir" "$stem.tgz")
    printf 'tag=%s\nname=%s\nstem=%s\n' "$tag" "$name" "$stem"
    ;;
  legion-targets)
    if [ $# -ne 1 ]; then
      echo "::error::release-push.sh legion-targets takes no argument; usage: release-push.sh legion-targets" >&2
      exit 1
    fi
    legion_targets
    ;;
  legion-assets)
    [ $# -eq 3 ] || fail_error "usage: release-push.sh legion-assets <version> <dir>"
    version=$2
    dir=${3%/}
    handed_version legion-v "$version"
    checkout_run_commit
    list=$(legion_targets)
    mapfile -t targets <<<"$list"
    archives=()
    for target in "${targets[@]}"; do
      archives+=("legion-${target%/*}-${target#*/}.tar.gz")
    done
    tag=$(handed_tag legion-v "$version" "$dir" "${archives[@]}")
    (cd "$dir" && sha256sum -- "${archives[@]}" > SHA256SUMS)
    echo "tag=$tag"
    echo "subjects<<SUBJECTS"
    printf '%s\n' "${archives[@]/#/$dir/}"
    echo "SUBJECTS"
    echo "files<<FILES"
    printf '%s\n' "${archives[@]/#/$dir/}" "$dir/SHA256SUMS"
    echo "FILES"
    ;;
  fold-orphans)
    shift
    check_package_dirs "$@"
    unlisted_files "$@"
    [ ${#unlisted[@]} -eq 0 ] || fail_error "$(unlisted_message "$@")"
    ;;
  fold-notes)
    shift
    [ $# -eq 4 ] ||
      fail_error "usage: release-push.sh fold-notes <version> <notes-file> <package-dir> <tag-prefix>"
    version=$1 notes_file=$2 dir=$3 prefix=$4
    is_plain_version "$version" ||
      fail_error "the release version $(quote_all "$version") is not X.Y.Z, each field a number without leading zeros; refusing it"
    check_package_dirs "$dir"
    [[ $prefix =~ $tag_prefix_re ]] ||
      fail_error "tag prefix $(quote_all "$prefix") holds more than letters, digits, '.', '_' and '-'; refusing it"
    fragments_of "$dir"
    changie_config_at_head "$dir" ||
      fail_error "$dir holds no .changie.yaml at HEAD to render its fragments with"
    git rev-parse HEAD | git commit-graph write --stdin-commits --changed-paths >&2 ||
      echo "::warning::release-push.sh fold-notes: writing the commit graph of HEAD's history failed, so each fragment's walk reads every tree" >&2
    group_commits "$prefix" "$version"
    group=()
    for fragment in "${fragments[@]}"; do
      if added_in_group "$fragment"; then group+=("$fragment"); fi
    done
    if [ ${#group[@]} -eq 0 ]; then
      echo "No changelog fragment of $dir is new in $version; wrote no notes file" >&2
      printf 'notes=false\n'
      exit 0
    fi
    rendered=0
    render_notes "$dir" "$notes_file" "${group[@]}" || rendered=$?
    [ "$rendered" != 2 ] || fail_error "$changie_output"
    if [ "$rendered" != 0 ]; then
      output=$changie_output
      refused=()
      for fragment in "${group[@]}"; do
        rendered=0
        render_notes "$dir" '' "$fragment" || rendered=$?
        [ "$rendered" != 2 ] || fail_error "$changie_output"
        [ "$rendered" = 0 ] || refused+=("$fragment")
      done
      if [ ${#refused[@]} -gt 0 ]; then
        output="refused alone: $(quote_all "${refused[@]}"); changie said: $output"
      fi
      fail_error "changie could not render $dir's notes for $version; ${output//$'\n'/ }"
    fi
    echo "Wrote $notes_file from ${#group[@]} fragments" >&2
    if [ -s "$notes_file" ]; then printf 'notes=true\n'; else printf 'notes=false\n'; fi
    ;;
  fold-check)
    shift
    command -v changie >/dev/null ||
      fail_error "changie is not on PATH, and this command renders every fragment with it; .github/actions/install-changie installs the version the packages' .changie.yaml files are written for"
    check_package_dirs "$@"
    refused=() unconfigured=()
    for dir in "$@"; do
      fragments_of "$dir"
      if ! changie_config_at_head "$dir"; then
        unconfigured+=("$dir")
        continue
      fi
      [ ${#fragments[@]} -gt 0 ] || continue
      rendered=0
      render_notes "$dir" '' "${fragments[@]}" || rendered=$?
      [ "$rendered" != 2 ] || fail_error "$changie_output"
      if [ "$rendered" != 0 ]; then
        batch=${changie_output//$'\n'/ }
        named=false
        for fragment in "${fragments[@]}"; do
          rendered=0
          render_notes "$dir" '' "$fragment" || rendered=$?
          [ "$rendered" != 2 ] || fail_error "$changie_output"
          if [ "$rendered" != 0 ]; then
            refused+=("$(quote_all "$fragment"), where changie said: ${changie_output//$'\n'/ }")
            named=true
          fi
        done
        "$named" || refused+=("every fragment of $dir, which render one by one but not together, where changie said: $batch")
      fi
    done
    if [ ${#unconfigured[@]} -gt 0 ]; then
      echo "::error::release-push.sh $command: $(quote_all "${unconfigured[@]}") at HEAD: each holds no .changie.yaml to render its fragments with, so it is no package and a fragment under it would pass unread; name each package's directory, as .github/changelog-packages does" >&2
    fi
    if [ ${#refused[@]} -gt 0 ]; then
      joined=$(printf '%s; ' "${refused[@]}")
      echo "::error::release-push.sh $command: changie refuses a changelog fragment of this checkout, and the release that first ships it would fail its build job: ${joined%; }" >&2
    fi
    [ ${#unconfigured[@]} -eq 0 ] && [ ${#refused[@]} -eq 0 ] || exit 1
    ;;
  no-credential)
    status=0
    echo "git config entries matching credential|insteadof|sshcommand|extraheader (names only):"
    rc=0
    matches=$(git config --show-origin --name-only --get-regexp 'credential|insteadof|sshcommand|extraheader') || rc=$?
    case $rc in
      0)
        printf '  %s\n' "${matches//$'\n'/$'\n  '}"
        echo "::error::git holds credential or SSH configuration"
        status=1
        ;;
      1) echo "  none" ;;
      *)
        echo "::error::git config --get-regexp exited $rc, so the git configuration could not be read"
        status=1
        ;;
    esac
    # shellcheck disable=SC2088 # the label of the listing, not a path
    echo "~/.ssh:"
    if [ -d ~/.ssh/ ]; then
      ls -la ~/.ssh/
      rc=0
      extra=$(find ~/.ssh/ -mindepth 1 ! -name known_hosts) || rc=$?
      if [ "$rc" != 0 ]; then
        echo "::error::find exited $rc listing ~/.ssh, so what it holds could not be read"
        status=1
      elif [ -n "$extra" ]; then
        echo "::error::~/.ssh holds entries other than known_hosts"
        status=1
      fi
    elif [ -e ~/.ssh ] || [ -L ~/.ssh ]; then
      ls -la ~/.ssh
      echo "::error::~/.ssh is not a directory"
      status=1
    else
      echo "  absent"
    fi
    for var in GIT_SSH_COMMAND SSH_AUTH_SOCK DEPLOY_KEY ACTIONS_ID_TOKEN_REQUEST_URL ACTIONS_ID_TOKEN_REQUEST_TOKEN; do
      if [ -n "${!var+x}" ]; then
        echo "$var: set"
        echo "::error::$var is set"
        status=1
      else
        echo "$var: unset"
      fi
    done
    if [ "$status" = 0 ]; then echo "no credential reachable"; fi
    exit "$status"
    ;;
  *)
    echo "::error::unknown release-push command: $command"
    exit 1
    ;;
esac

