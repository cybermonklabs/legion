#!/usr/bin/env bash
# Prints the lines setup-bazel adds to ~/.bazelrc for CI's sandbox, the hermetic linux-sandbox,
# which shows an action its declared inputs and the directories mounted here, and nothing else:
#
#   1. The option lines of FILE (sandbox.bazelrc beside this script by default), then a mount of
#      each of the runner's system directories that exists (SYSTEM below): its programs, libraries
#      and configuration.
#   2. LEGION_TEST_SANDBOX, which names linux-sandbox and the first 12 hex digits of the SHA-256
#      of the lines of 1. The variable is in every test's key, so a change to an option, or a
#      runner whose system directories differ, changes every test's key.
#   3. A mount of the file the resolver configuration links to (SANDBOX_RC_RESOLV_CONF,
#      /etc/resolv.conf by default), where that file is outside the system directories (a hosted
#      runner's systemd-resolved stub, under /run). It is outside the digest: arm64 runners of one
#      image differ in it (runs 49766860505 and 49779226642 had 1 and 3 of 12 legs with no such
#      link). A sandboxed test reaches a resolver only when tagged requires-network, which makes it
#      external, and this script's own test gives it a fixture for each layout through
#      SANDBOX_RC_RESOLV_CONF, so no reused result depends on the runner's link.
#   4. A mount of each directory of the job's tools: each directory on PATH, and each tool a
#      variable names (TOOL_VARIABLES below), that no system directory holds. These are outside
#      the digest: the bytes of each such tool a test runs are in its key already, through
#      LEGION_RUNNER_TOOLS for a program on PATH and through the variable for a pinned tool, and a
#      pin's directory names its version, so a raise of one pin re-keys its readers alone.
#
# No mount may show the checkout (GITHUB_WORKSPACE) or Bazel's output user root, where every input
# and output of every action sits. Each check compares resolved paths (every link followed, every
# `.` and `..` gone), so another spelling of either, or a link to it, is caught: a system directory
# or the resolver file that is, holds or lies inside one fails the script, and such a tool
# directory is refused and not mounted. A tool under RUNNER_TEMP or HOME is mounted with the whole
# directory it was installed in (the first directory under RUNNER_TEMP or HOME on its path, as
# spelled or as resolved: an install action's directory, ~/.bun, ~/.local), so the files beside its
# binary (its libraries, its packages) come with it; where that directory holds the checkout or the
# output user root, the tool's own directory is mounted instead. A tool directory is skipped as a
# system one only where its path, as PATH spells it, lies under a system mount; a link elsewhere to
# a system directory is mounted at its own path.
#
# Each line is cut at its first `#`, where Bazel starts a comment unless the `#` is quoted or
# escaped, and the spaces around it are dropped, in the lines' order; so a change to a comment or
# that spacing changes no key. A quote or a backslash would make Bazel read the file otherwise (a
# quoted or escaped `#` starts no comment, and a line that ends in `\` joins the next, the printed
# LEGION_TEST_SANDBOX line among them), so the script refuses an option line with a quote and any
# line with a backslash, and a mounted path with a space, a quote, a backslash or a `#`.
#
# Usage: sandbox-rc.sh [FILE]
set -euo pipefail
file=${1:-"$(dirname "${BASH_SOURCE[0]}")/sandbox.bazelrc"}
# The runner's system directories, mounted at the same path where each exists: /lib64 is on an
# x86_64 runner and not on an arm64 one.
SYSTEM=(/usr /bin /sbin /lib /lib32 /lib64 /libx32 /etc /opt)
# The variables whose value is a tool's path, which the tests that run the tool inherit or take
# with --test_env (.bazelrc): setup-go's and setup-bazel's export-go-env (GOROOT, GOCACHE,
# GOMODCACHE), install-elan, install-model-tools (QUINT, QUINT_HOME, JAVA_HOME), the pinned
# tools' LEGION_TEST_* paths (install-claude-code, install-codex, install-omp, install-uv), and
# the browsers the CI image holds (PLAYWRIGHT_BROWSERS_PATH, which the image's identity keys).
TOOL_VARIABLES=(GOROOT GOCACHE GOMODCACHE ELAN_HOME QUINT QUINT_HOME JAVA_HOME
  LEGION_TEST_CLAUDE LEGION_TEST_CODEX LEGION_TEST_OMP LEGION_TEST_UV PLAYWRIGHT_BROWSERS_PATH)

if [ ! -r "$file" ]; then
  echo "sandbox-rc.sh: cannot read $file" >&2
  exit 1
fi
if refused=$(grep -n -F -e "\\" "$file"); then
  printf 'sandbox-rc.sh: %s has a backslash, which Bazel reads as an escape or a line join:\n%s\n' "$file" "$refused" >&2
  exit 1
fi
if refused=$(sed -e 's/#.*$//' "$file" | grep -n "[\"']"); then
  printf 'sandbox-rc.sh: %s has a quote in an option line, which Bazel reads as quoting:\n%s\n' "$file" "$refused" >&2
  exit 1
fi
options=$(sed -E -e 's/#.*$//' -e 's/^[[:space:]]+//' -e 's/[[:space:]]+$//' -e '/^$/d' "$file")
if [ -z "$options" ]; then
  echo "sandbox-rc.sh: $file holds no option line" >&2
  exit 1
fi

# mount_line PATH: the option line that mounts PATH at the same path, refusing a path Bazel would
# read otherwise.
mount_line() {
  if [[ $1 =~ [[:space:]\"\'\\#] ]]; then
    echo "sandbox-rc.sh: the path '$1' holds a space, a quote, a backslash or a #, which Bazel would read otherwise" >&2
    exit 1
  fi
  printf 'build --sandbox_add_mount_pair=%s\n' "$1"
}

# under DIRECTORY PATH: whether PATH is DIRECTORY or lies under it, as the two are spelled.
under() {
  [ "$2" = "$1" ] || [[ $2 == "${1%/}/"* ]]
}

# resolved PATH: PATH with every link followed and every `.` and `..` gone, where a part of it
# that does not exist yet (Bazel's output user root before its first command) is taken as spelled.
resolved() {
  realpath -m -- "$1"
}

# The directories no mount may show, resolved: the checkout and Bazel's output user root (Bazel's
# default, under the cache directory).
protected=()
[ -z "${GITHUB_WORKSPACE:-}" ] || protected+=("$(resolved "$GITHUB_WORKSPACE")")
[ -z "${HOME:-}" ] || protected+=("$(resolved "$HOME/.cache/bazel")")
[ -z "${XDG_CACHE_HOME:-}" ] || protected+=("$(resolved "$XDG_CACHE_HOME/bazel")")

# shows PATH: the protected directory that PATH, resolved, is, holds or lies inside; nothing
# where it touches none.
shows() {
  local path held
  path=$(resolved "$1")
  for held in "${protected[@]}"; do
    if under "$held" "$path" || under "$path" "$held"; then
      printf '%s\n' "$held"
      return
    fi
  done
}

# The system mounts, as mounted (system_spelled: a path under one is in the sandbox at that path)
# and resolved (system: a file whose real path is under one is in the sandbox there).
system=()
system_spelled=()
for directory in "${SYSTEM[@]}"; do
  if [ -e "$directory" ]; then
    held=$(shows "$directory")
    if [ -n "$held" ]; then
      echo "sandbox-rc.sh: the system directory $directory is, holds or lies inside $held, which the sandbox must not show; this runner's layout cannot run the hermetic sandbox" >&2
      exit 1
    fi
    options+=$'\n'$(mount_line "$directory")
    system+=("$(resolved "$directory")")
    system_spelled+=("$directory")
  fi
done

digest=$(printf '%s\n' "$options" | sha256sum | cut -c1-12)
if [[ ! $digest =~ ^[0-9a-f]{12}$ ]]; then
  echo "sandbox-rc.sh: no SHA-256 digest of the option lines of $file (got '$digest')" >&2
  exit 1
fi
printf '%s\n' "$options"
printf 'test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-%s\n' "$digest"

# The resolver configuration links to a file under /run on a hosted runner, which the tests tagged
# requires-network that run in the sandbox resolve names through; the file alone is mounted, and
# nothing else of /run. Outside the digest: see 3 above.
resolver=${SANDBOX_RC_RESOLV_CONF:-/etc/resolv.conf}
if resolv=$(readlink -e "$resolver") && [ -f "$resolv" ]; then
  held=
  for directory in "${system[@]}"; do
    if under "$directory" "$resolv"; then held=1; fi
  done
  if [ -z "$held" ]; then
    held=$(shows "$resolv")
    if [ -n "$held" ]; then
      echo "sandbox-rc.sh: the file $resolver links to, $resolv, is, holds or lies inside $held, which the sandbox must not show; this runner's layout cannot run the hermetic sandbox" >&2
      exit 1
    fi
    mount_line "$resolv"
  fi
fi

# tool_root PATH: the directory to mount for the tool at PATH (a file or a directory), as spelled
# with no `.` or `..`, or nothing where a system mount shows it at that spelling already or the
# sandbox must not show it. A tool directory reached through a link outside the system mounts
# (a link to /usr/bin) is mounted at its own path, which the mount's link leads to.
tool_root() {
  local path=$1 directory real root base base_real rest held
  path=$(realpath -s -m -- "$path")
  if [ -d "$path" ]; then directory=$path; else directory=$(dirname "$path"); fi
  real=$(resolved "$directory")
  for held in "${system_spelled[@]}"; do
    if under "$held" "$directory"; then return; fi
  done
  held=$(shows "$directory")
  if [ -n "$held" ]; then
    echo "sandbox-rc.sh: the tool directory $directory is, holds or lies inside $held, which the sandbox must not show, so it is not mounted" >&2
    return
  fi
  # The directory the tool was installed in: the first under RUNNER_TEMP or HOME on its path,
  # whether the path and the variable name it as each other does, or each through links.
  root=$directory
  for base in "${RUNNER_TEMP:-}" "${HOME:-}"; do
    [ -n "$base" ] || continue
    base_real=$(resolved "$base")
    base=$(realpath -s -m -- "$base")
    if [ "$directory" != "$base" ] && under "$base" "$directory"; then
      rest=${directory#"${base%/}/"}
      root=${base%/}/${rest%%/*}
      break
    fi
    if [ "$directory" = "$real" ] && [ "$real" != "$base_real" ] && under "$base_real" "$real"; then
      rest=${real#"${base_real%/}/"}
      root=${base_real%/}/${rest%%/*}
      break
    fi
  done
  if [ -n "$(shows "$root")" ]; then
    root=$directory
  fi
  printf '%s\n' "$root"
}

tools=()
IFS=: read -r -a entries <<< "${PATH:-}"
for entry in "${entries[@]}"; do
  if [[ $entry == /* ]] && [ -d "$entry" ]; then
    tools+=("$entry")
  fi
done
for variable in "${TOOL_VARIABLES[@]}"; do
  value=${!variable:-}
  if [[ $value == /* ]] && [ -e "$value" ]; then
    tools+=("$value")
  fi
done
mounted=()
for tool in "${tools[@]}"; do
  root=$(tool_root "$tool")
  if [ -z "$root" ]; then
    continue
  fi
  for held in "${mounted[@]}"; do
    if under "$held" "$root"; then
      continue 2
    fi
  done
  mounted+=("$root")
  mount_line "$root"
done
