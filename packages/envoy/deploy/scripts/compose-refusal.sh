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
