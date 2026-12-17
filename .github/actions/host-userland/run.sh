#!/usr/bin/env bash
# run.sh <command> [<argument>...]: runs the command in the leg's userland container (start.sh,
# LEGION_USERLAND), in this directory, with this process's whole environment, and exits with its
# status. bin/bazel runs each Bazel command of the leg through it, and setup-bazel the identities
# it reads from the userland.
#
# The whole environment, and no list of names: each variable is handed to `docker exec` by name
# (`--env NAME`), which takes its value from the docker client's own environment, so a value of
# any bytes, newlines among them, arrives as it is and none is on a command line. A variable the
# docker client itself reads (DOCKER_HOST and the others below) would point the client at another
# daemon, so the client runs without them and each reaches the command by its value. The one change
# is PATH, less this action's bin/: that bazel is the runner side's way in, and a command in the
# container that runs bazel (a test among them) runs the bazelisk after it on PATH, as on the
# runner. The container's own variables are only those the image sets and the leg's environment
# does not.
#
# The command runs in this step's own cgroup, as it would on the runner, and not in the one Docker
# makes for the container: a requires-docker test joins a cgroup the test Docker made under this
# step's (.github/actions/setup-bazel/test-docker.sh), and cgroup v2 lets an unprivileged process
# move only between cgroups below one it may write, which test-docker.sh delegates from this
# step's. The command's first shell moves itself there through sudo (root in the container, which
# shares the runner's cgroups), then becomes the command.
set -euo pipefail

[ $# -gt 0 ] || { echo "usage: run.sh <command> [<argument>...]" >&2; exit 2; }
name=${LEGION_USERLAND:-}
[ -n "$name" ] || {
  echo "host-userland: LEGION_USERLAND is unset, so this leg started no userland container (the host-userland action) to run $1 in" >&2
  exit 2
}

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
path=":$PATH:"
path=${path//:$here\/bin:/:}
path=${path#:}
PATH=${path%:}
export PATH

# The variables the docker client reads to choose its daemon and its API.
client=(DOCKER_HOST DOCKER_CONTEXT DOCKER_API_VERSION DOCKER_CERT_PATH DOCKER_TLS_VERIFY DOCKER_CONFIG)
pass=()
unset_client=()
while IFS= read -r -d '' entry; do
  variable=${entry%%=*}
  case " ${client[*]} " in
    *" $variable "*)
      pass+=(--env "$entry")
      unset_client+=(-u "$variable")
      ;;
    *) pass+=(--env "$variable") ;;
  esac
done < <(env -0)

cgroup=$(awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup)
# shellcheck disable=SC2016 # $0, $$ and $@ are the container shell's.
join='if [ -n "$0" ]; then printf "%s\n" "$$" | sudo -n tee "/sys/fs/cgroup$0/cgroup.procs" > /dev/null || { echo "host-userland: cannot run in the cgroup $0 of the step" >&2; exit 125; }; fi; exec "$@"'
exec env "${unset_client[@]}" docker exec --interactive --workdir "$PWD" "${pass[@]}" "$name" \
  bash -c "$join" "$cgroup" "$@"
