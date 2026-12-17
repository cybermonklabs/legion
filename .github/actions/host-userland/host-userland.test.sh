#!/usr/bin/env bash
# Tests for start.sh, run.sh and bin/bazel, with a stand-in docker first on PATH that writes each
# call's arguments, and the docker client's own environment, to a log, one call a file.
#   run.sh     each variable of the caller's environment reaches `docker exec` by name, one set just
#              before the call and one whose value holds a newline among them; the docker client's
#              own variables reach it by value and are kept from the client; PATH arrives less bin/;
#              the directory, the container and the command's words go through in order; the
#              command's status is run.sh's; an unset LEGION_USERLAND is refused before any docker
#              call, and so is no command.
#   bin/bazel  runs `bazel` and its arguments through run.sh.
#   start.sh   starts one container of the image with the runner's namespaces and the shared
#              directories, each once, at their own paths; writes the three variables; refuses an
#              image named without a digest, and an image with no user for the runner's uid.
set -uo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$here/../../scripts/test-lib.sh"

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/host-userland.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
standins=$work/standins
mkdir -p "$standins"
cat > "$standins/docker" << 'SH'
#!/usr/bin/env bash
# The stand-in docker: each call's words, then the client's environment, in a numbered file.
n=$(($(find "$STANDIN_LOG" -name '*.args' | wc -l) + 1))
printf '%s\0' "$@" > "$STANDIN_LOG/$n.args"
env -0 > "$STANDIN_LOG/$n.env"
case $1 in
  exec)
    # start.sh's `docker exec <name> id -un` answers the image's user.
    if [ "${*: -2}" = "id -un" ]; then echo runner; fi
    exit "${STANDIN_EXEC_STATUS:-0}"
    ;;
  run) echo 0123456789ab ;;
  image) echo 123456789 ;;
esac
exit 0
SH
chmod +x "$standins/docker"

log=$work/log
fresh_log() { rm -rf "$log"; mkdir -p "$log"; }
# words <n>: the words of call n, one a line.
words() { tr '\0' '\n' < "$log/$1.args"; }
calls() { find "$log" -name '*.args' | wc -l | tr -d ' '; }
client_env() { tr '\0' '\n' < "$log/$1.env"; }

export STANDIN_LOG=$log
base_path="$standins:$here/bin:/usr/bin:/bin"

echo "case: run.sh passes the whole environment by name"
fresh_log
out=$(cd "$work" && env -i PATH="$base_path" HOME="$work" STANDIN_LOG="$log" LEGION_USERLAND=legion-userland \
  PROBE_FRESH=set-just-before PROBE_LINES=$'one\ntwo' DOCKER_HOST=unix:///test/docker.sock \
  bash "$here/run.sh" bazel test //some:target 2>&1)
status=$?
check "it exits with the command's status, 0" "$(is "$status" 0)"
check "it calls docker once" "$(is "$(calls)" 1)"
w=$(words 1)
check "the call is docker exec --interactive --workdir <this directory>" \
  "$(is "$(sed -n '1,4p' <<< "$w" | tr '\n' ' ')" "exec --interactive --workdir $work ")"
check "a variable set just before the call goes by name" "$(contains "$w" '^PROBE_FRESH$')"
check "a value with a newline goes by name, never on the command line" \
  "$(is "$(contains "$w" '^PROBE_LINES$')$(contains "$w" '^two$')" truefalse)"
check "the client holds that value itself" "$(contains "$(client_env 1)" '^PROBE_LINES=one$')"
check "DOCKER_HOST goes by value" "$(contains "$w" '^DOCKER_HOST=unix:///test/docker.sock$')"
check "the client runs without DOCKER_HOST" "$(is "$(contains "$(client_env 1)" '^DOCKER_HOST=')" false)"
names=$(cd "$work" && env -i PATH="$base_path" HOME="$work" STANDIN_LOG="$log" LEGION_USERLAND=legion-userland \
  PROBE_FRESH=set-just-before PROBE_LINES=$'one\ntwo' DOCKER_HOST=unix:///test/docker.sock \
  bash -c 'env -0' | tr '\0' '\n' | sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' | grep -v -x -e _ -e SHLVL -e PWD -e OLDPWD | sort -u)
passed=$(awk 'prev == "--env" {sub(/=.*/, ""); print} {prev = $0}' <<< "$w" | sort -u)
missing=$(comm -23 <(printf '%s\n' "$names") <(printf '%s\n' "$passed"))
check "every variable of the caller's environment is passed (missing: ${missing:-none})" "$(is "$missing" "")"
# after <words>: the words of call 1 after the container's name, from the shell that joins the cgroup.
after() { awk 'seen {print} $0 == "legion-userland" {seen = 1}' <<< "$1"; }
step_cgroup=$(awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup)
a=$(after "$w")
check "the container is LEGION_USERLAND's, its shell joins this step's cgroup, then the command and its words in order" \
  "$(is "$(sed -n '1,2p;4,$p' <<< "$a" | tr '\n' ' ')" "bash -c $step_cgroup bazel test //some:target ")"
# shellcheck disable=SC2016 # the container shell's $0 and $@, matched as text.
check "that shell writes its own pid to the cgroup's cgroup.procs through sudo, then becomes the command" \
  "$(contains "$(sed -n 3p <<< "$a")" 'sudo -n tee "/sys/fs/cgroup$0/cgroup.procs".*exec "$@"$')"
check "PATH reaches the container less bin/" \
  "$(is "$(client_env 1 | sed -n 's/^PATH=//p')" "$standins:/usr/bin:/bin")"

echo "case: run.sh exits with the command's status"
fresh_log
(cd "$work" && env -i PATH="$base_path" STANDIN_LOG="$log" STANDIN_EXEC_STATUS=7 LEGION_USERLAND=legion-userland \
  bash "$here/run.sh" false) > /dev/null 2>&1
check "a command that exits 7 makes run.sh exit 7" "$(is "$?" 7)"

echo "case: run.sh refuses a leg with no userland container"
fresh_log
err=$(cd "$work" && env -i PATH="$base_path" STANDIN_LOG="$log" bash "$here/run.sh" bazel version 2>&1)
status=$?
check "it exits 2" "$(is "$status" 2)"
check "it names LEGION_USERLAND" "$(contains "$err" 'LEGION_USERLAND is unset')"
check "it calls no docker" "$(is "$(calls)" 0)"
err=$(cd "$work" && env -i PATH="$base_path" STANDIN_LOG="$log" LEGION_USERLAND=legion-userland bash "$here/run.sh" 2>&1)
check "it refuses no command, with exit 2" "$(is "$?" 2)"

echo "case: bin/bazel runs bazel through run.sh"
fresh_log
(cd "$work" && env -i PATH="$base_path" STANDIN_LOG="$log" LEGION_USERLAND=legion-userland \
  "$here/bin/bazel" info output_base) > /dev/null 2>&1
check "it exits 0" "$(is "$?" 0)"
check "the command is bazel info output_base" \
  "$(is "$(words 1 | tail -n 3 | tr '\n' ' ')" "bazel info output_base ")"

echo "case: start.sh starts one container with the runner's namespaces and shared directories"
fresh_log
home=$work/home
mkdir -p "$home/work/_temp" "$home/work/legion/legion" "$work/toolcache"
env_file=$work/github-env
: > "$env_file"
out=$(env -i PATH="$standins:/usr/bin:/bin" STANDIN_LOG="$log" HOME="$home" RUNNER_TEMP="$home/work/_temp" \
  GITHUB_WORKSPACE="$home/work/legion/legion" RUNNER_TOOL_CACHE="$work/toolcache" GITHUB_ENV="$env_file" \
  bash "$here/start.sh" ghcr.io:443/cybermonklabs/legion/ci@sha256:0123 2>&1)
status=$?
check "it exits 0" "$(is "$status" 0)"
run_call=$(for f in "$log"/*.args; do if [ "$(head -c 4 "$f")" = run$'\0' ]; then tr '\0' '\n' < "$f"; fi; done)
for option in --privileged '--network host' '--pid host' '--ipc host' '--cgroupns host' "--user $(id -u):$(id -g)"; do
  check "it runs the container with $option" "$(contains "$(tr '\n' ' ' <<< "$run_call")" " $option ")"
done
volumes=$(awk 'prev == "--volume" {print} {prev = $0}' <<< "$run_call")
check "it shares the home, the tool cache, /tmp and /run at their own paths, each once" \
  "$(is "$(sort <<< "$volumes" | tr '\n' ' ')" "$(printf '%s\n' "$home:$home" "$work/toolcache:$work/toolcache" /run:/run /tmp:/tmp | sort | tr '\n' ' ')")"
check "it starts the image to sleep" "$(is "$(tail -n 2 <<< "$run_call" | tr '\n' ' ')" "ghcr.io:443/cybermonklabs/legion/ci@sha256:0123 infinity ")"
check "it writes LEGION_USERLAND" "$(contains "$(cat "$env_file")" '^LEGION_USERLAND=legion-userland$')"
check "it writes LEGION_USERLAND_IMAGE" "$(contains "$(cat "$env_file")" '^LEGION_USERLAND_IMAGE=ghcr.io:443/cybermonklabs/legion/ci@sha256:0123$')"
check "it writes LEGION_USERLAND_OPTIONS with the mounts" \
  "$(contains "$(cat "$env_file")" "^LEGION_USERLAND_OPTIONS=--privileged .*--volume $home:$home")"
check "it prints the pull and the start" "$(contains "$out" '^host-userland: pulled .* in [0-9]* ms; started legion-userland as ')"

echo "case: start.sh --pull pulls in the background, and the start then waits for that pull"
fresh_log
rm -rf "$home/work/_temp/host-userland-pull"
: > "$env_file"
out=$(env -i PATH="$standins:/usr/bin:/bin" STANDIN_LOG="$log" HOME="$home" RUNNER_TEMP="$home/work/_temp" \
  GITHUB_ENV="$env_file" bash "$here/start.sh" --pull ghcr.io:443/cybermonklabs/legion/ci@sha256:0123 2>&1)
status=$?
sleep 1
check "it exits 0" "$(is "$status" 0)"
check "it runs docker pull of the image alone" \
  "$(is "$(words 1 | tr '\n' ' ')" "pull --quiet ghcr.io:443/cybermonklabs/legion/ci@sha256:0123 ")"
check "it records the pull's pid" "$(is "$(test -s "$home/work/_temp/host-userland-pull/pid" && echo pid)" pid)"
check "it writes no variable" "$(is "$(cat "$env_file")" "")"
out=$(env -i PATH="$standins:/usr/bin:/bin" STANDIN_LOG="$log" HOME="$home" RUNNER_TEMP="$home/work/_temp" \
  GITHUB_ENV="$env_file" bash "$here/start.sh" ghcr.io:443/cybermonklabs/legion/ci@sha256:0123 2>&1)
check "the start then exits 0" "$(is "$?" 0)"
check "the start says the background pull started before it" "$(contains "$out" 'a background pull started [0-9]* ms before this step')"

echo "case: start.sh refuses an image named without a digest"
fresh_log
err=$(env -i PATH="$standins:/usr/bin:/bin" STANDIN_LOG="$log" HOME="$home" GITHUB_ENV="$env_file" \
  bash "$here/start.sh" ghcr.io/cybermonklabs/legion/ci:host-leg 2>&1)
check "it exits 2" "$(is "$?" 2)"
check "it says the image names no digest" "$(contains "$err" 'names no digest')"
check "it calls no docker" "$(is "$(calls)" 0)"

echo "case: start.sh refuses an image with no user for the runner's uid"
fresh_log
cat > "$standins/docker" << 'SH'
#!/usr/bin/env bash
n=$(($(find "$STANDIN_LOG" -name '*.args' | wc -l) + 1))
printf '%s\0' "$@" > "$STANDIN_LOG/$n.args"
case $1 in
  exec) echo "id: cannot find name for user ID" >&2; exit 1 ;;
  run) echo 0123456789ab ;;
esac
exit 0
SH
err=$(env -i PATH="$standins:/usr/bin:/bin" STANDIN_LOG="$log" HOME="$home" GITHUB_ENV="$env_file" \
  bash "$here/start.sh" ghcr.io/cybermonklabs/legion/ci@sha256:0123 2>&1)
check "it exits 1" "$(is "$?" 1)"
check "it names the uid" "$(contains "$err" "has no user for uid $(id -u)")"

summary "host-userland's start.sh, run.sh and bin/bazel"
