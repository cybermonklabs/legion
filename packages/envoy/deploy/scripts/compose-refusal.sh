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
  local setting=${1:-DISPATCH_NATS_TOKEN_DIR} environment=${2:-NATS_SERVICE_TOKEN_FILE} mount=${3:-/run/dispatch-nats}
  local guide=${4:-} conflict=${5:-} other_environment=${6:-} other_mount=${7:-}
  [[ -n "$guide" ]] || guide="Dispatch's NATS credential"
  local why status=0
  why=$(timeout -k 5 30 python3 -X utf8 -c '
import errno, json, os, stat, sys
service = json.load(sys.stdin)["services"]["dispatch"]
environment, mount, conflict, other_environment, other_mount = sys.argv[1:]
values = service.get("environment") or {}
OPEN = stat.S_IROTH | stat.S_IXOTH
GO_IS_SPACE = "\t\n\v\f\r \x85\xa0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"
class Refusal(Exception):
    pass
def refuse(why):
    raise Refusal(why)
def unlisted(error):
    if not isinstance(error, FileNotFoundError):
        refuse("cannot be listed in full by the user who runs this script")
def check():
    if not values.get(environment):
        return
    if conflict and values.get(conflict):
        refuse("conflicts with " + conflict + "; set only one host input")
    directory = next((v.get("source") or "" for v in service.get("volumes") or []
        if v.get("type") == "bind" and v.get("target") == mount), "").replace("$$", "$")
    if not directory:
        refuse("is bound nowhere: the dispatch service has no bind at " + mount)
    try:
        mode = os.stat(directory).st_mode
    except (FileNotFoundError, NotADirectoryError):
        refuse("is not an existing directory")
    except PermissionError:
        refuse("cannot be reached by the user who runs this script")
    if not stat.S_ISDIR(mode):
        refuse("is not an existing directory")
    if other_environment and values.get(other_environment):
        other = next((v.get("source") or "" for v in service.get("volumes") or []
            if v.get("type") == "bind" and v.get("target") == other_mount), "").replace("$$", "$")
        if os.path.samefile(directory, other):
            refuse("names the same directory as DISPATCH_NATS_TOKEN_DIR; each token needs its own directory")
    real_directory = os.path.realpath(directory)
    above = os.path.dirname(real_directory)
    while os.stat(above).st_mode & stat.S_IXOTH and above != os.path.dirname(above):
        above = os.path.dirname(above)
    if os.stat(above).st_mode & stat.S_IXOTH:
        refuse("has no directory above it closed to other users, so any user of this host could read the token")
    if mode & OPEN != OPEN:
        refuse("is not open to every user (mode 0755)")
    for top, directories, files in os.walk(real_directory, onerror=unlisted):
        for name in directories + files:
            path = os.path.join(top, name)
            try:
                entry = os.lstat(path).st_mode
                target = os.readlink(path) if stat.S_ISLNK(entry) else None
            except FileNotFoundError:
                continue
            except OSError:
                refuse("holds an entry the user who runs this script cannot stat or read")
            if stat.S_ISDIR(entry) and entry & OPEN != OPEN:
                refuse("holds a directory that not every user can list and enter (mode 0755)")
            if target is None:
                continue
            if os.path.isabs(target):
                refuse("holds a link with an absolute target, which in the container resolves to nothing or to something else")
            if ".." in target.split("/"):
                refuse("holds a link whose target has a .. component, which can resolve outside it")
    token = os.path.join(real_directory, "token")
    try:
        held = os.stat(token).st_mode
    except FileNotFoundError:
        refuse("holds no token, or a token link that leads to nothing")
    except NotADirectoryError:
        refuse("holds a token link that runs through a file")
    except PermissionError:
        refuse("holds a token the user who runs this script cannot reach")
    except OSError as error:
        if error.errno == errno.ELOOP:
            refuse("holds a token link that loops")
        raise
    if not stat.S_ISREG(held):
        refuse("holds a token that is not a regular file")
    if not held & stat.S_IROTH:
        refuse("holds a token that not every user can read (mode 0644)")
    with open(token, "rb") as opened:
        if not opened.read().decode("utf-8", "surrogateescape").strip(GO_IS_SPACE):
            refuse("holds an empty token")
try:
    check()
except Refusal as refusal:
    print(refusal.args[0])
except BaseException:
    print("could not be checked")
' "$environment" "$mount" "$conflict" "$other_environment" "$other_mount" 2>/dev/null) || status=$?
  if ((status == 124 || status == 137)); then
    why="could not be checked"
  elif ((status != 0)); then
    printf '%s' "could not read the dispatch service's volumes from docker compose config (python3 exited $status)"
    return
  fi
  if [[ -n "$why" ]]; then
    printf '%s' "$setting, as Compose resolves it, $why; its value is not shown, as it can be a pasted token (see packages/envoy/deploy/README.md, \"$guide\")"
  fi
}

dispatch_token_refusal() {
  local answer refusal
  answer=$(cat)
  refusal=$(nats_token_dir_refusal <<<"$answer")
  if [[ -n "$refusal" ]]; then
    printf '%s' "$refusal"
  else
    nats_token_dir_refusal ENVOY_ACCOUNT_TOKEN_DIR ENVOY_ACCOUNT_TOKEN_DIR /run/envoy-listener \
      "Dispatch's identity at the Envoy listener" ENVOY_ACCOUNT_TOKEN_FILE NATS_SERVICE_TOKEN_FILE /run/dispatch-nats <<<"$answer"
  fi
}
