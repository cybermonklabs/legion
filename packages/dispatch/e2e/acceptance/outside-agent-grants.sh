# shellcheck shell=bash
# shellcheck source-path=SCRIPTDIR
# shellcheck disable=SC2154,SC2034 # the leg that sources this file sets what it reads, and reads what it sets

full_token_get() {
  local status
  status=$(curl -q -sS -g --noproxy '*' --max-time 15 -o "$2" -w '%{http_code}' -H "@$token_header" \
    "$OUTSIDE_TAILNET_DISPATCH_URL$1" 2>"$work/token.err" </dev/null)
  [ "${#status}" -eq 3 ] || status=000
  printf '%s' "$status"
}

token_setup() {
  local problem
  problem=$(lacking OUTSIDE_SWEEP_FULL_TOKEN_FILE OUTSIDE_TAILNET_DISPATCH_URL)
  [ -n "$problem" ] || [ -r "$OUTSIDE_SWEEP_FULL_TOKEN_FILE" ] ||
    problem="OUTSIDE_SWEEP_FULL_TOKEN_FILE names $OUTSIDE_SWEEP_FULL_TOKEN_FILE, which cannot be read"
  [ -n "$problem" ] || [ -n "$work" ] || problem='mktemp -d made no scratch directory'
  if [ -z "$problem" ]; then
    (umask 077 && printf 'Authorization: Bearer %s\n' "$(tr -d '\r\n' <"$OUTSIDE_SWEEP_FULL_TOKEN_FILE")" >"$token_header") ||
      problem='the token header file could not be written'
  fi
  printf '%s' "$problem"
}

grants_read() {
  local label=$1 status parsed='' extra='' enrollment grant
  if [ -z "${OUTSIDE_GRANTS_SELF_COMMAND:-}" ]; then
    printf '%s' 'OUTSIDE_GRANTS_SELF_COMMAND is unset'
    return 2
  fi
  if ! command -v bun >/dev/null 2>&1; then
    printf '%s' 'bun not on PATH; holder metadata cannot be parsed'
    return 2
  fi
  (
    set -f
    # shellcheck disable=SC2086 # command inputs are whitespace-split argv, never shell text
    set -- $OUTSIDE_GRANTS_SELF_COMMAND
    [ "$#" -gt 0 ] || exit 2
    "$@" </dev/null
  ) >"$work/grants-$label.json" 2>"$work/grants-$label.err"
  status=$?
  if [ "$status" -ne 0 ]; then
    printf 'the holder self command exited %s %s the run (output is not quoted)' "$status" "$label"
    return 2
  fi
  # shellcheck disable=SC2016 # Bun, not the shell, expands the JavaScript template literal
  bun -e '
    const [file, enrollment, probe] = process.argv.slice(1);
    const object = (v) => v !== null && typeof v === "object" && !Array.isArray(v);
    const id = (v) => typeof v === "string" && v.length > 0 && !/[\s\x00-\x1f\x7f]/.test(v);
    const named = (v) => v === null || (typeof v === "string" && v.trim().length > 0);
    const stamp = (v) => {
      if (typeof v !== "string") return NaN;
      const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(?:Z|[+-](\d{2}):(\d{2}))$/.exec(v);
      if (!m || +m[2] < 1 || +m[2] > 12 || +m[3] < 1 ||
          +m[3] > new Date(Date.UTC(+m[1], +m[2], 0)).getUTCDate() ||
          +m[4] > 23 || +m[5] > 59 || +m[6] > 59 || +(m[7] ?? 0) > 23 ||
          +(m[8] ?? 0) > 59) return NaN;
      return Date.parse(v);
    };
    try {
      const self = JSON.parse(await Bun.file(file).text());
      if (!object(self) || !id(self.enrollment_id) || typeof self.kind !== "string" ||
          !named(self.operator) || !Array.isArray(self.grants)) process.exit(2);
      const now = Date.now();
      for (const grant of self.grants) {
        if (!object(grant) || !id(grant.grant_id) || !named(grant.approver) ||
            !(grant.expires_at === null || Number.isFinite(stamp(grant.expires_at)))) process.exit(2);
      }
      const safe = self.kind === "pod" && self.operator === null &&
        (!enrollment || self.enrollment_id === enrollment) &&
        self.grants.find((grant) =>
          (!probe || grant.grant_id === probe) && grant.approver === null &&
          (grant.expires_at === null || stamp(grant.expires_at) > now));
      console.log(safe ? `${self.enrollment_id}\t${safe.grant_id}` : "none");
    } catch {
      process.exit(2);
    }
  ' "$work/grants-$label.json" "${2:-}" "${3:-}" \
    >"$work/grants-$label.probe" 2>"$work/grants-$label.parse.err"
  status=$?
  if [ "$status" -eq 2 ]; then
    printf 'the holder self response is empty, malformed or missing required fields %s the run' "$label"
    return 2
  fi
  if [ "$status" -ne 0 ]; then
    printf 'the holder self parser exited %s %s the run (output is not quoted)' "$status" "$label"
    return 2
  fi
  if ! { IFS= read -r parsed && ! IFS= read -r extra && [ -z "$extra" ]; } <"$work/grants-$label.probe"; then
    parsed=''
  fi
  if [ "$parsed" = none ]; then
    printf 'no safe grant of the same service holder %s the run' "$label"
    return 1
  fi
  enrollment=${parsed%%"$tab"*}
  grant=${parsed#*"$tab"}
  case $enrollment in '' | "$parsed" | *[[:space:][:cntrl:]]*) enrollment='' ;; esac
  case $grant in *[[:space:][:cntrl:]]*) grant='' ;; esac
  if [ -z "$enrollment" ] || [ -z "$grant" ] || { [ -n "${2:-}" ] && [ "$enrollment$tab$grant" != "$2$tab${3:-}" ]; }; then
    printf 'the holder self parser printed no valid result %s the run' "$label"
    return 2
  fi
}

grants_read_before() {
  grants_problem=$(grants_read before)
  grants_status=$?
  [ -z "$grants_problem" ] || return 0
  IFS="$tab" read -r grants_enrollment grants_probe <"$work/grants-before.probe"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  case $0 in */*) here=${0%/*} ;; *) here=. ;; esac
  # shellcheck source=outside-agent-lib.sh
  . "$here/outside-agent-lib.sh"
  tab=$(printf '\t')
  grants_enrollment=''
  work=$(mktemp -d) || {
    echo 'UNKNOWN: mktemp -d made no scratch directory'
    exit 2
  }
  trap 'rm -rf "$work"' EXIT
  grants_probe=''
  grants_problem=''
  grants_read_before
  if [ "$grants_status" -eq 1 ]; then
    echo 'no grant with no approver and no operator'
    exit 1
  fi
  if [ -n "$grants_problem" ]; then
    printf 'UNKNOWN: %s\n' "$(cell "$grants_problem")"
    exit 2
  fi
  printf 'grant %s\n' "$grants_probe"
fi
