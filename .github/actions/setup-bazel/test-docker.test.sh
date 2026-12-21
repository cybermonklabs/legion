#!/usr/bin/env bash
# Harness for .github/actions/setup-bazel/test-docker.sh, the Docker a requires-docker test gets and
# the closed network around it. It runs the script's start and stop as an unprivileged, sandboxed
# Bazel test runs it: with stand-ins for every privileged command first on a PATH that holds
# nothing else but links to the plain tools the script runs, so no real sudo, iptables, ip, mount,
# containerd or dockerd runs, a host's own dockerd is on no PATH the script sees, and nothing under
# /sys/fs/cgroup or /run is written: the stand-ins keep a copy of each for every machine, with the
# cgroups the script makes and the job's sockets the machine has. The job's cgroup and the local
# port range the rules name are this machine's, read here apart from the script's own reading of
# them; <root>, in the checks, is the script's $RUNNER_TEMP/legion-test-docker. Each privileged call
# and each rule is compared as an argument list, so a rule passed as one argument with spaces is not
# the rule. The cases, in order, the first three on one machine and each other on a fresh one:
#   start          start prints the socket of the test Docker, the cgroup a test joins and the
#                  identity of its daemon, one `<name>=<value>` a line and nothing else; makes the
#                  cgroup's tests and dockerd children and the containers' cgroup,
#                  /legion-test-containers, before it inserts the first rule; inserts each of the
#                  14 rules of rules() once, by its exact arguments; writes daemon.json, exactly
#                  (the cgroupfs driver, that cgroup parent),
#                  and containerd.toml (version 2, the CRI plugin disabled); launches the daemons
#                  through one `sudo -n unshare --mount --propagation private bash -c`, whose shell
#                  covers /run/docker.sock with /dev/null and /run/containerd with an empty tmpfs,
#                  then starts containerd on its own socket and becomes dockerd on that socket with
#                  --iptables=false and --ip6tables=false, all in that one mount namespace and both
#                  daemons in the cgroup's dockerd child from their start, behind the bridge it adds;
#   second start   a start over the running test Docker inserts no rule twice, launches nothing,
#                  and prints the same three lines;
#   stop           stop deletes every rule, before it removes any cgroup; sends dockerd one TERM,
#                  finds it ended at the first probe, and sends no kill -9; stops containerd by
#                  pkill's anchored pattern for its own configuration; deletes the bridge; removes
#                  the cgroup's children, the cgroup and the containers' cgroup; and removes its
#                  root;
#   lingering stop a dockerd that runs on for 3 probes after its TERM, as one stopping its
#                  containers does: stop probes it until it ends, sends no kill -9, and stops
#                  containerd only then. The kill -9 of a dockerd still running 30 s after its
#                  TERM is not run: the script measures the 30 s on its own clock ($SECONDS), so
#                  the case would take them;
#   no job sockets on a runner with neither /run/docker.sock nor /run/containerd, start covers
#                  neither and starts both daemons in its one mount namespace all the same;
#   no dockerd     on a runner without dockerd, start prints nothing on stdout, says so on stderr,
#                  succeeds, and runs no sudo;
#   server line    over each runner's Docker reads (.github/scripts/testdata/host-ids), read through
#                  the test Docker's own socket: a change of the engine's version, its API's, its
#                  containerd's or runc's, the storage driver, the cgroup driver or the image store
#                  moves LEGION_TEST_DOCKER_SERVER, and a change of a field it does not read moves
#                  nothing.
#
# Run from anywhere: bash .github/actions/setup-bazel/test-docker.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$script_dir/test-docker.sh
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../scripts/test-lib.sh"
# Each runner's Docker reads, as the README there says they were captured.
fixtures=$script_dir/../../scripts/testdata/host-ids

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
standins=$work/standins
mkdir -p "$standins" "$work/home"

# The stand-in sudo. It logs each call it is given, -n included, in $STANDIN_STATE/sudo.log as a
# record of its argument count and then each argument, every field ended by a NUL, so the log keeps
# where each argument ends (calls reads it). It refuses a call without -n, which would wait for a
# password; then it does as root what the harness reads of the command, against the stand-ins'
# state in $STANDIN_STATE, where fs holds the machine's copy of /sys/fs/cgroup and of /run.
cat > "$standins/sudo" << 'SH'
#!/usr/bin/env bash
# The stand-in sudo: iptables, ip6tables and ip run as their stand-ins, told they run as root.
# mkdir and rmdir act on the copy of /sys/fs/cgroup, and chown is logged alone. kill and pkill act
# on the simulated daemons, rm on the run's own directory alone, and bash -c, alone or under
# unshare, runs its script as root against the copies.
set -euo pipefail
printf '%s\0' "$#" "$@" >> "$STANDIN_STATE/sudo.log"
call=$*
unexpected() {
  echo "stand-in sudo: unexpected command: $call" >&2
  exit 97
}
[ "${1:-}" = -n ] || unexpected
shift
export STANDIN_PRIVILEGED=1
fs=$STANDIN_STATE/fs
# cgroups <path>...: refuses the call where a path is not under /sys/fs/cgroup.
cgroups() {
  local path
  for path in "$@"; do
    case $path in
      /sys/fs/cgroup/*) ;;
      *) unexpected ;;
    esac
  done
}
case ${1:-} in
  iptables | ip6tables | ip) exec "$@" ;;
  mkdir)
    # mkdir -p <cgroup>...: each made in the copy, with its parents.
    [ "${2:-}" = -p ] || unexpected
    cgroups "${@:3}"
    for path in "${@:3}"; do
      mkdir -p "$fs$path"
    done
    ;;
  chown) ;;
  rmdir)
    # rmdir <cgroup>...: each removed from the copy in its turn, as the kernel removes a cgroup
    # that holds no cgroup: its files are the kernel's, and go with it. One that holds a cgroup, or
    # that is not there, stays and fails the call, and the others are still removed, as by rmdir.
    cgroups "${@:2}"
    status=0
    for path in "${@:2}"; do
      held=("$fs$path"/*/)
      if [ -d "$fs$path" ] && [ ! -d "${held[0]}" ]; then
        rm -rf "$fs$path"
      else
        echo "rmdir: failed to remove '$path'" >&2
        status=1
      fi
    done
    exit "$status"
    ;;
  kill)
    # kill <pid> sends the simulated dockerd TERM, kill -9 <pid> ends it, and kill -0 <pid> asks
    # whether it runs; any other pid is no process. A dockerd given dockerd.lingers, a count, runs
    # on after TERM for that many kill -0 probes, as one that stops its containers first does, and
    # the next probe finds it gone.
    shift
    signal=TERM
    case ${1:-} in
      -0 | -9)
        signal=${1#-}
        shift
        ;;
    esac
    [ "$#" -eq 1 ] || unexpected
    up=$STANDIN_STATE/dockerd.up
    stopping=$STANDIN_STATE/dockerd.stopping
    [ -f "$up" ] && read -r pid _ < "$up" && [ "$pid" = "$1" ] || exit 1
    case $signal in
      0)
        [ -f "$stopping" ] || exit 0
        left=$(< "$stopping")
        if [ "$left" -gt 0 ]; then
          echo $((left - 1)) > "$stopping"
        else
          rm "$up" "$stopping"
          exit 1
        fi
        ;;
      TERM)
        if [ -f "$STANDIN_STATE/dockerd.lingers" ]; then
          echo "$(< "$STANDIN_STATE/dockerd.lingers")" > "$stopping"
        else
          rm "$up"
        fi
        ;;
      9) rm -f "$up" "$stopping" ;;
    esac
    ;;
  pkill)
    # pkill -f <pattern> stops the simulated containerd where the pattern matches its command line,
    # an extended regular expression over its arguments joined by spaces, as pgrep reads one.
    [ "$#" -eq 3 ] && [ "$2" = -f ] || unexpected
    up=$STANDIN_STATE/containerd.up
    [ -f "$up" ] && [[ $(< "$up") =~ $3 ]] || exit 1
    rm "$up"
    ;;
  rm)
    # The one rm the script runs as root removes its own root, under $RUNNER_TEMP; the stand-in
    # removes no other path.
    for argument in "${@:2}"; do
      case $argument in
        -rf | "$RUNNER_TEMP"/*) ;;
        *) unexpected ;;
      esac
    done
    exec "$@"
    ;;
  unshare)
    # unshare --mount --propagation private bash -c <script>: the script, run as bash -c below, in
    # a mount namespace of its own: STANDIN_MOUNT_NAMESPACE, numbered from 1 on each machine, which
    # mount, containerd and dockerd record.
    [ "$#" -eq 7 ] && [ "$2 $3 $4 $5 $6" = "--mount --propagation private bash -c" ] || unexpected
    echo unshare >> "$STANDIN_STATE/namespaces"
    mapfile -t namespaces < "$STANDIN_STATE/namespaces"
    export STANDIN_MOUNT_NAMESPACE=${#namespaces[@]}
    shift 4
    ;&
  bash)
    # bash -c <script>: the script, run by bash as root, with each path quoted in it that starts
    # at /sys/fs/cgroup or /run (an opening quote, then the path) moved into the copy, so it writes
    # nothing of the host's and finds the job's sockets this machine has. Without unshare it runs
    # in the runner's own mount namespace, where the stand-in mount refuses.
    [ "$#" -eq 3 ] && [ "$2" = -c ] || unexpected
    script=${3//"'/sys/fs/cgroup/"/"'$fs/sys/fs/cgroup/"}
    exec bash -c "${script//"'/run/"/"'$fs/run/"}"
    ;;
  *) unexpected ;;
esac
SH

# The simulated containerd and dockerd, which their stand-ins run in their own process. Each
# records what the harness reads of a daemon that started, then leaves what the script reads of
# one: no process runs on.
cat > "$work/simulate.py" << 'PY'
"""The simulated containerd and dockerd, run by their stand-ins as `simulate.py <daemon> <option>...`,
and as root alone (the stand-in sudo's STANDIN_PRIVILEGED). It writes, in $STANDIN_STATE, a line
`<namespace> <daemon>` in events, where the namespace is the stand-in unshare's it runs in
(STANDIN_MOUNT_NAMESPACE), or host outside any; <daemon>.options, an option a line, its name, a
space and its value; and <daemon>.cgroup, the cgroup.procs of the copy of /sys/fs/cgroup, as the
script names it, that lists the daemon, or else its parent, since a process starts in its parent's
cgroup: a daemon is in the cgroup its shell joined only where the shell joined it first. Then
containerd records its command line, as pkill reads it, in containerd.up and binds a unix socket at
its --address; dockerd, which takes a containerd socket that is there, writes its --pidfile and
records its pid and --host in dockerd.up, which the stand-in docker reads as a daemon that
answers."""

import os
import socket
import stat
import sys

state = os.environ["STANDIN_STATE"]
daemon, argv = sys.argv[1], sys.argv[1:]
if os.environ.get("STANDIN_PRIVILEGED") != "1":
    sys.exit(f"stand-in {daemon}: run outside sudo, as no daemon of the script is")
namespace = os.environ.get("STANDIN_MOUNT_NAMESPACE", "host")

# Each option, `--name value` or `--name=value`, in its order.
options = []
rest = argv[1:]
while rest:
    name = rest.pop(0)
    if not name.startswith("--"):
        sys.exit(f"stand-in {daemon}: {name} is no option")
    if "=" in name:
        name, value = name.split("=", 1)
    elif rest:
        value = rest.pop(0)
    else:
        sys.exit(f"stand-in {daemon}: {name} has no value")
    options.append((name, value))
option = dict(options)


def write(name, text, mode="w"):
    with open(os.path.join(state, name), mode) as file:
        file.write(text)


def cgroup():
    """The cgroup.procs of the copy that lists this process, else the one that lists its parent,
    by the path the script names; nothing where neither is listed."""
    copy = os.path.join(state, "fs")
    listed = []
    for directory, _, files in os.walk(os.path.join(copy, "sys", "fs", "cgroup")):
        if "cgroup.procs" in files:
            path = os.path.join(directory, "cgroup.procs")
            with open(path) as file:
                listed.append((path[len(copy) :], file.read().split()))
    for pid in (os.getpid(), os.getppid()):
        for path, pids in listed:
            if str(pid) in pids:
                return path
    return ""


write(f"{daemon}.cgroup", cgroup() + "\n")
write(f"{daemon}.options", "".join(f"{name} {value}\n" for name, value in options))
write("events", f"{namespace} {daemon}\n", "a")
if daemon == "containerd":
    write("containerd.up", " ".join(argv) + "\n")
    # A bind by the name in its own directory: the path under a test's TMPDIR can pass the 108
    # bytes a unix socket's address holds.
    address = option["--address"]
    os.chdir(os.path.dirname(address))
    with socket.socket(socket.AF_UNIX) as listener:
        listener.bind(os.path.basename(address))
else:
    containerd = option.get("--containerd", "")
    if not (os.path.exists(containerd) and stat.S_ISSOCK(os.stat(containerd).st_mode)):
        sys.exit(f"stand-in dockerd: no containerd socket at --containerd {containerd!r}")
    with open(option["--pidfile"], "w") as file:
        file.write(f"{os.getpid()}\n")
    write("dockerd.up", f"{os.getpid()} {option['--host']}\n")
PY

cat > "$standins/iptables" << 'SH'
#!/usr/bin/env bash
# The stand-in iptables and ip6tables: one table for both, a rule a line: the command and the rule's
# arguments (the chain, the match), each quoted as printf %q quotes it, so two rules are one line
# only where their argument lists are one list. -C succeeds when the rule is there, -I inserts it
# at the head, and -D deletes one copy of it, failing where there is none, as the real ones do.
# -I refuses a rule whose --path names no directory of the copy of /sys/fs/cgroup, since xt_cgroup
# resolves the path when the rule is inserted. Each refuses a caller that is not root.
set -euo pipefail
command=${0##*/}
[ "${STANDIN_PRIVILEGED:-}" = 1 ] || {
  echo "$command: Permission denied (you must be root)" >&2
  exit 4
}
operation=${1:-}
shift
printf -v rule '%q ' "$command" "$@"
rule=${rule% }
table=$STANDIN_STATE/rules
mapfile -t rules < "$table"
missing() {
  echo "$command: Bad rule (does a matching rule exist in that chain?)." >&2
  exit 1
}
case $operation in
  -C)
    for line in "${rules[@]}"; do
      [ "$line" != "$rule" ] || exit 0
    done
    missing
    ;;
  -I)
    previous=
    for argument in "$@"; do
      if [ "$previous" = --path ] && [ ! -d "$STANDIN_STATE/fs/sys/fs/cgroup$argument" ]; then
        echo "$command v1.8.10 (nf_tables): Could not process rule: No such file or directory" >&2
        exit 1
      fi
      previous=$argument
    done
    printf '%s\n' "$rule" "${rules[@]}" > "$table"
    ;;
  -D)
    kept=()
    found=false
    for line in "${rules[@]}"; do
      if ! "$found" && [ "$line" = "$rule" ]; then
        found=true
      else
        kept+=("$line")
      fi
    done
    "$found" || missing
    if [ "${#kept[@]}" -eq 0 ]; then
      : > "$table"
    else
      printf '%s\n' "${kept[@]}" > "$table"
    fi
    ;;
  *)
    echo "stand-in $command: unexpected arguments: $operation $*" >&2
    exit 97
    ;;
esac
SH
ln -s iptables "$standins/ip6tables"

cat > "$standins/ip" << 'SH'
#!/usr/bin/env bash
# The stand-in ip: a file under $STANDIN_STATE/links for each link it added, holding what was done
# to it, a line each (its type, each address, up). `link show` fails until `link add`, as for a
# device that does not exist, and runs for any caller; every change refuses a caller that is not
# root.
set -euo pipefail
links=$STANDIN_STATE/links
unexpected() {
  echo "stand-in ip: unexpected arguments: $*" >&2
  exit 97
}
privileged() {
  [ "${STANDIN_PRIVILEGED:-}" = 1 ] || {
    echo "RTNETLINK answers: Operation not permitted" >&2
    exit 2
  }
}
exists() {
  [ -f "$links/$1" ] || {
    echo "Cannot find device \"$1\"" >&2
    exit 1
  }
}
case "${1:-} ${2:-}" in
  "link show")
    [ "$#" -eq 3 ] || unexpected "$@"
    [ -f "$links/$3" ] || {
      echo "Device \"$3\" does not exist." >&2
      exit 1
    }
    echo "1: $3: <BROADCAST,MULTICAST> mtu 1500"
    ;;
  "link add")
    privileged
    [ "$#" -eq 5 ] && [ "$4 $5" = "type bridge" ] || unexpected "$@"
    [ ! -e "$links/$3" ] || {
      echo "RTNETLINK answers: File exists" >&2
      exit 2
    }
    echo "type bridge" > "$links/$3"
    ;;
  "addr add")
    privileged
    [ "$#" -eq 5 ] && [ "$4" = dev ] || unexpected "$@"
    exists "$5"
    echo "addr $3" >> "$links/$5"
    ;;
  "link set")
    privileged
    [ "$#" -eq 4 ] && [ "$4" = up ] || unexpected "$@"
    exists "$3"
    echo up >> "$links/$3"
    ;;
  "link del")
    privileged
    [ "$#" -eq 3 ] || unexpected "$@"
    exists "$3"
    rm "$links/$3"
    ;;
  *) unexpected "$@" ;;
esac
SH

cat > "$standins/docker" << 'SH'
#!/usr/bin/env bash
# The stand-in docker: `docker version` answers, as the real one does, where a dockerd listens on
# $DOCKER_HOST: the host the simulated dockerd took. Its two reads of that daemon, `version
# --format '{{json .Server}}'` and `info --format '{{json .}}'`, print docker-server.json and
# docker-info.json of $STANDIN_DOCKER_READS, the daemon's answers, and each is logged in
# $STANDIN_STATE/docker.log with the DOCKER_HOST it was asked of.
set -euo pipefail
case "$*" in
  version) read=answer ;;
  "version --format {{json .Server}}") read=docker-server.json ;;
  "info --format {{json .}}") read=docker-info.json ;;
  *)
    echo "stand-in docker: unexpected arguments: $*" >&2
    exit 97
    ;;
esac
up=$STANDIN_STATE/dockerd.up
[ -f "$up" ] && read -r _ host < "$up" && [ "$host" = "${DOCKER_HOST:-}" ] || {
  echo "Cannot connect to the Docker daemon at ${DOCKER_HOST:-unix:///var/run/docker.sock}. Is the docker daemon running?" >&2
  exit 1
}
if [ "$read" = answer ]; then
  echo "Server: stand-in dockerd"
  exit 0
fi
printf '%s %s\n' "$read" "$DOCKER_HOST" >> "$STANDIN_STATE/docker.log"
cat "$STANDIN_DOCKER_READS/$read"
SH

cat > "$standins/dockerd" << 'SH'
#!/usr/bin/env bash
# The stand-in dockerd and containerd: the simulated daemon of the name it runs by, in this
# process, so a daemon a shell execs keeps the shell's pid, as the real one does. The simulation
# refuses a caller that is not root; start's `command -v dockerd` only finds this file.
exec python3 "$STANDIN_SIMULATE" "${0##*/}" "$@"
SH
ln -s dockerd "$standins/containerd"

cat > "$standins/mount" << 'SH'
#!/usr/bin/env bash
# The stand-in mount: `mount --bind /dev/null <path>` and `mount -t tmpfs -o <options> tmpfs <dir>`
# alone, as root, on a path of the copy that is there (a directory, for the tmpfs), as the real one
# needs, and only in a mount namespace of the stand-in unshare: in the runner's own it would cover
# the path for every process on the runner, the job's own Docker among them. It records each in
# $STANDIN_STATE/events as `<namespace> mount <argument>...`, the path as the script named it.
set -euo pipefail
refuse() {
  echo "$1" >&2
  exit "${2:-97}"
}
[ "${STANDIN_PRIVILEGED:-}" = 1 ] || refuse "mount: only root can do that" 1
[ -n "${STANDIN_MOUNT_NAMESPACE:-}" ] || refuse "stand-in mount: in the runner's own mount namespace: mount $*"
if [ "$#" -eq 3 ] && [ "$1 $2" = "--bind /dev/null" ]; then
  kind='file'
elif [ "$#" -eq 6 ] && [ "$1 $2 $3" = "-t tmpfs -o" ] && [ "$5" = tmpfs ]; then
  kind='directory'
else
  refuse "stand-in mount: unexpected arguments: $*"
fi
target=${!#}
case $target in
  "$STANDIN_STATE"/fs/*) ;;
  *) refuse "stand-in mount: $target is a path of the host's, not of the copy" ;;
esac
[ -e "$target" ] || refuse "mount: $target: mount point does not exist." 32
[ "$kind" = file ] || [ -d "$target" ] || refuse "mount: $target: mount point is not a directory." 32
printf '%s mount %s %s\n' "$STANDIN_MOUNT_NAMESPACE" "${*:1:$#-1}" "${target#"$STANDIN_STATE/fs"}" \
  >> "$STANDIN_STATE/events"
SH
chmod +x "$standins"/*

# The interpreter's own path, not a version manager's shim, which reads an environment the run of
# the script does not have.
python=$(python3 -c 'import sys; print(sys.executable)')

# make_bin <dir> <stand-in>...: the PATH of a run of the script: the named stand-ins, links to the
# plain tools the script and the stand-ins run, and nothing else.
make_bin() {
  local dir=$1 tool
  shift
  mkdir -p "$dir"
  for tool in awk bash cat dirname id mkdir rm sleep tail tr; do
    ln -s "$(type -P "$tool")" "$dir/$tool"
  done
  ln -s "$python" "$dir/python3"
  for tool in "$@"; do
    ln -s "$standins/$tool" "$dir/$tool"
  done
}
make_bin "$work/bin" sudo iptables ip6tables ip docker dockerd containerd mount
make_bin "$work/bin-no-dockerd" sudo iptables ip6tables ip docker

# machine <name> [<path>...]: a fresh runner for the cases that follow: its RUNNER_TEMP, and the
# stand-ins' state, with no rule, no link, no namespace and no daemon, and in fs a copy of
# /sys/fs/cgroup that holds the job's cgroup alone and one of /run that holds each path named, a
# file each: the job's own Docker's sockets that this runner has. Its daemon answers the Docker
# reads of the amd64 runner, until a case sets reads to another directory of them.
machine() {
  local path
  runner_temp=$work/$1/runner-temp
  state=$work/$1/state
  fs=$state/fs
  mkdir -p "$runner_temp" "$state/links" "$fs/sys/fs/cgroup$job" "$fs/run"
  : > "$state/rules"
  : > "$state/namespaces"
  : > "$state/events"
  : > "$state/docker.log"
  for path in "${@:2}"; do
    mkdir -p "$fs$(dirname "$path")"
    : > "$fs$path"
  done
  root=$runner_temp/legion-test-docker
  socket=$root/docker.sock
  reads=$fixtures/amd64
}

# quoted <argument>...: the arguments as one line, each quoted as printf %q quotes it and one space
# between them: the form of a line of calls and of the stand-in iptables' table, in which two
# argument lists are one line only where they are one list.
quoted() {
  local line
  printf -v line '%q ' "$@"
  printf '%s' "${line% }"
}
# calls <log>: the calls of a stand-in sudo log, one a line, as quoted writes them. Each record is
# the call's argument count and then its arguments, every field ended by a NUL.
calls() {
  local argc argument i
  local -a call
  while IFS= read -r -d '' argc; do
    call=()
    for ((i = 0; i < argc; i++)); do
      IFS= read -r -d '' argument
      call+=("$argument")
    done
    printf '%s\n' "$(quoted "${call[@]}")"
  done < "$1"
}

# run <name> <bin> <command>: runs `test-docker.sh <command>` on the current machine as the
# sandbox runs a test: nothing on PATH but <bin>, and nothing in the environment but what the
# script and the stand-ins read. Its stdout is in $work/<name>.out, its stderr in $work/<name>.err,
# its status in $work/<name>.status, and its sudo calls, one a line (calls), in $work/<name>.sudo.
# A run that fails prints its stderr, which names the step that failed.
run() {
  local name=$1 bin=$2 status=0
  : > "$state/sudo.log"
  env -i PATH="$bin" HOME="$work/home" RUNNER_TEMP="$runner_temp" STANDIN_STATE="$state" \
    STANDIN_SIMULATE="$work/simulate.py" STANDIN_DOCKER_READS="$reads" "$bin/bash" "$script" "$3" \
    > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
  [ "$status" -eq 0 ] || sed 's/^/    /' "$work/$name.err"
  calls "$state/sudo.log" > "$work/$name.sudo"
}

# count <file> <line>: how many lines of the file are exactly the line; nothing where the file is
# missing, which no expected count reads as.
count() { grep -cxF -- "$2" "$1" || true; }
# last <file> <line>: the number of the last line of the file that is exactly the line, or nothing.
last() { grep -nxF -- "$2" "$1" | tail -n 1 | cut -d: -f1 || true; }
# first <file> <regex>: the number of the first line of the file the extended regular expression
# matches, or nothing; final <file> <regex>: that of the last.
first() { grep -nE -- "$2" "$1" | head -n 1 | cut -d: -f1 || true; }
final() { grep -nE -- "$2" "$1" | tail -n 1 | cut -d: -f1 || true; }
# matching <file> <regex>: how many lines of the file the extended regular expression matches.
matching() { grep -cE -- "$2" "$1" || true; }
# events <fields>: the events the stand-ins recorded on this machine, one a line, cut to the fields
# (cut -f): 1 is the mount namespace each was in, 2- what it was.
events() { cut -d' ' -f"$1" "$state/events" 2> /dev/null || true; }
# directory <path>: true when a directory is at the path.
directory() { [ -d "$1" ] && echo true || echo false; }
# before <first> <second>: true when both are line numbers and the first is the smaller.
before() { [ -n "$1" ] && [ -n "$2" ] && [ "$1" -lt "$2" ] && echo true || echo false; }
# lines <file> <line>...: true when the file holds exactly those lines, each ended by a newline.
lines() {
  local file=$1
  shift
  is "$(cat "$file" && echo .)" "$(printf '%s\n' "$@" && echo .)"
}
# shape <file>: the file with the digest of its LEGION_TEST_DOCKER_SERVER line written <digest>.
shape() { sed 's/^\(LEGION_TEST_DOCKER_SERVER=\)[0-9a-f]\{64\}$/\1<digest>/' "$1"; }
# server <name>: the LEGION_TEST_DOCKER_SERVER line of the run's output, or nothing.
server() { grep '^LEGION_TEST_DOCKER_SERVER=' "$work/$1.out" || true; }
# empty <file>: true when the file is there and holds nothing.
empty() { [ -f "$1" ] && [ ! -s "$1" ] && echo true || echo false; }
# gone <path>: true when nothing is at the path.
gone() { [ -e "$1" ] && echo false || echo true; }
# option <daemon> <name>: the value the simulated daemon took for the option, or nothing.
option() {
  local name value
  [ -f "$state/$1.options" ] || return 0
  while read -r name value; do
    if [ "$name" = "$2" ]; then
      printf '%s' "$value"
      return 0
    fi
  done < "$state/$1.options"
}

# What the rules name, read from this machine apart from the script's own reading: the job's
# cgroup v2 path (the `0::` line of /proc/self/cgroup, the cgroup of this harness and of the script
# it starts) and the local port range; and the containers' cgroup, the same on every machine.
job=
while IFS=: read -r id _ path; do
  [ "$id" != 0 ] || job=$path
done < /proc/self/cgroup
net=${job%/}/legion-test-net
tests=$net/tests
dir=/sys/fs/cgroup$net
containers=/legion-test-containers
containers_dir=/sys/fs/cgroup$containers
read -r low high < /proc/sys/net/ipv4/ip_local_port_range
ports=$low:$high
networks=10.210.0.0/15
rules=(
  "iptables OUTPUT -m cgroup --path $net ! -o lo ! -d $networks -j REJECT"
  "iptables OUTPUT -m cgroup --path $tests -o lo ! -p tcp -j REJECT"
  "iptables OUTPUT -m cgroup --path $tests -o lo -p tcp ! --dport $ports -j REJECT"
  "iptables OUTPUT -m cgroup --path $containers ! -o lo ! -d $networks -j REJECT"
  "iptables OUTPUT -m cgroup --path $containers -o lo ! -p tcp -j REJECT"
  "iptables OUTPUT -m cgroup --path $containers -o lo -p tcp ! --dport $ports -j REJECT"
  "iptables FORWARD -s $networks ! -d $networks -j REJECT"
  "iptables INPUT ! -i lo -s $networks -m conntrack --ctstate NEW -j REJECT"
  "ip6tables OUTPUT -m cgroup --path $net ! -o lo -j REJECT"
  "ip6tables OUTPUT -m cgroup --path $tests -o lo ! -p tcp -j REJECT"
  "ip6tables OUTPUT -m cgroup --path $tests -o lo -p tcp ! --dport $ports -j REJECT"
  "ip6tables OUTPUT -m cgroup --path $containers ! -o lo -j REJECT"
  "ip6tables OUTPUT -m cgroup --path $containers -o lo ! -p tcp -j REJECT"
  "ip6tables OUTPUT -m cgroup --path $containers -o lo -p tcp ! --dport $ports -j REJECT"
)
# Each rule as an argument list, as the stand-in iptables keeps it, and the sudo call that inserts
# it: the words of its line above, the command first.
table=() inserts=()
for rule in "${rules[@]}"; do
  read -ra words <<< "$rule"
  table+=("$(quoted "${words[@]}")")
  inserts+=("$(quoted -n "${words[0]}" -I "${words[@]:1}")")
done
mapfile -t sorted_table < <(printf '%s\n' "${table[@]}" | sort)
# What start and stop write and run, as the script must have them: daemon.json; the sudo calls that
# make the cgroups, that remove them, and the head of the one that launches the daemons; and what
# the launch's shell does, in order, on a runner that has both of the job's sockets.
daemon_json='{"exec-opts": ["native.cgroupdriver=cgroupfs"], "cgroup-parent": "/legion-test-containers"}'
mkdir_call=$(quoted -n mkdir -p "$dir/tests" "$dir/dockerd" "$containers_dir")
rmdir_call=$(quoted -n rmdir "$dir/tests" "$dir/dockerd" "$dir" "$containers_dir")
launch=$(quoted -n unshare --mount --propagation private bash -c)
launched=("mount --bind /dev/null /run/docker.sock" "mount -t tmpfs -o mode=0711 tmpfs /run/containerd" containerd dockerd)

machine runner /run/docker.sock /run/containerd/containerd.sock

echo "case: start"
run start "$work/bin" start
check "start exits 0" "$(is "$(< "$work/start.status")" 0)"
check "it prints LEGION_TEST_DOCKER_HOST=unix://<root>/docker.sock, LEGION_TEST_NET_CGROUP=<job cgroup>/legion-test-net/tests and LEGION_TEST_DOCKER_SERVER=<64 hex digits>, one a line, and nothing else" \
  "$(is "$(shape "$work/start.out")" "$(printf '%s\n' "LEGION_TEST_DOCKER_HOST=unix://$socket" "LEGION_TEST_NET_CGROUP=$tests" "LEGION_TEST_DOCKER_SERVER=<digest>")")"
check "it reads the server's version and its information through the test Docker's own socket, once each" \
  "$(lines "$state/docker.log" "docker-server.json unix://$socket" "docker-info.json unix://$socket")"
for i in "${!rules[@]}"; do
  check "it inserts once, an argument a word: ${rules[$i]}" "$(is "$(count "$work/start.sudo" "${inserts[$i]}")" 1)"
done
check "the rules in place are those 14, each once" "$(is "$(sort "$state/rules")" "$(printf '%s\n' "${sorted_table[@]}")")"
check "it makes the cgroup's tests and dockerd children and the containers' cgroup, $containers_dir, in one call" \
  "$(is "$(count "$work/start.sudo" "$mkdir_call")" 1)"
check "it makes them before it inserts the first rule, since xt_cgroup resolves a rule's --path when the rule is inserted" \
  "$(before "$(last "$work/start.sudo" "$mkdir_call")" "$(first "$work/start.sudo" '^-n ip6?tables -I ')")"
check "the containers' cgroup is there once start has run" "$(directory "$fs$containers_dir")"
check "it gives this user the job's cgroup.procs and the tests child" \
  "$(is "$(count "$work/start.sudo" "$(quoted -n chown "$(id -u)" "$(dirname "$dir")/cgroup.procs" "$dir/tests" "$dir/tests/cgroup.procs")")" 1)"
check "it writes daemon.json, exactly: $daemon_json" "$(lines "$root/daemon.json" "$daemon_json")"
check "it writes containerd.toml with version = 2" "$(is "$(count "$root/containerd.toml" 'version = 2')" 1)"
check "containerd.toml disables the CRI plugin" \
  "$(is "$(count "$root/containerd.toml" 'disabled_plugins = ["io.containerd.grpc.v1.cri"]')" 1)"
check "it adds the bridge legiontest0, with 10.210.0.1/16, and sets it up" \
  "$(lines "$state/links/legiontest0" "type bridge" "addr 10.210.0.1/16" up)"
check "it launches the daemons through one sudo -n unshare --mount --propagation private bash -c" \
  "$(is "$(matching "$work/start.sudo" "^$launch ")" 1)"
check "it runs no other unshare and no other bash through sudo" "$(is "$(matching "$work/start.sudo" '^-n (unshare|bash) ')" 1)"
check "its shell covers /run/docker.sock with /dev/null and /run/containerd with an empty tmpfs, then starts one containerd, then one dockerd" \
  "$(is "$(events 2-)" "$(printf '%s\n' "${launched[@]}")")"
check "the two covers, containerd and dockerd are all in the mount namespace of that one unshare" "$(is "$(events 1 | sort -u)" 1)"
check "both daemons are in the cgroup's dockerd child from their start" \
  "$(is "$(cat "$state/containerd.cgroup" "$state/dockerd.cgroup")" "$dir/dockerd/cgroup.procs"$'\n'"$dir/dockerd/cgroup.procs")"
check "containerd runs with --config <root>/containerd.toml" "$(is "$(option containerd --config)" "$root/containerd.toml")"
check "containerd listens on its own socket, <root>/containerd.sock" "$(is "$(option containerd --address)" "$root/containerd.sock")"
check "dockerd runs on that containerd, --containerd <root>/containerd.sock" "$(is "$(option dockerd --containerd)" "$root/containerd.sock")"
check "dockerd runs with --iptables=false" "$(is "$(option dockerd --iptables)" false)"
check "dockerd runs with --ip6tables=false" "$(is "$(option dockerd --ip6tables)" false)"
check "dockerd listens on the socket start prints" "$(is "$(option dockerd --host)" "unix://$socket")"

echo "case: second start"
run again "$work/bin" start
check "a second start exits 0" "$(is "$(< "$work/again.status")" 0)"
check "it prints the same three lines" \
  "$(is "$(cat "$work/again.out")" "$( [ -s "$work/start.out" ] && cat "$work/start.out")")"
check "it inserts no rule" "$(is "$(matching "$work/again.sudo" '^-n ip6?tables -I ')" 0)"
check "the rules in place are still those 14, each once" "$(is "$(sort "$state/rules")" "$(printf '%s\n' "${sorted_table[@]}")")"
check "it launches nothing through sudo" "$(is "$(matching "$work/again.sudo" '^-n (unshare|bash) ')" 0)"
check "the covers and the daemons are still the first start's, each once" "$(is "$(events 2-)" "$(printf '%s\n' "${launched[@]}")")"

echo "case: stop"
# The pid the simulated dockerd wrote; nothing where start wrote none, which no call matches.
pid=$(cat "$root/dockerd.pid" 2> /dev/null || true)
pkill_call=$(quoted -n pkill -f "^containerd --config $root/containerd.toml")
run stop "$work/bin" stop
check "stop exits 0" "$(is "$(< "$work/stop.status")" 0)"
check "no rule is left in place" "$(empty "$state/rules")"
check "it deletes every rule before it removes a cgroup" \
  "$(before "$(final "$work/stop.sudo" '^-n ip6?tables -D ')" "$(last "$work/stop.sudo" "$rmdir_call")")"
check "it sends dockerd one TERM" "$(is "$(count "$work/stop.sudo" "$(quoted -n kill "$pid")")" 1)"
check "it probes dockerd once, and finds it ended" "$(is "$(count "$work/stop.sudo" "$(quoted -n kill -0 "$pid")")" 1)"
check "it sends no kill -9 to a dockerd that ended" "$(is "$(count "$work/stop.sudo" "$(quoted -n kill -9 "$pid")")" 0)"
check "it stops the dockerd start started" "$(gone "$state/dockerd.up")"
check "it runs pkill -f with the anchored pattern ^containerd --config <root>/containerd.toml, once" \
  "$(is "$(count "$work/stop.sudo" "$pkill_call")" 1)"
check "the pattern stops the containerd start started" "$(gone "$state/containerd.up")"
check "it deletes the bridge" "$(gone "$state/links/legiontest0")"
check "it removes the cgroup's children, the cgroup and the containers' cgroup, in one call" \
  "$(is "$(count "$work/stop.sudo" "$rmdir_call")" 1)"
check "the cgroup and the containers' cgroup are gone" "$(is "$(gone "$fs$dir") $(gone "$fs$containers_dir")" "true true")"
check "it removes its root" "$(gone "$root")"

machine lingering /run/docker.sock /run/containerd/containerd.sock

echo "case: stop of a dockerd that runs on after its TERM"
run lingering-start "$work/bin" start
check "start exits 0" "$(is "$(< "$work/lingering-start.status")" 0)"
pid=$(cat "$root/dockerd.pid" 2> /dev/null || true)
pkill_call=$(quoted -n pkill -f "^containerd --config $root/containerd.toml")
# This dockerd answers 3 more probes after its TERM, as one that stops its containers first does.
echo 3 > "$state/dockerd.lingers"
run lingering "$work/bin" stop
probe=$(quoted -n kill -0 "$pid")
check "stop exits 0" "$(is "$(< "$work/lingering.status")" 0)"
check "it sends dockerd one TERM" "$(is "$(count "$work/lingering.sudo" "$(quoted -n kill "$pid")")" 1)"
check "it probes dockerd until it ends: running 3 times, then ended" "$(is "$(count "$work/lingering.sudo" "$probe")" 4)"
check "it sends no kill -9 to a dockerd that ends within 30 s" \
  "$(is "$(count "$work/lingering.sudo" "$(quoted -n kill -9 "$pid")")" 0)"
check "it stops containerd only once dockerd has ended" \
  "$(before "$(last "$work/lingering.sudo" "$probe")" "$(last "$work/lingering.sudo" "$pkill_call")")"
check "dockerd has ended" "$(gone "$state/dockerd.up")"

machine sockless

echo "case: a runner without the job's sockets"
run sockless "$work/bin" start
check "start exits 0" "$(is "$(< "$work/sockless.status")" 0)"
check "its shell covers nothing, as neither /run/docker.sock nor /run/containerd is there, and starts one containerd, then one dockerd, in the mount namespace of its one unshare" \
  "$(lines "$state/events" "1 containerd" "1 dockerd")"

machine bare

echo "case: no dockerd"
run bare "$work/bin-no-dockerd" start
check "start exits 0" "$(is "$(< "$work/bare.status")" 0)"
check "it prints nothing on stdout" "$(empty "$work/bare.out")"
check "it says on stderr that the runner has no dockerd" "$(contains "$(< "$work/bare.err")" "this runner has no dockerd")"
check "it runs no sudo" "$(empty "$work/bare.sudo")"

# Each row: the Docker read a change is made to, the change (a Python statement over the document,
# d), and whether it moves LEGION_TEST_DOCKER_SERVER: each field start hashes, and fields it does
# not read, of which the second Components entry and the DriverStatus row are of the same lists as
# a field it reads.
server_rows='docker-server.json|d["Version"] = "99.0.0"|moves|the engine version
docker-server.json|d["ApiVersion"] = "1.99"|moves|the API version
docker-server.json|next(c for c in d["Components"] if c["Name"] == "containerd")["Version"] = "9.9.9"|moves|the containerd version
docker-server.json|next(c for c in d["Components"] if c["Name"] == "runc")["Version"] = "9.9.9"|moves|the runc version
docker-info.json|d["Driver"] = "vfs"|moves|the storage driver
docker-info.json|d["CgroupDriver"] = "systemd"|moves|the cgroup driver
docker-info.json|d["DriverStatus"] = [["driver-type", "io.containerd.snapshotter.v1"]]|moves|the image store, containerd'"'"'s
docker-server.json|d["BuildTime"] = "2099-01-01T00:00:00.000000000+00:00"|stays|the build time
docker-server.json|d["Components"].append({"Name": "docker-init", "Version": "9.9.9"})|stays|a component it does not read
docker-info.json|d["ContainersRunning"] = 7|stays|the running containers
docker-info.json|d["DriverStatus"] = [["Backing Filesystem", "xfs"]]|stays|a DriverStatus row other than driver-type'
for runner in amd64 arm64; do
  machine "server-$runner" /run/docker.sock /run/containerd/containerd.sock
  echo "case: the server line over the $runner runner's Docker reads"
  reads=$fixtures/$runner
  run "server-$runner" "$work/bin" start
  check "start exits 0" "$(is "$(< "$work/server-$runner.status")" 0)"
  check "it prints a LEGION_TEST_DOCKER_SERVER line of 64 hex digits" \
    "$(contains "$(server "server-$runner")" '^LEGION_TEST_DOCKER_SERVER=[0-9a-f]\{64\}$')"
  while IFS='|' read -r -u 3 file change effect what; do
    reads=$work/server-$runner/reads
    rm -rf "$reads"
    cp -R "$fixtures/$runner" "$reads"
    python3 -c 'import json, sys
path = sys.argv[1]
with open(path) as file:
    d = json.load(file)
exec(sys.argv[2])
with open(path, "w") as file:
    json.dump(d, file)' "$reads/$file" "$change"
    run "server-$runner-row" "$work/bin" start
    if [ "$effect" = moves ]; then
      check "$what moves it" "$(is "$( [ -n "$(server "server-$runner-row")" ] &&
        [ "$(server "server-$runner-row")" != "$(server "server-$runner")" ] && echo moved)" moved)"
    else
      check "$what moves nothing" \
        "$(is "$( { [ -n "$(server "server-$runner")" ] && server "server-$runner-row"; } || echo none)" "$(server "server-$runner")")"
    fi
  done 3<<< "$server_rows"
done

summary "test-docker.sh starts its own containerd and dockerd once, in a mount namespace that covers the job's sockets, closes the network of the tests and of the containers with each rule once, prints the identity of its daemon read through its own socket, stop undoes it all, and a runner without dockerd gets none of it"
