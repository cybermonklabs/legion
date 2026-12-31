#!/usr/bin/env bash
# Release support for archive validation, private-name checks, the pinned AWS
# provider, the Dispatch comparison branch and changelog validation.
# GitHub Releases, npm and image publication are driven by release.yaml.
set -euo pipefail
# A function run in a command substitution keeps -e, so a command failing in it
# fails the assignment, as it would outside one. bash still ignores -e in a
# function called as a condition (if, &&, ||), so a read there is checked by hand.
# A listing is read through a pipeline whose last part, the loop that reads it,
# runs in this shell (lastpipe), and pipefail gives the status of every part, so
# a read that failed is refused rather than taken for an empty one. A process
# substitution's status read with `wait "$!"` is not reliable: bash 5.2 answers
# it with a status that is not the command's (-1) about once in 2,000 reads of
# a listing git made in full (measured on 5.2.21, Ubuntu 24.04's, and 5.2.37).
shopt -s inherit_errexit lastpipe

command=${1:?usage: release-push.sh <scan-release|add-asset|aws-provider-decision|push-pin|pin-commit|check-built|extract-built|handed|legion-targets|infra-targets|gather-assets|changelog-packages|fold-orphans|fold-check|no-credential> ...}

# is_plain_version <value>: true when <value> is X.Y.Z, each field a number
# without leading zeros (release-bump.sh does arithmetic on the fields, where a
# leading zero reads as octal).
is_plain_version() { [[ $1 =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; }

# The tag prefix of the patched AWS provider plugin's own releases, whose
# version is the Pulumi AWS release it is built from, then infra8591 and a
# build number N (packages/envoy/infra/aws-provider/pins.json).
provider_prefix=envoy-infra-aws-v

is_provider_version() { [[ $1 =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-infra8591\.[1-9][0-9]*$ ]]; }

# is_release_version <tag-prefix> <value>: true when <value> is a version of
# <tag-prefix>'s releases: X.Y.Z-infra8591.N for the provider's prefix, X.Y.Z
# for every other. version_shape and version_rule name that form in a refusal.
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

# The leak guard's engine: gitleaks, the version packages/daemon/go.mod holds
# for github.com/zricethezav/gitleaks/v8 (8.30.1), so the binary this script
# runs and the library the daemon's leakguard links are one release. The
# archive is pinned by the sha256 its own gitleaks_8.30.1_checksums.txt gives
# for it. It is fetched here, by this script, rather than installed by a step or
# an action of the publish job, because .github/scripts/check-release-credentials.sh
# refuses a credentialed job that runs any `scripts/` program but this one and
# every `uses:` outside its five-action allow-list, while curl, tar and
# sha256sum are not dependency commands.
leak_engine_url=https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_x64.tar.gz
leak_engine_sha256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
# gitleaks exits 0 for a scan that found nothing and the --exit-code value for
# one that found something; a failure of its own, a rule file it cannot load
# among them, is a 1. So the finding status is a value of its own here, and
# every other non-zero status is a setup failure rather than a clean scan.
leak_found=7
leak_rules=''
leak_engine=''

# leak_guard <write> [<asset>...] -- <text>...: refuse <write>, and with it the
# command, unless every <text> and every <asset> passes this repository's own
# private-name rules, the rule file
# .github/private-names.toml as this checkout holds
# it. That rule file alone is run, and no shared check: this job holds no
# credential for the private repository that publishes the shared one and needs
# none, since every refusal of the measured window was of this repository's own
# classes.
#
# <write> names the write in the refusal. It is a fixed phrase, never anything
# read from the release, so the refusal carries no private name of its own. An
# <asset> is checked by its own file name and by the member names of the archive
# it is, which is the shared check's policy for a compressed file; an asset that
# is no archive this lane lists - the releases ship SHA256SUMS - is checked by
# its bytes.
#
# A refusal says that it refused and which write it refused, and neither the
# line that matched nor the class that matched it: a public repository's Actions
# log is world-readable, and the engine's own output, which carries both, is
# discarded. For the same reason an asset is named by its position and not by
# its name. A setup failure - the engine cannot be fetched or verified, the rule
# file is absent, the rule file does not parse, an asset cannot be listed - says
# it is one, names what it met, and refuses the write just the same.
#
# Each invocation verifies the pinned archive and extracts a private copy of the
# scanner. In GitHub Actions the first successful fetch keeps the verified archive
# in that job's runner temp directory, so later writes do not need the network.
# Tests can name a stand-in with $RELEASE_PUSH_LEAK_ENGINE instead.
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
    # The probe: a text no rule of the file matches must scan clean. A rule file
    # the engine cannot read is met here, once, instead of passing as a clean
    # scan at every write.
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
  # --ignore-gitleaks-allow turns off the engine's own inline escape. gitleaks
  # drops every finding of a line holding `gitleaks:allow`, and
  # .github/scripts/check-private-names.sh, the script these rules are ported
  # from, honours no such thing: left on, a release note or an archive member
  # name carrying that comment would publish a private name this lane is here
  # to refuse. The daemon's own engine is turned off the same way
  # (packages/daemon/internal/leakguard/rules.go). The cost is that a
  # legitimate text holding those two words beside a name of one of the three
  # classes is refused like any other, and its writer rewrites the name.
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

# Every role loads its rebuilt generated plugins under legion/roles/<role>/<plugin>:
# one plugin for each source in the role skill table (packages/pi-shared/src/role-skills.json).
# No legacy root plugin is generated or packed.
built_roles=(architect planner implementer tester reviewer merger controller)
built_plugins='legion|superpowers|compound-engineering'
# skill_scripts: the scripts of a superpowers skill that a skill runs by their path, by skill; and
# skill_siblings: the sibling skills whose scripts that skill runs in turn (SKILL_EXECUTABLES in
# packages/claude-envoy/scripts/build.ts, which keeps their execute bits). They are the only
# executable files a build holds.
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
  # Every member's name from -t, one per line (GNU tar escapes a newline in a
  # name), and its type and mode from the first field of the same line of -tv.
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
        [[ $member == legion/codex-role-server.js || $member == legion/THIRD_PARTY_NOTICES ]] ||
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
    dist/THIRD_PARTY_NOTICES legion/codex-role-server.js legion/THIRD_PARTY_NOTICES; do
    if [ -z "${regular[$need]:-}" ]; then
      fail_error "$shown_tar lacks $need, a file every build of the plugin holds"
    fi
  done
  # Each row's generated plugins, which a role's launch loads all of, and the agents and hooks of
  # its Legion plugin: a role whose plugin the build left out could not start.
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
    # The scripts a skill of the row runs by their path: executable wherever that skill is, and
    # beside each sibling skill whose scripts it runs.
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
  # The tar's path is made absolute before the move to the checkout's root,
  # where the package's paths below are read.
  case $tar_file in /*) ;; *) tar_file=$PWD/$tar_file ;; esac
  shown_tar=$(quote_all "$tar_file")
  root=$(git rev-parse --show-toplevel) || fail_error "finding the repository's root failed"
  cd "$root"
  check_built "$tar_file"
  # The tar is the whole of both directories: a file it lacks is deleted.
  rm -rf packages/claude-envoy/dist packages/claude-envoy/legion
  tar -xf "$tar_file" -C packages/claude-envoy --no-same-owner || fail_error "extracting $shown_tar into packages/claude-envoy failed"
}

release_targets() {
  local name=$1 key=$2 file listed entry
  local -a entries targets=()
  local -A seen=()
  local refuse="::error file=.github/$name::release-push.sh $command"
  file="$(dirname -- "${BASH_SOURCE[0]}")/../$name"
  # One line for each entry, as JSON, so an entry that holds a newline or is no string is still
  # one line, and is refused below.
  if ! listed=$(jq -rs --arg key "$key" 'if length != 1 then error("it holds \(length) JSON documents, not one") else .[0] end | .[$key] | if type == "array" then .[] | tojson else error("its \($key) key is no list") end' "$file" 2>&1); then
    echo "$refuse: could not read the $key targets of $file: $listed" >&2
    exit 1
  fi
  if [ -z "$listed" ]; then
    echo "$refuse: .github/$name lists no $key target; refusing the list" >&2
    exit 1
  fi
  mapfile -t entries <<<"$listed"
  for entry in "${entries[@]}"; do
    if ! [[ $entry =~ ^\"([a-z0-9]+/[a-z0-9]+)\"$ ]]; then
      echo "$refuse: the $key target $entry is not <os>/<arch>, a name of lower-case letters and digits on each side of one /; refusing the list" >&2
      exit 1
    fi
    if [ -n "${seen[${BASH_REMATCH[1]}]+x}" ]; then
      echo "$refuse: the $key target $entry is listed twice, and each target is built once; refusing the list" >&2
      exit 1
    fi
    seen[${BASH_REMATCH[1]}]=1
    targets+=("${BASH_REMATCH[1]}")
  done
  if [ -z "${seen[linux/amd64]+x}" ]; then
    echo "$refuse: .github/$name lists no linux/amd64 $key target, and the release smoke-tests the $key build of linux/amd64; refusing the list" >&2
    exit 1
  fi
  printf '%s\n' "${targets[@]}"
}

gather_assets() {
  local usage="usage: release-push.sh gather-assets <from> <to> <artifact-prefix> <file>... -- <target>..."
  [ $# -ge 3 ] || fail_error "$usage"
  local from=${1%/} to=${2%/} prefix=$3 file entry name index
  local -a templates=() targets=() dirs=() unexpected=() missing=() files sources=() gathered=()
  local -A wanted=()
  shift 3
  while [ $# -gt 0 ] && [ "$1" != -- ]; do
    templates+=("$1")
    shift
  done
  [ $# -gt 0 ] || fail_error "$usage"
  shift
  [ ${#templates[@]} -gt 0 ] || fail_error "no <file> comes before --; $usage"
  [ $# -gt 0 ] || fail_error "no <target> follows --; $usage"
  targets=("$@")
  if [ -L "$from" ] || { [ -e "$from" ] && [ ! -d "$from" ]; }; then
    fail_error "$(quote_all "$from") is not a directory"
  fi
  [ ! -e "$to" ] && [ ! -L "$to" ] || fail_error "$(quote_all "$to") is there already; gather-assets makes it"

  for index in "${!targets[@]}"; do
    dirs+=("$from/$prefix$index")
    wanted[$prefix$index]=1
  done
  if [ ! -d "$from" ]; then
    for index in "${!targets[@]}"; do
      missing+=("$prefix$index")
    done
  elif [ ${#targets[@]} -eq 1 ] && [ ! -e "${dirs[0]}" ] && [ ! -L "${dirs[0]}" ] &&
    [ -n "$(find "$from" -mindepth 1 -maxdepth 1 ! -type d -print -quit)" ]; then
    dirs=("$from")
  else
    if ! find "$from" -mindepth 1 -maxdepth 1 -printf '%f\0' | sort -z |
      while IFS= read -r -d '' entry; do
        [ -n "${wanted[$entry]+x}" ] || unexpected+=("$entry")
      done; then
      fail_error "listing $(quote_all "$from") failed"
    fi
    for index in "${!targets[@]}"; do
      [ -e "${dirs[index]}" ] || [ -L "${dirs[index]}" ] || missing+=("$prefix$index")
    done
  fi
  if [ ${#missing[@]} -gt 0 ] || [ ${#unexpected[@]} -gt 0 ]; then
    [ ${#missing[@]} -eq 0 ] ||
      echo "::error::release-push.sh $command: $(quote_all "$from") lacks the artifacts $(quote_all "${missing[@]}")" >&2
    [ ${#unexpected[@]} -eq 0 ] ||
      echo "::error::release-push.sh $command: $(quote_all "$from") holds artifacts the build does not upload: $(quote_all "${unexpected[@]}")" >&2
    exit 1
  fi

  for index in "${!targets[@]}"; do
    files=()
    for file in "${templates[@]}"; do
      files+=("${file//\{\}/${targets[index]/\//-}}")
    done
    check_hand_over "${dirs[index]}" "the build of ${targets[index]} does not make" "${files[@]}"
    for name in "${files[@]}"; do
      [ -s "${dirs[index]}/$name" ] || fail_error "$(quote_all "${dirs[index]}/$name") is empty"
      sources+=("${dirs[index]}/$name")
      gathered+=("$name")
    done
  done
  mkdir -- "$to" || fail_error "making $(quote_all "$to") failed"
  for index in "${!sources[@]}"; do
    mv -- "${sources[index]}" "$to/${gathered[index]}" || fail_error "moving $(quote_all "${sources[index]}") into $(quote_all "$to") failed"
  done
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
  # Everything under <dir>, at any depth, sorted so a refusal names it the same
  # way every time. Read through a pipeline, not a temporary file, so nothing is
  # left to remove and no EXIT trap is needed; pipefail gives the status of find
  # and sort.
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

# handed_version <tag-prefix> <version>: refuse a <version> that is not of
# <tag-prefix>'s version form (is_release_version), as `handed` does: it is a
# build job's output, and the publish job names files and a tag after it.
handed_version() {
  is_release_version "$1" "$2" ||
    fail_error "version $(quote_all "$2") is not $(version_rule "$1"); refusing it"
}

# handed_tag <tag-prefix> <version> <dir> <file>...: the `handed` command after
# its version check, which `hand-over` and `legion-assets` run too: each of
# those three commands runs handed_version on <version> first. Print the release
# tag once <dir> holds exactly the <file>s.
handed_tag() {
  local prefix=$1 version=$2 dir=${3%/}
  shift 3
  check_hand_over "$dir" "the release does not ship" "$@"
  printf '%s\n' "$prefix$version"
}

# `tag` and `checkout_run_commit` use the same pin and refuse a different source claim.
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

# pin_commit_for <tag> [<run commit>]: write the commit that moves PREVIOUS_RELEASE_COMMIT of
# $pins_file to the release commit <tag> names, on that commit, with git's plumbing alone (no
# checkout, index or work tree of the clone is written), and set pin_commit to it. Its author is
# github-actions[bot], both its dates are the release commit's, it is never signed, and its
# message names the release, so one release has one pin commit wherever it is written: push-pin
# pushes it and pin-commit prints it. With <run commit>, a tag on another commit is refused before
# anything is written. It also sets release_commit, pinned (the commit the release's file pins)
# and pin_message.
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
  scratch=$(mktemp -d) || fail_error "making a directory for the pin commit's index failed"
  on_exit_remove "$scratch"
  GIT_INDEX_FILE=$scratch/index git read-tree "$release_commit" || fail_error "reading the tree of $release_commit failed"
  GIT_INDEX_FILE=$scratch/index git update-index --cacheinfo "$mode,$blob,$pins_file" || fail_error "moving $pins_file in the index failed"
  tree=$(GIT_INDEX_FILE=$scratch/index git write-tree --missing-ok) || fail_error "writing the tree failed"
  # Gone before any push, so nothing of this command is on disk while it pushes.
  rm -rf -- "$scratch" || fail_error "removing the pin commit's index failed"
  date=$(git -c log.showSignature=false log -1 --format=%cI "$release_commit") || fail_error "reading the date of $release_commit failed"
  # The identity as environment variables, which git takes over any user.name or GIT_AUTHOR_* of
  # the reader's own, so pin-commit in an agent's pane prints the commit push-pin pushed.
  pin_commit=$(GIT_AUTHOR_NAME='github-actions[bot]' GIT_AUTHOR_EMAIL='41898282+github-actions[bot]@users.noreply.github.com' \
    GIT_COMMITTER_NAME='github-actions[bot]' GIT_COMMITTER_EMAIL='41898282+github-actions[bot]@users.noreply.github.com' \
    GIT_AUTHOR_DATE=$date GIT_COMMITTER_DATE=$date \
    git -c i18n.commitEncoding=UTF-8 commit-tree --no-gpg-sign "$tree" -p "$release_commit" -m "$pin_message") ||
    fail_error "writing the commit failed"
}

# genuine_pin <head> <held>: true when <head> is the commit pin-commit gives a $pin_tag_prefix tag
# that names <held> on origin, as push-pin pushed it; a head anyone else wrote is not. The tags are
# origin's because the publish job's checkout holds none. push-pin replaces a head this is false
# for, so a tag or source it cannot read, or a tag this clone holds at another object, refuses the
# push instead. ls-remote matches a pattern at the end of a ref, so a row counts only where its ref
# starts with the tag prefix.
genuine_pin() {
  local head=$1 held=$2 prefix="refs/tags/$pin_tag_prefix" listed row object ref expected
  local -A objects=() commits=()
  listed=$(git ls-remote --tags origin "$prefix*" 2> /dev/null) ||
    fail_error "reading the release tags from origin failed, so $pin_branch stays at $head"
  while IFS= read -r row; do
    [[ $row =~ ^([0-9a-f]{40})$'\t'(refs/tags/.+)$ ]] ||
      fail_error "origin's list of release tags is malformed, so $pin_branch stays at $head"
    object=${BASH_REMATCH[1]} ref=${BASH_REMATCH[2]}
    [[ $ref == "$prefix"* ]] || continue
    if [[ $ref == *'^{}' ]]; then
      ref=${ref%'^{}'}
      [ -n "${objects[$ref]:-}" ] ||
        fail_error "origin's list of release tags is malformed, so $pin_branch stays at $head"
    else
      objects[$ref]=$object
    fi
    commits[$ref]=$object
  done <<< "$listed"
  for ref in "${!objects[@]}"; do
    [ "${commits[$ref]}" = "$held" ] || continue
    git fetch -q --no-tags --no-write-fetch-head origin "${objects[$ref]}:$ref" > /dev/null 2>&1 ||
      fail_error "fetching a release tag that names $held from origin failed, so $pin_branch stays at $head"
    # An empty exit list in the subshell: pin_commit_for's on_exit_remove sets the EXIT trap over
    # the list it holds, and the subshell's exit must remove none of the caller's directories.
    expected=$( (exit_removes=(); pin_commit_for "${ref#refs/tags/}" "$held" && printf '%s\n' "$pin_commit") 2> /dev/null) ||
      fail_error "making the pin commit of a release tag that names $held failed, so $pin_branch stays at $head"
    [ "$expected" = "$head" ] && return 0
  done
  return 1
}

# A package directory for fold-orphans and fold-check.
# It goes into paths and pathspecs, so package_dir_re keeps it free of
# pathspec magic (a leading ':') and of glob characters and it needs no
# --literal-pathspecs; a fragment's name is anything git holds, so each git
# call given one reads it literally.
package_dir_re='^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$'

check_package_dirs() {
  local dir
  [ $# -gt 0 ] || fail_error "no package directory given; each is a relative path of letters, digits, '.', '_' and '-'"
  for dir in "$@"; do
    if ! [[ $dir =~ $package_dir_re ]]; then
      fail_error "package directory $(quote_all "$dir") is not a relative path of letters, digits, '.', '_' and '-'"
    fi
  done
}

changelog_package_list() {
  local root=$1 package family families
  local list_path=.github/changelog-packages inventory=.github/release-version-args.json
  local families_filter=.github/scripts/changelog-families.jq args_filter=.github/scripts/release-version-args.jq
  local -a packages planned_packages=()
  local -A planned=() listed=()
  [ -f "$root/$inventory" ] && [ -r "$root/$inventory" ] ||
    fail_error "$inventory is unreadable"
  families=$(jq -er -f "$root/$families_filter" "$root/$inventory") ||
    fail_error "reading changelog families from $inventory with $families_filter failed"
  [ -n "$families" ] || fail_error "$inventory names no changelog release"
  while IFS=$'\t' read -r family _ package; do
    jq -er --arg family "$family" -f "$root/$args_filter" "$root/$inventory" >/dev/null ||
      fail_error "release family $family for $package has no usable arguments from $inventory with $args_filter"
    planned[$package]=1
    planned_packages+=("$package")
  done <<< "$families"
  mapfile -t packages < "$root/$list_path" || fail_error "reading $list_path failed"
  [ ${#packages[@]} -gt 0 ] || fail_error "$list_path names no package"
  check_package_dirs "${packages[@]}"
  for package in "${packages[@]}"; do
    listed[$package]=1
    [ -n "${planned[$package]-}" ] ||
      fail_error "$package is in $list_path, but $inventory has no changelog release for it"
  done
  for package in "${planned_packages[@]}"; do
    [ -n "${listed[$package]-}" ] ||
      fail_error "$inventory declares a changelog release for $package, but $list_path leaves it out"
  done
  printf '%s\n' "${packages[@]}"
}

# changie_config_at_head <package-dir>: true when HEAD holds a regular
# <package-dir>/.changie.yaml. Preserve Git listing errors. The planner reads
# the regular file's contents and Changie validates its configuration.
changie_config_at_head() {
  local listed
  listed=$(git ls-tree HEAD -- "$1/.changie.yaml") ||
    fail_error "reading whether HEAD holds $1/.changie.yaml failed"
  [[ $listed == '100644 blob '* || $listed == '100755 blob '* ]]
}

is_fragment() {
  local name=${2#"$3/.changes/unreleased/"}
  [[ ($1 == 100644 || $1 == 100755) && $name != "$2" && $name != */* && $name == *.yaml ]]
}

# is_marker <mode type object> <path> <package-dir>: an empty regular .gitkeep directly in
# <package-dir>/.changes/unreleased/; it keeps the directory in Git and holds no note.
is_marker() {
  [[ $2 == "$3/.changes/unreleased/.gitkeep" && $1 =~ ^100(644|755)\ blob\ e69de29bb2d1d6434b8b29ae775ad8c2e48c5391$ ]]
}

# fragments_of <package-dir>: set fragments to the changelog fragments of
# <package-dir> that HEAD holds, in name order, for fold-check to render: regular .yaml files
# directly in <package-dir>/.changes/unreleased/ in Git's tree, not the working tree. An empty
# .gitkeep there is skipped (is_marker). Any other entry there is not rendered, so one ::error::
# names every such entry of the package, sorted, and the command fails.
fragments_of() {
  local dir=$1 entry meta path
  local -a unexpected=()
  fragments=()
  # No -r, so a subdirectory is one tree entry, refused below with the rest.
  # pipefail gives git's status. A listing git could not make, as in a copy of
  # the tree with no repository, read no fragment: it is refused, never taken
  # for a package with none.
  if ! git ls-tree -z HEAD -- "$dir/.changes/unreleased/" |
    while IFS= read -r -d '' entry; do
      meta=${entry%%$'\t'*} path=${entry#*$'\t'}
      ! is_marker "$meta" "$path" "$dir" || continue
      if ! is_fragment "${meta%% *}" "$path" "$dir"; then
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
  local check_configs=$1 dir entry path package
  shift
  local -A listed=() config_status=()
  unlisted=() misplaced=() missing_configs=() unconfigured_fragments=()
  for dir in "$@"; do
    listed[$dir]=1
  done
  # pipefail gives git's status: a listing git could not make read no file, and
  # is refused rather than taken for a tree holding none.
  if ! git ls-tree -r -z --full-tree HEAD |
    while IFS= read -r -d '' entry; do
      path=${entry#*$'\t'}
      [[ $path == .changes/* || $path == */.changes/* ]] || continue
      package=${path%%/.changes/*}
      ! is_marker "${entry%%$'\t'*}" "$path" "$package" || continue
      if [[ $path == .changes/* ]] || [ -z "${listed[$package]-}" ]; then
        unlisted+=("$path")
      elif ! is_fragment "${entry%% *}" "$path" "$package"; then
        misplaced+=("$path")
      elif "$check_configs"; then
        if [ -z "${config_status[$package]-}" ]; then
          if changie_config_at_head "$package"; then
            config_status[$package]=present
          else
            config_status[$package]=missing
            missing_configs+=("$package/.changie.yaml")
          fi
        fi
        if [ "${config_status[$package]}" = missing ]; then
          unconfigured_fragments+=("$path")
        fi
      fi
    done; then
    fail_error "listing the files HEAD holds failed, so none of them was read"
  fi
  if [ ${#unlisted[@]} -gt 0 ]; then
    printf '%s\0' "${unlisted[@]}" | LC_ALL=C sort -z | mapfile -d '' -t unlisted ||
      fail_error "sorting the files under .changes/ directories failed"
  fi
  if [ ${#misplaced[@]} -gt 0 ]; then
    printf '%s\0' "${misplaced[@]}" | LC_ALL=C sort -z | mapfile -d '' -t misplaced ||
      fail_error "sorting the files under .changes/ directories failed"
  fi
}

changelog_registration() {
  printf '%s' 'Add a family with npm, patch_paths, paths and changelog (prefix and package) to .github/release-version-args.json, list its package in .github/changelog-packages, and track its .changie.yaml and CHANGELOG.md. In .github/workflows/dispatch-grant-backfill.yaml, connect its job and workflow outputs and connect its notes upload to the publishing workflow.'
}

# unlisted_message <package-dir>...: what fold-orphans' ::error:: says about the
# paths unlisted_files left in unlisted: every one of them, the directories the
# command was given, and what to do with the file.
unlisted_message() {
  printf '%s at HEAD: each is under the .changes/ of a package this command was not given, here %s, so no release renders it. Move it to a package that ships the change, remove it, or register its package. %s' "$(quote_all "${unlisted[@]}")" "$(quote_all "$@")" "$(changelog_registration)"
}

misplaced_message() {
  printf "%s at HEAD: each is under the .changes/ of a package this command was given, but a release renders only a regular file whose name ends in .yaml directly in the package's .changes/unreleased/, never a symbolic link or a file in a directory below it; make it such a file or remove it" "$(quote_all "${misplaced[@]}")"
}

# keep_in <set> <list>: drop from the array <list> each entry the associative array <set> lacks.
keep_in() {
  local -n keep_set=$1 keep_list=$2
  local entry kept=()
  for entry in "${keep_list[@]}"; do [ -z "${keep_set[$entry]-}" ] || kept+=("$entry"); done
  keep_list=("${kept[@]}")
}

# keep_changed <base>: keep in what unlisted_files found only the files HEAD adds or changes since
# <base> (a rename counts as an add), and only the configurations those files need.
keep_changed() {
  local path
  local -A changed=() needed=()
  if ! git diff --no-renames --name-only --diff-filter=AM -z "$1" HEAD -- |
    while IFS= read -r -d '' path; do changed[$path]=1; done; then
    fail_error "listing the files HEAD adds or changes since $1 failed, so none of them was read"
  fi
  keep_in changed unlisted
  keep_in changed misplaced
  keep_in changed unconfigured_fragments
  for path in "${unconfigured_fragments[@]}"; do needed[${path%%/.changes/*}/.changie.yaml]=1; done
  keep_in needed missing_configs
}

# orphan_report <notice|warning>: one line that counts and names, sorted, every file in HEAD under a
# .changes/ directory that no release renders: all that fold-orphans with no option refuses.
orphan_report() {
  if [ ${#orphans[@]} -eq 0 ]; then
    echo "release-push.sh $command: HEAD holds no changelog note that no release renders" >&2
    return
  fi
  printf '%s\0' "${orphans[@]}" | LC_ALL=C sort -z | mapfile -d '' -t orphans ||
    fail_error "sorting the changelog notes no release renders failed"
  echo "::$1::release-push.sh $command: HEAD holds ${#orphans[@]} changelog notes that no release renders: $(quote_all "${orphans[@]}")" >&2
}

# render_notes <package-dir> <out> <fragment>...: run `changie batch 0.0.0` over
# those fragments, as HEAD holds them, in a directory of their own beside a copy
# of <package-dir>/.changie.yaml, and copy the notes it renders to <out> (none
# when <out> is empty). On a failure changie_output says why, and the status
# says whose: 1 when changie refused the fragments, 2 when a step around it
# failed (the directory to render in, a read at HEAD, the copy of the notes),
# so changie's verdict was never had and no fragment may be named refused.
render_notes() {
  local package_dir=$1 out=$2 fragment render status=0
  shift 2
  # An empty render would run changie in the current directory, over the
  # checkout's own fragments.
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

case "$command" in
  scan-release)
    [ $# -ge 3 ] || fail_error "usage: release-push.sh scan-release <tag> <notes-file> <asset>..."
    tag=$2 notes=$3
    shift 3
    leak_guard 'the release upload' "$@" -- "$tag" "$(<"$notes")"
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
    # GitHub's REST route for a tag answers a published release alone, and a 404 for a draft or
    # for no release (docs.github.com, REST API, "Get a release by tag name").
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
    # No --clobber: an asset of that name the release holds is refused, by gh from its own read of
    # the release, or by GitHub for one an asset took since (docs.github.com, REST API, "Upload a
    # release asset": a second asset of one name is refused until the first is deleted), and
    # never replaced.
    uploaded=0
    gh_wait_reset gh release upload "$tag" "$asset" --repo "$repo" || uploaded=$?
    if [ "$uploaded" -eq 0 ]; then
      echo "Put $name on the published release $tag"
      exit 0
    fi
    # Which refusal it was is read from what the release holds now, not from gh's words: an asset
    # of that name there is one this upload did not replace, whatever refused it.
    names=$(gh_wait_reset gh api "repos/$repo/releases/tags/$tag" --jq '.assets[].name') &&
      looked=0 || looked=$?
    if [ "$looked" -eq 0 ] && grep -qxF -- "$name" <<< "$names"; then
      echo "release-push.sh add-asset: $tag holds an asset named $name already, and it was not replaced; compare it with $(quote_all "$asset")" >&2
      exit 3
    fi
    fail_error "uploading $name to the published release $tag failed, as gh says above"
    ;;
  aws-provider-decision)
    usage='usage: release-push.sh aws-provider-decision <tag> <identity> <record> <file>...'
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
      [ "$tagged_commit" = "$GITHUB_SHA" ] ||
        fail_error "tag $tag names $tagged_commit, not $GITHUB_SHA, the commit this run builds, and has no published release: only a run at $tagged_commit finishes it, so nothing was built"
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
    [ "$tagged_commit" = "$GITHUB_SHA" ] ||
      fail_error "tag $tag names $tagged_commit, not $GITHUB_SHA, the commit this run builds, and its published release lacks $(quote_all "${missing[@]}"): only a run at $tagged_commit finishes it, so nothing was built"
    echo "The published release $tag lacks $(quote_all "${missing[@]}"): this run builds it at its tag's commit and uploads those files alone" >&2
    echo action=finish
    ;;
  push-pin)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh push-pin <tag>"
    tag=$2
    [[ $tag == "$pin_tag_prefix"* ]] ||
      fail_error "the tag $(quote_all "$tag") is no $pin_tag_prefix* release: release-pin pins the previous Dispatch release alone"
    tag_ref="refs/tags/$tag"
    git check-ref-format "$tag_ref" > /dev/null 2>&1 ||
      fail_error "invalid release tag; refusing it"
    run_commit_sha
    if ! git show-ref --verify --quiet "$tag_ref"; then
      tag_refs=$(git ls-remote --refs origin "$tag_ref" 2> /dev/null) ||
        fail_error "reading the requested release tag from origin failed"
      tag_object=''
      while IFS=$'\t' read -r object ref; do
        [ "$ref" != "$tag_ref" ] || tag_object=$object
      done <<< "$tag_refs"
      [[ $tag_object =~ ^[0-9a-f]{40}$ ]] ||
        fail_error "origin has no requested release tag"
      git fetch -q --no-tags --no-write-fetch-head origin "$tag_object:$tag_ref" > /dev/null 2>&1 ||
        fail_error "fetching the requested release tag from origin failed"
    fi
    pin_commit_for "$tag" "$GITHUB_SHA"
    # Before the deploy key is written at all: the branch's name and the commit's message are what
    # this write puts on GitHub beside the moved line.
    leak_guard 'the pin push' -- "$pin_branch" "$pin_message"
    commit=$pin_commit
    # A re-run of an older release's job must not move the pin back. main is protected, so a main
    # that already pins a commit this release's commit is an ancestor of (as after the pin pull
    # request merged and the branch was deleted) means no move. The branch is not protected, so it
    # is believed only when its head is the pin commit of the release it names (genuine_pin);
    # any other head is replaced, but one that cannot be checked is left and the push refused.
    # Both heads are read from origin, never from the address the push goes to: the job's clone lacks
    # the folders of other commits, and git fetches a missing one from origin alone.
    main_head=$(git ls-remote origin refs/heads/main | cut -f1) || fail_error "reading main's head failed"
    if [ -n "$main_head" ]; then
      git fetch -q --no-tags --no-write-fetch-head origin "$main_head" ||
        fail_error "fetching main's head $main_head failed"
      main_pin=$(git cat-file blob "$main_head:$pins_file" 2> /dev/null | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p') ||
        fail_error "reading $pins_file at main's head $main_head failed"
      if is_commit_sha "$main_pin" && git merge-base --is-ancestor "$GITHUB_SHA" "$main_pin" 2> /dev/null; then
        echo "::notice::main already pins $main_pin, which holds this release's $GITHUB_SHA, so $pin_branch is left as it is"
        exit 0
      fi
    fi
    branch_head=$(git ls-remote origin "refs/heads/$pin_branch" | cut -f1) ||
      fail_error "reading the head of $pin_branch failed"
    if [ -n "$branch_head" ]; then
      git fetch -q --no-tags --no-write-fetch-head origin "$branch_head" ||
        fail_error "fetching $pin_branch's head $branch_head failed"
      held_file=$(git ls-tree "$branch_head" -- "$pins_file") ||
        fail_error "reading $pins_file at $pin_branch's head $branch_head failed"
      held=''
      if [[ $held_file =~ ^(100644|100755)\ blob\ [0-9a-f]{40}$'\t' ]]; then
        held=$(git cat-file blob "$branch_head:$pins_file" 2> /dev/null | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p') ||
          fail_error "reading $pins_file at $pin_branch's head $branch_head failed"
      fi
      if is_commit_sha "$held" && [ "$held" != "$GITHUB_SHA" ] &&
        git merge-base --is-ancestor "$GITHUB_SHA" "$held" 2> /dev/null && genuine_pin "$branch_head" "$held"; then
        echo "::notice::$pin_branch already pins $held, a later release than this release's $GITHUB_SHA, so it stays at $branch_head"
        exit 0
      fi
    fi
    deploy_key_env
    # One branch for every release, moved to each, so no release leaves a branch nobody merges:
    # INFRA's controller opens or updates the one pull request from it (INFRA-7803's spec, "Who
    # moves the pins").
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
  legion-targets | infra-targets)
    if [ $# -ne 1 ]; then
      echo "::error::release-push.sh $command takes no argument; usage: release-push.sh $command" >&2
      exit 1
    fi
    if [ "$command" = legion-targets ]; then
      release_targets go-release-targets.json legion
    else
      release_targets envoy-infra-targets.json envoy-infra
    fi
    ;;
  gather-assets)
    gather_assets "${@:2}"
    ;;
  changelog-packages)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh changelog-packages <checkout>"
    changelog_package_list "$2"
    ;;
  fold-orphans)
    shift
    # --base <rev> refuses only what HEAD adds or changes since <rev>, then reports every orphan;
    # --report only reports them (the release plan); with neither, every orphan is refused.
    check_configs=false mode=${1-}
    case $mode in
      --base)
        [ $# -eq 2 ] && [ -n "$2" ] ||
          fail_error "--base was given no commit (is LEGION_BASE_SHA empty or unset?), so the notes the change adds were not read; this check never falls back to the whole tree or to no file"
        base=$(git rev-parse --verify --quiet "$2^{commit}") ||
          fail_error "the base $(quote_all "$2") is no commit this checkout can read, so the notes the change adds were not read"
        set -- ;;
      --report)
        [ $# -eq 1 ] || fail_error "--report takes no argument"
        set -- ;;
    esac
    if [ $# -eq 0 ]; then
      check_configs=true
      package_list=$(changelog_package_list .)
      mapfile -t release_packages <<< "$package_list"
      set -- "${release_packages[@]}"
    fi
    check_package_dirs "$@"
    unlisted_files "$check_configs" "$@"
    orphans=("${unlisted[@]}" "${misplaced[@]}" "${unconfigured_fragments[@]}")
    if [ "$mode" = --report ]; then
      orphan_report warning
      exit 0
    fi
    [ "$mode" != --base ] || keep_changed "$base"
    if [ ${#unlisted[@]} -gt 0 ]; then
      echo "::error::release-push.sh $command: $(unlisted_message "$@")" >&2
    fi
    if [ ${#misplaced[@]} -gt 0 ]; then
      echo "::error::release-push.sh $command: $(misplaced_message)" >&2
    fi
    if [ ${#missing_configs[@]} -gt 0 ]; then
      echo "::error::release-push.sh $command: HEAD needs regular configuration files at $(quote_all "${missing_configs[@]}") to render $(quote_all "${unconfigured_fragments[@]}")" >&2
    fi
    [ "$mode" != --base ] || orphan_report notice
    [ ${#unlisted[@]} -eq 0 ] && [ ${#misplaced[@]} -eq 0 ] && [ ${#missing_configs[@]} -eq 0 ] || exit 1
    if [ "$check_configs" = true ]; then
      python3 -B "$(dirname -- "${BASH_SOURCE[0]}")/changelog_publication.py" "$PWD"
    fi
    ;;
  fold-check)
    shift
    # Every fragment below is rendered with changie, so a missing changie is
    # one refusal naming it: rendering without it would report each fragment
    # refused, with `changie: command not found` inside the message.
    command -v changie >/dev/null ||
      fail_error "changie is not on PATH, and this command renders every fragment with it; .github/actions/install-changie installs the version the packages' .changie.yaml files are written for"
    check_package_dirs "$@"
    refused=() unconfigured=()
    for dir in "$@"; do
      fragments_of "$dir"
      # Render only from a regular configuration file at HEAD, even for a
      # directory with no fragments. Report every unconfigured package below.
      if ! changie_config_at_head "$dir"; then
        unconfigured+=("$dir")
        continue
      fi
      [ ${#fragments[@]} -gt 0 ] || continue
      # A render that could not run (status 2) is refused as what failed:
      # changie never judged the fragments, so none is named refused.
      rendered=0
      render_notes "$dir" '' "${fragments[@]}" || rendered=$?
      [ "$rendered" != 2 ] || fail_error "$changie_output"
      if [ "$rendered" != 0 ]; then
        # changie does not name the fragment of every refusal (an unknown
        # kind): each is rendered alone to find which ones it refuses and what
        # it says about each.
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
        # Every fragment renders alone but not together: changie's own words
        # about the package are all there is to name.
        "$named" || refused+=("every fragment of $dir, which render one by one but not together, where changie said: $batch")
      fi
    done
    if [ ${#unconfigured[@]} -gt 0 ]; then
      echo "::error::release-push.sh $command: $(quote_all "${unconfigured[@]}") need a regular .changie.yaml at HEAD to render their fragments. $(changelog_registration)" >&2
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
    # --get-regexp exits 1 on no match, in or out of a repository (outside one
    # it still reads the global and system files); any other failure means the
    # configuration could not be read, which is not the clean case.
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
    # The trailing slash follows a ~/.ssh that is a symlink to a directory; anything else at that
    # path (a file, a dangling link) is no runner's own and is refused like a key.
    if [ -d ~/.ssh/ ]; then
      ls -la ~/.ssh/
      # find's status is read: a listing it fails to make is no ~/.ssh
      # holding known_hosts alone.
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

