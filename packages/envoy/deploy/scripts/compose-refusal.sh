# shellcheck shell=bash

compose_refusal() {
  local line
  local -a missing=()
  while IFS= read -r line; do
    if [[ "$line" =~ required\ variable\ ([A-Za-z_][A-Za-z0-9_]*)\ is\ missing\ a\ value ]] &&
      [[ " ${missing[*]} " != *" ${BASH_REMATCH[1]} "* ]]; then
      missing+=("${BASH_REMATCH[1]}")
    fi
  done <"$1"
  if ((${#missing[@]})); then
    printf 'a required variable is missing a value: %s' "${missing[*]}"
  else
    printf '%s' "docker compose config exited $2; its message is not shown, as it can quote a setting's value; run \`$3\` to read it"
  fi
}

nats_token_dir_refusal() {
  local why status=0
  why=$(python3 -c '
import json, os, stat, sys
def refuse(why):
    print(why)
    sys.exit()
service = json.load(sys.stdin)["services"]["dispatch"]
if not (service.get("environment") or {}).get("NATS_SERVICE_TOKEN_FILE"):
    sys.exit()
directory = next((v.get("source") or "" for v in service.get("volumes") or [] if v.get("target") == "/run/dispatch-nats"), "")
token = os.path.join(directory, "token")
if not os.path.isdir(directory):
    refuse("is not an existing directory")
real_directory, real_token = os.path.realpath(directory), os.path.realpath(token)
above = os.path.dirname(real_directory)
while os.stat(above).st_mode & stat.S_IXOTH and above != os.path.dirname(above):
    above = os.path.dirname(above)
if os.stat(above).st_mode & stat.S_IXOTH:
    refuse("has no directory above it closed to other users, so any user of this host could read the token")
if not os.path.isfile(token):
    refuse("holds no file token, or an empty one")
if not real_token.startswith(real_directory + os.sep):
    refuse("holds a token that resolves outside it, where Dispatch cannot follow it")
opened = os.path.dirname(real_token)
while opened.startswith(real_directory):
    if not os.stat(opened).st_mode & stat.S_IXOTH:
        refuse("is not open to every user (mode 0755)")
    opened = os.path.dirname(opened)
if not os.stat(token).st_mode & stat.S_IROTH:
    refuse("holds a token that not every user can read (mode 0644)")
with open(token, "rb") as held:
    if not held.read().strip():
        refuse("holds no file token, or an empty one")
') || status=$?
  if ((status != 0)); then
    printf '%s' "could not read the dispatch service's volumes from docker compose config (python3 exited $status)"
  elif [[ -n "$why" ]]; then
    printf '%s' "DISPATCH_NATS_TOKEN_DIR, as Compose resolves it, $why; its value is not shown, as it can be a pasted token (see packages/envoy/deploy/README.md, \"Dispatch's NATS credential\")"
  fi
}
