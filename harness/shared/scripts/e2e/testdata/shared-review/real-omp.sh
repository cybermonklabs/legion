#!/bin/sh
# The worker image's own Oh My Pi for the resume-directory stages of shared-review-kind.sh, in
# the issue pod, under a home of its own. It is no part of the review fixture.
#
#   real-omp.sh agent ARG...  the agent of a reviewer launch whose spec.Env names this file as
#                             LEGION_E2E_REAL_OMP (internal/daemon's shared_review_live_test.go);
#                             ARG... is the runtime's own argv tail, which it keeps, as sent, in
#                             argv-<role>-<generation> beside this file
#   real-omp.sh record ID     setup, not evidence: starts session ID in the working directory
#                             under --session-id, which writes the session's file as it starts
#                             (Oh My Pi writes none for a launch with no session word until the
#                             session holds a message, and nothing here sends one), has the
#                             agent's bash command run `pwd -P` there, reads get_state, ends the
#                             agent by closing its input, and prints one JSON line: workingDir,
#                             sessionId, sessionFile, exit
#   real-omp.sh run ARG...    the same Oh My Pi, run with ARG... as they are
#
# Every Oh My Pi here runs through run_omp: /opt/omp/bin/omp under HOME=<this directory>/omp-home,
# whose `legion` profile names one model at a port nothing listens on, with OMP_SESSION_STORAGE,
# OMP_SESSION_SQL_DSN_FILE and OMP_SESSION_SQL_DSN unset, so sessions are files under that home
# and the deployment's session database is never opened, and with PI_CONFIG_FILES unset, so no
# overlay of the pod outranks that profile. No command here sends a prompt, so no model is asked
# anything.
#
# The agent mode drops each `--extension <root>` pair, the image's Envoy and Legion plugins, which
# would register with a daemon this proof does not serve, and treats --resume-in-cwd as
# LEGION_E2E_REAL_OMP_MODE says: resume-in-cwd (the default) passes it on; drop-resume-in-cwd takes
# it out, the negative control; lacks-resume-in-cwd exits 2 naming it, as an Oh My Pi without the
# option refuses an option it does not know, the test double of an earlier build. Each mode execs,
# so the agent the shim started is the Oh My Pi process itself.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
home=$here/omp-home
omp=/opt/omp/bin/omp

prepare_home() {
  agent=$home/.omp/profiles/legion/agent
  mkdir -p "$agent"
  printf '%s\n' 'providers:' '  closed-port:' '    baseUrl: http://127.0.0.1:9/v1' '    auth: none' \
    '    api: openai-completions' '    models:' '      - id: resume-proof' '        name: Resume proof (a port nothing listens on)' \
    >"$agent/models.yml"
  printf '%s\n' 'modelRoles:' '  default: closed-port/resume-proof' >"$agent/config.yml"
  # The natives the image's build extracted under its own HOME, linked so that this home
  # extracts no copy of its own.
  if [ ! -e "$home/.omp/natives" ] && [ -d "$HOME/.omp/natives" ]; then
    ln -s "$HOME/.omp/natives" "$home/.omp/natives"
  fi
}

run_omp() {
  prepare_home
  exec env -u OMP_SESSION_STORAGE -u OMP_SESSION_SQL_DSN_FILE -u OMP_SESSION_SQL_DSN -u PI_CONFIG_FILES \
    HOME="$home" OMP_PROFILE=legion XDG_CACHE_HOME="$home/.cache" XDG_DATA_HOME="$home/.local/share" \
    XDG_STATE_HOME="$home/.local/state" AWS_EC2_METADATA_DISABLED=true "$omp" "$@"
}

case ${1:-} in
agent)
  shift
  mode=${LEGION_E2E_REAL_OMP_MODE:-resume-in-cwd}
  case $mode in
  resume-in-cwd | drop-resume-in-cwd | lacks-resume-in-cwd) ;;
  *)
    echo "real-omp.sh: LEGION_E2E_REAL_OMP_MODE is '$mode', not resume-in-cwd, drop-resume-in-cwd or lacks-resume-in-cwd" >&2
    exit 2
    ;;
  esac
  printf '%s\n' "$@" >"$here/argv-${LEGION_ROLE:-agent}-${LEGION_GENERATION:-0}"
  skip=
  for word do
    shift
    if [ -n "$skip" ]; then
      skip=
      continue
    fi
    case $word in
    --extension)
      skip=1
      continue
      ;;
    --resume-in-cwd)
      case $mode in
      drop-resume-in-cwd) continue ;;
      lacks-resume-in-cwd)
        echo "real-omp.sh: error: unknown option '--resume-in-cwd' (the test double of an Oh My Pi that lacks it)" >&2
        exit 2
        ;;
      esac
      ;;
    esac
    set -- "$@" "$word"
  done
  run_omp "$@"
  ;;
record)
  [ "$#" -eq 2 ] || {
    echo 'usage: real-omp.sh record SESSION-ID' >&2
    exit 2
  }
  # A start of a new session holds no session another process holds.
  unset OMP_SESSION_EXCLUSIVE
  exec python3 - "$0" "$2" <<'PY'
import json
import subprocess
import sys

wrapper, session = sys.argv[1], sys.argv[2]
omp = subprocess.Popen(["sh", wrapper, "run", "--mode", "rpc", "--model", "@default", "--session-id", session],
                       stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)


def ask(frame):
    omp.stdin.write(json.dumps(frame) + "\n")
    omp.stdin.flush()
    for line in omp.stdout:
        try:
            answer = json.loads(line)
        except ValueError:
            continue
        if answer.get("type") == "response" and answer.get("id") == frame["id"]:
            if not answer.get("success"):
                sys.exit("real-omp.sh record: Oh My Pi refused %s: %s" % (frame["type"], answer.get("error")))
            return answer.get("data") or {}
    sys.exit("real-omp.sh record: Oh My Pi ended before it answered %s" % frame["type"])


ran = ask({"type": "bash", "id": "record-bash", "command": "pwd -P"})
state = ask({"type": "get_state", "id": "record-state"})
omp.stdin.close()
for _ in omp.stdout:
    pass
status = omp.wait(timeout=120)
print(json.dumps({"workingDir": ran.get("workingDir"), "sessionId": state.get("sessionId"),
                  "sessionFile": state.get("sessionFile"), "exit": status}))
sys.exit(status)
PY
  ;;
run)
  shift
  run_omp "$@"
  ;;
*)
  echo 'usage: real-omp.sh agent ARG... | record SESSION-ID | run ARG...' >&2
  exit 2
  ;;
esac
