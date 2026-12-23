#!/usr/bin/env bash


set -euo pipefail
shopt -s inherit_errexit

settings=(fsync=off full_page_writes=off synchronous_commit=off max_connections=1255 max_prepared_transactions=10 pg_textsearch.compress_segments=off)
shm_size=1073741824

usage() {
  echo "::error::postgres-service-settings.sh takes --command, or two arguments, the service's" \
    "container id and its service id: .github/scripts/postgres-service-settings.sh <container id>" \
    "<service id>, with the repository and commit of the workflow file that defines the job in" \
    "WORKFLOW_REPOSITORY and WORKFLOW_SHA, or neither. It was given: $*"
  exit 1
}

revision_variable() {
  if [ -z "${!1+set}" ]; then
    echo "::error::$label: $1 is unset while $3 is set: the read-back step's env: must set $1 to" \
      "\${{ $2 }} beside $3"
    exit 1
  fi
  if [ -z "${!1}" ]; then
    echo "::error::$label: $1 is empty: the \${{ $2 }} the read-back step's env: sets it to evaluated empty"
    exit 1
  fi
}

refuse() {
  echo "::error::$label: $1 is '$2', not $3"
  exit 1
}

list_from() {
  local -a words parsed=()
  local index
  [[ $1 != *$'\n'* ]] || return 1
  read -ra words <<<"$1"
  [ "${#words[@]}" -ge 3 ] && [ "$((${#words[@]} % 2))" -eq 1 ] && [ "${words[0]}" = postgres ] || return 1
  for ((index = 1; index < ${#words[@]}; index += 2)); do
    [ "${words[index]}" = -c ] && [[ ${words[index + 1]} =~ ^[A-Za-z_][A-Za-z0-9_.]*=.+$ ]] || return 1
    parsed+=("${words[index + 1]}")
  done
  settings=("${parsed[@]}")
}

if [ "${1:-}" = --command ]; then
  [ "$#" -eq 1 ] || usage "$@"
  line=postgres
  for setting in "${settings[@]}"; do
    line+=" -c $setting"
  done
  echo "$line"
  exit 0
fi

[ "$#" -eq 2 ] || usage "$@"
id=$1
label=$2
[ -n "$label" ] || usage "$@"
if [ -z "$id" ]; then
  echo "::error::$label: the container id is empty, which is what the runner gives a step for" \
    "a service id the job does not declare"
  exit 1
fi

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
self=.github/scripts/postgres-service-settings.sh
if [ -z "${WORKFLOW_REPOSITORY+set}" ] && [ -z "${WORKFLOW_SHA+set}" ]; then
  if head=$(git -C "$here" rev-parse HEAD 2>/dev/null); then
    origin="the checked-out commit $head"
  else
    origin="this copy of the script, as git reads no checked-out commit at $here"
  fi
  echo "$label: no workflow revision given, so the settings list of $origin"
else
  revision_variable WORKFLOW_REPOSITORY job.workflow_repository WORKFLOW_SHA
  revision_variable WORKFLOW_SHA job.workflow_sha WORKFLOW_REPOSITORY
  repository=$WORKFLOW_REPOSITORY
  sha=$WORKFLOW_SHA
  [[ $repository =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
    refuse WORKFLOW_REPOSITORY "$repository" "<owner>/<repository>"
  owner=${repository%/*}
  name=${repository#*/}
  [[ $owner != . && $owner != .. && $name != . && $name != .. ]] ||
    refuse WORKFLOW_REPOSITORY "$repository" "<owner>/<repository>: a \`.\` or \`..\` segment names no repository, and the value is put into the fetch URL"
  [[ $sha =~ ^[0-9a-f]{40}$ ]] ||
    refuse WORKFLOW_SHA "$sha" "a commit's sha, 40 lowercase hex digits"
  at=$repository@$sha
  if ! head=$(git -C "$here" rev-parse HEAD); then
    echo "::error::$label: git could not read the checked-out commit at $here, which the" \
      "workflow revision $at is compared with"
    exit 1
  fi
  if [ "$sha" = "$head" ]; then
    relation="which is the checked-out commit"
  else
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    from=$here
    if ! GIT_NO_LAZY_FETCH=1 git -C "$here" cat-file -e "$sha^{commit}" 2>/dev/null; then
      url=${GITHUB_SERVER_URL:-https://github.com}/$repository
      from=$scratch
      if ! (git init -q "$scratch" && git -C "$scratch" remote add origin "$url" &&
        git -C "$scratch" config maintenance.auto false &&
        git -C "$scratch" fetch --quiet --depth=1 --no-tags --filter=blob:none origin "$sha"); then
        echo "::error::$label: git could not fetch the workflow revision $at from $url into a" \
          "scratch repository of its own"
        exit 1
      fi
    fi
    copy=$scratch/copy
    if ! git -C "$from" show "$sha:$self" >"$copy"; then
      echo "::error::$label: git could not read $self at the workflow revision $at"
      exit 1
    fi
    status=0
    line=$(bash "$copy" --command </dev/null) || status=$?
    if [ "$status" -ne 0 ]; then
      echo "::error::$label: $self --command at the workflow revision $at exited $status, so it" \
        "gives no settings list"
      exit 1
    fi
    if ! list_from "$line"; then
      shown=${line//$'\r'/\\r}
      shown=${shown//$'\n'/\\n}
      echo "::error::$label: $self --command at the workflow revision $at printed '$shown', not" \
        "postgres and one or more -c <name>=<value>"
      exit 1
    fi
    relation="beside the checked-out commit $head"
  fi
  echo "$label: the settings list of $at, the workflow revision that defined the service," \
    "$relation"
fi

shows=()
for want in "${settings[@]}"; do
  shows+=(-c "show ${want%%=*}")
done
shows+=(-c "show shared_memory_size")
if ! values=$(docker exec "$id" psql -U postgres -XAt -v ON_ERROR_STOP=1 "${shows[@]}"); then
  echo "::error::$label: docker exec into $id could not read the server's settings"
  exit 1
fi
mapfile -t read_values <<<"$values"
if [ "${#read_values[@]}" -ne $((${#settings[@]} + 1)) ]; then
  echo "::error::$label: the server in $id answered ${#read_values[@]} lines for" \
    "$((${#settings[@]} + 1)) settings: $values"
  exit 1
fi
if ! shm=$(docker inspect --format '{{.HostConfig.ShmSize}}' "$id"); then
  echo "::error::$label: docker inspect could not read the shared memory size of $id"
  exit 1
fi
if [ -n "${DATA_TMPFS:-}" ] && ! tmpfs=$(docker inspect --format '{{json .HostConfig.Tmpfs}}' "$id"); then
  echo "::error::$label: docker inspect could not read the tmpfs mounts of $id"
  exit 1
fi

failed=0
read_back=
for index in "${!settings[@]}"; do
  want=${settings[$index]}
  setting=${want%%=*}
  value=${read_values[$index]}
  read_back+=" $setting=$value"
  if [ "$value" != "${want#*=}" ]; then
    echo "::error::the Postgres service $label reports $setting=$value, not ${want#*=}"
    failed=1
  fi
done
read_back+=" shm_size=$shm"
if [ "$shm" != "$shm_size" ]; then
  echo "::error::the Postgres service $label has a /dev/shm of $shm bytes, not $shm_size (--shm-size=1g)"
  failed=1
fi
if [ -n "${DATA_TMPFS:-}" ]; then
  if [[ $tmpfs == *"\"$DATA_TMPFS\":"* ]]; then
    read_back+=" data_tmpfs=$DATA_TMPFS"
  else
    echo "::error::the Postgres service $label has no tmpfs at $DATA_TMPFS (--tmpfs $DATA_TMPFS); docker reports $tmpfs"
    failed=1
  fi
fi
echo "$label: $id:$read_back (shared_memory_size=${read_values[${#settings[@]}]})"
exit "$failed"
