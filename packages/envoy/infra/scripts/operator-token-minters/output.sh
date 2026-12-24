# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order

FINDINGS=() UNKNOWNS=() CREDITS=() RESIDUALS=()
declare -A RECORDED=()
first_line() { sed -n '1{s/[[:cntrl:]]/ /g;p;}' "$1"; }
last_line() { tail -n 1 "$1" | sed 's/[[:cntrl:]]/ /g'; }
finding() {
  local principal="${1//[$'\t\r\n']/ }" right="${2//[$'\t\r\n']/ }" key
  local role="${3//[$'\t\r\n']/ }" resource="${4//[$'\t\r\n']/ }" permissions="${5//[$'\t\r\n']/ }" granted="${6//[$'\t\r\n']/ }"
  key="F$principal"$'\t'"$right"
  [ -z "${RECORDED[$key]:-}" ] || return 0
  RECORDED[$key]=1
  FINDINGS+=("$principal"$'\t'"$right"$'\t'"$role"$'\t'"$resource"$'\t'"$permissions"$'\t'"$granted")
  echo "FINDING $principal: $right"
}
unknown() {
  local step="${1//[$'\t\r\n']/ }" reason="${2//[$'\t\r\n']/ }" key
  key="U$step"$'\t'"$reason"
  [ -z "${RECORDED[$key]:-}" ] || return 0
  RECORDED[$key]=1
  UNKNOWNS+=("$step"$'\t'"$reason")
  echo "UNKNOWN $step: $reason"
}
pass() { echo "PASS $1: $2"; }
write_report() {
  [ -n "$REPORT" ] || return 0
  printf '%s\n' ${FINDINGS[@]+"${FINDINGS[@]}"} >"$WORK/findings"
  printf '%s\n' ${CREDITS[@]+"${CREDITS[@]}"} >"$WORK/credits"
  printf '%s\n' ${RESIDUALS[@]+"${RESIDUALS[@]}"} >"$WORK/residuals"
  printf '%s\n' ${UNKNOWNS[@]+"${UNKNOWNS[@]}"} >"$WORK/unknown"
  jq -n --arg run_at "$RUN_AT" --rawfile findings "$WORK/findings" --rawfile credits "$WORK/credits" \
    --rawfile residuals "$WORK/residuals" --rawfile unknown "$WORK/unknown" --argjson allowances "$(allowances_json)" '{
    run_at: $run_at,
    findings: [$findings | split("\n")[] | select(length > 0) | split("\t")
      | {principal: .[0], right: .[1], role: .[2], resource: .[3],
         permissions: ((.[4] // "") | split("\u001f") | map(select(length > 0))), granted_at: (.[5] // "")}],
    credited: [$credits | split("\n")[] | select(length > 0) | split("\t")
      | {principal: .[0], right: .[1], resource: .[2], granted_at: .[3], policy: .[4], declared: .[5], live: .[6]}],
    residuals: [$residuals | split("\n")[] | select(length > 0) | split("\t")
      | {principal: .[0], right: .[1], resource: .[2], granted_at: .[3], residual: .[4], tracked_by: .[5]}],
    unknown: [$unknown | split("\n")[] | select(length > 0) | split("\t") | {step: .[0], reason: .[1]}],
    allowances: $allowances}' >"$WORK/report.json"
  cp "$WORK/report.json" "$REPORT" 2>/dev/null || { echo "operator-token-minters: --report cannot be written" >&2; return 1; }
}
crash_report() {
  unknown run "the run stopped before its end (exit $1), so every step after the last it printed is unread"
  write_report
  echo "operator-token-minters: stopped before its end, ${#UNKNOWNS[@]} unknown: exit 2"
}
mark() { MARK_F="${#FINDINGS[@]}" MARK_U="${#UNKNOWNS[@]}" MARK_C="${#CREDITS[@]}" MARK_A="${#RESIDUALS[@]}"; }
unchanged() { [ "${#FINDINGS[@]}" -eq "$MARK_F" ] && [ "${#UNKNOWNS[@]}" -eq "$MARK_U" ]; }
have() { command -v "$1" >/dev/null; }
sort_keys() {
  local -n sort_keys_of="$1"
  local sort_keys_file="$WORK/sorted-keys.$BASHPID" sort_keys_lines
  case "${#sort_keys_of[@]}" in
    0) SORTED_KEYS="" ;;
    1) SORTED_KEYS="${!sort_keys_of[*]}" ;;
    *)
      printf -v SORTED_KEYS '%s\n' "${!sort_keys_of[@]}"
      sort <<<"${SORTED_KEYS%$'\n'}" >"$sort_keys_file"
      mapfile -t sort_keys_lines <"$sort_keys_file"
      printf -v SORTED_KEYS '%s\n' "${sort_keys_lines[@]}"
      SORTED_KEYS="${SORTED_KEYS%"${SORTED_KEYS##*[!$'\n']}"}"
      ;;
  esac
}
renders_jq() {
  local err="$1"
  shift
  if [ "${#RBAC_RENDERS[@]}" -eq 1 ]; then jq "$@" <"${RBAC_RENDERS[0]}" 2>"$err"; else cat -- "${RBAC_RENDERS[@]}" | jq "$@" 2>"$err"; fi
}
US=$'\x1f'
JQ_REC="$(<"$LIB/rec.jq")"
tab_read() {
  local - IFS=$'\t' tab_line="${1%%$'\n'*}" tab_i
  set -f
  # shellcheck disable=SC2206 # split at tabs on purpose, globbing off
  TAB_FIELDS=($tab_line)
  [ -n "${2:-}" ] && ((${#TAB_FIELDS[@]} > $2)) || return 0
  for ((tab_i = 1; tab_i < $2; tab_i++)); do
    tab_line="${tab_line#"${tab_line%%[!$'\t']*}"}"
    tab_line="${tab_line#"${TAB_FIELDS[tab_i - 1]}"}"
  done
  tab_line="${tab_line#"${tab_line%%[!$'\t']*}"}"
  TAB_FIELDS=("${TAB_FIELDS[@]:0:$2-1}" "${tab_line%"${tab_line##*[!$'\t']}"}")
}
