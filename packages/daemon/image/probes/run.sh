#!/usr/bin/env bash
# The probe runner: the harness of the worker image's container tests. Each such test is a
# requires-docker tool_harness_test of this file whose images name the loader of the image it
# probes and whose env gives that loader's tag in PROBE_IMAGE; with-tools.sh has loaded the image
# into the test's Docker before this runs (bazel/sh/defs.bzl says what that route gives a test and
# what it closes). This does what the route leaves to each test:
# - copies the probes, the files and the server directories into $TEST_TMPDIR/probe, links
#   dereferenced and every file readable, so a file that reaches the runfiles as a link goes in
#   with its bytes and a probe of any user reads it;
# - runs each probe in a fresh container of PROBE_IMAGE, with no network, the probe's user, the
#   target's limits, its fixed variables and each passthrough variable this process's environment
#   sets, the copy at /probe, put there by `docker cp`: the daemon reads a bind mount's source on
#   its own host, where the sandbox's files are not. /probe/run-probe.sh, written here, starts the
#   target's servers on the container's own loopback, then runs the probe in place of the image's
#   entrypoint, which a worker image sets to `legion`;
# - with --output, copies that directory of each container, passed or failed, into
#   $TEST_UNDECLARED_OUTPUTS_DIR/<name>/ and writes nothing else there, since a relock takes every
#   file there as a refreshed one (bazel/image/relock/relock.sh);
# - removes, on every exit, each container it made, and no image.
# With --expect, the test passes only when every probe but the last passes and the last fails with
# that line on its stderr; without it, when every probe passes. run.test.sh holds each of these.
#
# Usage (the target's args; a path is from the working directory, the runfiles root, where a
# $(rootpath) points):
#   run.sh --cpus <n> --memory <size> [<option>...] <probe>...
#     --user <probe>=<uid>:<gid>   the probe's user, by its file name (default 1000:1000)
#     --env <NAME>=<value>         a fixed variable of every probe
#     --passthrough <NAME>         a variable every probe takes from this process's environment,
#                                  where it is set there; a test also inherits it (env_inherit),
#                                  so its value is in the test's key
#     --file <path>=<source>       the file or directory <source> at /probe/files/<path>
#     --server <name>=<directory>  <directory> at /probe/servers/<name>, served on the container's
#                                  loopback by python3's http.server before each probe, its port in
#                                  PROBE_SERVER_<NAME>
#     --server-command <name>=<port>=<command>
#                                  serve <name> with the shell command <command>, which listens at
#                                  <port>, in place of python3, for an image with no python3
#     --expect <line>              the line the last probe's stderr holds as it fails
#     --output <name>              the directory /probe/outputs/<name>, which every user may write,
#                                  copied out of each probe's container
#   A probe is a *.sh, run by /bin/sh, or a *.py, run by python3, at /probe/<its file name>.
set -euo pipefail

usage='usage: run.sh --cpus <n> --memory <size> [--user <probe>=<uid>:<gid>]... [--env <NAME>=<value>]... [--passthrough <NAME>]... [--file <path>=<source>]... [--server <name>=<directory>]... [--server-command <name>=<port>=<command>]... [--expect <line>] [--output <name>] <probe>...'
refuse() {
  echo "run.sh: $*" >&2
  echo "$usage" >&2
  exit 2
}

# sh_quote <word>: <word> as one single-quoted word of a POSIX shell.
sh_quote() { printf "'%s'" "${1//\'/\'\\\'\'}"; }

name_pattern='^[A-Za-z_][A-Za-z0-9_]*$'
server_pattern='^[a-z][a-z0-9_]*$'

cpus='' memory='' expect='' output=''
declare -A users=() server_dirs=() server_commands=() server_ports=() file_sources=()
fixed=() passthrough=() files=() servers=()
while [ "$#" -gt 0 ]; do
  option=$1
  case $option in
    --cpus | --memory | --user | --env | --passthrough | --file | --server | --server-command | --expect | --output)
      [ "$#" -ge 2 ] || refuse "$option takes a value"
      value=$2
      shift 2
      ;;
    --*) refuse "there is no option $option" ;;
    *) break ;;
  esac
  case $option in
    --cpus) cpus=$value ;;
    --memory) memory=$value ;;
    --user)
      [[ $value =~ ^([^=]+)=([0-9]+:[0-9]+)$ ]] || refuse "--user $value is no <probe>=<uid>:<gid>"
      users[${BASH_REMATCH[1]}]=${BASH_REMATCH[2]}
      ;;
    --env)
      [[ ${value%%=*} =~ $name_pattern && $value == *=* ]] || refuse "--env $value is no <NAME>=<value>"
      fixed+=("$value")
      ;;
    --passthrough)
      [[ $value =~ $name_pattern ]] || refuse "--passthrough $value is no variable name"
      passthrough+=("$value")
      ;;
    --file)
      path=${value%%=*}
      [[ $value == *=?* && -n $path && $path != /* && /$path/ != */../* && /$path/ != */./* && $path != *//* ]] ||
        refuse "--file $value is no <path>=<source> with a relative path that leaves no directory"
      [ -z "${file_sources[$path]+x}" ] || refuse "--file names $path twice"
      file_sources[$path]=${value#*=}
      files+=("$path")
      ;;
    --server)
      name=${value%%=*}
      [[ $name =~ $server_pattern && $value == *=?* ]] || refuse "--server $value is no <name>=<directory> with a name of [a-z0-9_]"
      [ -z "${server_dirs[$name]+x}" ] || refuse "--server names $name twice"
      server_dirs[$name]=${value#*=}
      servers+=("$name")
      ;;
    --server-command)
      [[ $value =~ ^([a-z][a-z0-9_]*)=([0-9]+)=(.+)$ ]] || refuse "--server-command $value is no <name>=<port>=<command>"
      [ -z "${server_commands[${BASH_REMATCH[1]}]+x}" ] || refuse "--server-command names ${BASH_REMATCH[1]} twice"
      server_ports[${BASH_REMATCH[1]}]=${BASH_REMATCH[2]}
      server_commands[${BASH_REMATCH[1]}]=${BASH_REMATCH[3]}
      ;;
    --expect)
      [[ -n $value && $value != *$'\n'* ]] || refuse "--expect takes one line"
      expect=$value
      ;;
    --output)
      [[ $value =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || refuse "--output $value is no directory name"
      [ -z "$output" ] || refuse "--output is given twice"
      output=$value
      ;;
  esac
done
probes=("$@")

[ -n "$cpus" ] && [ -n "$memory" ] || refuse "the target states each container's --cpus and --memory"
[ "${#probes[@]}" -gt 0 ] || refuse "no probe is given"
image=${PROBE_IMAGE:-}
[ -n "$image" ] || refuse "the target gives the tag its image's loader loaded in PROBE_IMAGE"
tmp=${TEST_TMPDIR:-}
[ -n "$tmp" ] || refuse "it runs as a test, in the TEST_TMPDIR Bazel gives"
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-}
[ -z "$output" ] || [ -n "$outputs" ] || refuse "--output copies into the TEST_UNDECLARED_OUTPUTS_DIR Bazel gives a test"

declare -A probe_names=()
for probe in "${probes[@]}"; do
  probe_name=${probe##*/}
  [[ $probe_name == *.sh || $probe_name == *.py ]] || refuse "the probe $probe is neither a *.sh nor a *.py"
  [ "$probe_name" != run-probe.sh ] || refuse "run-probe.sh is the launcher's name, so no probe takes it"
  [ -z "${probe_names[$probe_name]+x}" ] || refuse "two probes are named $probe_name, and each runs at /probe/$probe_name"
  [ -f "$probe" ] || refuse "the probe $probe is no file"
  probe_names[$probe_name]=1
done
for probe_name in "${!users[@]}"; do
  [ -n "${probe_names[$probe_name]+x}" ] || refuse "--user names $probe_name, which is no probe given"
done
for name in "${!server_commands[@]}"; do
  [ -n "${server_dirs[$name]+x}" ] || refuse "--server-command names $name, which no --server gives"
done
for path in "${files[@]}"; do
  [ -e "${file_sources[$path]}" ] || refuse "--file $path=${file_sources[$path]}: there is no such file"
done
for name in "${servers[@]}"; do
  [ -d "${server_dirs[$name]}" ] || refuse "--server $name=${server_dirs[$name]}: there is no such directory"
done

copy=$tmp/probe
rm -rf -- "$copy"
mkdir -p -- "$copy"
for probe in "${probes[@]}"; do
  cp -L -- "$probe" "$copy/${probe##*/}"
done
for path in "${files[@]}"; do
  mkdir -p -- "$(dirname -- "$copy/files/$path")"
  cp -RL -- "${file_sources[$path]}" "$copy/files/$path"
done
for name in "${servers[@]}"; do
  mkdir -p -- "$copy/servers"
  cp -RL -- "${server_dirs[$name]}" "$copy/servers/$name"
done

{
  cat << 'SH'
#!/bin/sh
# Written by packages/daemon/image/probes/run.sh: starts the target's servers on this container's
# loopback, then runs the probe its one argument names in place of this process.
set -eu

# listening <port>: whether a socket of this container listens at TCP <port>.
listening() {
  hex=$(printf '%04X' "$1")
  cat /proc/net/tcp /proc/net/tcp6 2> /dev/null | grep -q "^ *[0-9]*: [0-9A-F]*:$hex [0-9A-F]*:0000 0A "
}

# served <name> <pid> <port>: prints the port at which the server <name>, the process <pid>,
# listens, once it listens: <port>, or, where that is empty, the one python3's http.server names
# in its log. It fails, with the log, where the server ends or has not listened within 30 s.
served() {
  log=/tmp/probe-server-$1.log port=$3 tries=0
  while :; do
    [ -n "$port" ] || port=$(sed -n 's/^Serving HTTP on .* port \([0-9][0-9]*\) .*/\1/p' "$log" 2> /dev/null | head -n 1)
    if [ -n "$port" ] && listening "$port"; then
      echo "$port"
      return 0
    fi
    state=$(sed 's/^.*) //' "/proc/$2/stat" 2> /dev/null | cut -d ' ' -f 1)
    if [ -z "$state" ] || [ "$state" = Z ]; then
      echo "run-probe.sh: the server $1 ended before it listened; its log:" >&2
      cat "$log" >&2
      exit 1
    fi
    tries=$((tries + 1))
    if [ "$tries" -ge 300 ]; then
      echo "run-probe.sh: the server $1 did not listen within 30 s; its log:" >&2
      cat "$log" >&2
      exit 1
    fi
    sleep 0.1
  done
}
SH
  for name in "${servers[@]}"; do
    variable=PROBE_SERVER_${name^^}
    log=/tmp/probe-server-$name.log
    if [ -n "${server_commands[$name]+x}" ]; then
      echo "sh -c $(sh_quote "${server_commands[$name]}") > $log 2>&1 &"
      port=${server_ports[$name]}
    else
      echo "python3 -u -m http.server --bind 127.0.0.1 0 --directory /probe/servers/$name > $log 2>&1 &"
      port=
    fi
    echo "pid=\$!"
    echo "$variable=\$(served $name \"\$pid\" '$port')"
    echo "export $variable"
  done
  cat << 'SH'
case $1 in
  *.py) exec python3 "/probe/$1" ;;
  *) exec /bin/sh "/probe/$1" ;;
esac
SH
} > "$copy/run-probe.sh"

if [ -n "$output" ]; then
  mkdir -p -- "$copy/outputs/$output"
  chmod 0777 -- "$copy/outputs/$output"
fi
chmod -R u+w,a+rX -- "$copy"

current=
cleanup() {
  [ -z "$current" ] || docker rm -f -v "$current" > /dev/null 2>&1 || true
}
trap cleanup EXIT

run_id=$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')
statuses=() copied=true
for index in "${!probes[@]}"; do
  probe_name=${probes[$index]##*/}
  user=${users[$probe_name]:-1000:1000}
  container=legion-probe-$run_id-$index
  create=(docker create --pull=never --network=none --platform linux/amd64 --cpus "$cpus" --memory "$memory"
    --user "$user" --tmpfs /tmp:exec)
  for variable in "${fixed[@]}"; do
    create+=(-e "$variable")
  done
  for variable in "${passthrough[@]}"; do
    [ -z "${!variable+x}" ] || create+=(-e "$variable")
  done
  create+=(--name "$container" --entrypoint /bin/sh "$image" /probe/run-probe.sh "$probe_name")
  echo "run.sh: $probe_name as $user in container $container" >&2
  current=$container
  "${create[@]}" > /dev/null
  docker cp "$copy/." "$container:/probe"

  # The probe's stderr goes to the log and to a file the expected line is looked for in; its
  # stdout stays this process's.
  stderr=$tmp/stderr-$index
  status=0
  (docker start -a "$container" 2>&1 >&3 3>&- | tee -- "$stderr") 3>&1 >&2 || status=$?
  statuses+=("$status")
  echo "run.sh: $probe_name exited $status" >&2

  if [ -n "$output" ]; then
    staged=$tmp/outputs-$index
    if docker cp "$container:/probe/outputs/$output/." "$staged"; then
      if [ -d "$staged" ] && [ -n "$(ls -A -- "$staged")" ]; then
        mkdir -p -- "$outputs/$output"
        cp -R -- "$staged/." "$outputs/$output/"
      fi
    else
      echo "run.sh: /probe/outputs/$output could not be copied out of $probe_name's container" >&2
      copied=false
    fi
  fi
  docker rm -f -v "$container" > /dev/null
  current=
done

failed=()
for index in "${!probes[@]}"; do
  [ "${statuses[$index]}" = 0 ] || failed+=("${probes[$index]##*/}")
done
"$copied" || exit 1
if [ -z "$expect" ]; then
  if [ "${#failed[@]}" -gt 0 ]; then
    echo "run.sh: ${#failed[@]} of ${#probes[@]} probes failed: ${failed[*]}" >&2
    exit 1
  fi
  echo "run.sh: every probe passed: ${probes[*]##*/}" >&2
  exit 0
fi
last=$((${#probes[@]} - 1))
last_name=${probes[$last]##*/}
before=()
for name in "${failed[@]}"; do
  [ "$name" = "$last_name" ] || before+=("$name")
done
if [ "${#before[@]}" -gt 0 ]; then
  echo "run.sh: a probe before the last failed: ${before[*]}" >&2
  exit 1
fi
if [ "${statuses[$last]}" = 0 ]; then
  echo "run.sh: the last probe, $last_name, passed, and it was to fail with the line: $expect" >&2
  exit 1
fi
if ! grep -qxF -- "$expect" "$tmp/stderr-$last"; then
  echo "run.sh: the last probe, $last_name, failed without the line: $expect" >&2
  exit 1
fi
echo "run.sh: the last probe, $last_name, failed with the expected line: $expect" >&2
