# shellcheck shell=bash
# shellcheck source-path=SCRIPTDIR
# shellcheck disable=SC2154,SC2034 # the leg that sources this file sets what it reads, and reads what it sets
# The browser gate's grants control: OUTSIDE_GRANTS_SELF_COMMAND reads `agent-secrets self --json`
# through an already-authorized key-dir identity in an existing service pod. The trusted adapter
# verifies `agent-secrets identity --source` starts with `key-dir:` and prints only the self JSON.
# Nothing here enrolls, renews, requests a secret or changes a grant. outside-agent-tailnet.sh
# sources this file after outside-agent-lib.sh and supplies `work` and `tab`; the control retains
# `grants_enrollment` and `grants_probe` from the first read and requires both in the second.
#
# The adapter is whitespace-split argv with globbing disabled, not shell text. Bun parses the real
# selfResponse JSON: a pod with explicitly null operator and a live grant with explicitly null
# approver is a safe negative revoke control. A former person's pod still names that person on
# self, so it is ineligible. Missing fields never count as null.
#
# Run alone, `bash outside-agent-grants.sh` needs only OUTSIDE_GRANTS_SELF_COMMAND and Bun. It
# prints `grant <id>` (exit 0), `no grant with no approver and no operator` (exit 1), or
# `UNKNOWN: <why>` (exit 2). Only its own scratch directory is written and removed.
# full_token_get and token_setup are the independent read sweep's token helpers.

# full_token_get PATH OUT: GET PATH at Dispatch's private origin with the full member's personal
# token, which reaches curl in a header file of mode 0600 alone, never on a command line; prints the
# answer's status, 000 when none came, and leaves its body in OUT.
full_token_get() {
  local status
  status=$(curl -q -sS -g --noproxy '*' --max-time 15 -o "$2" -w '%{http_code}' -H "@$token_header" \
    "$OUTSIDE_TAILNET_DISPATCH_URL$1" 2>"$work/token.err" </dev/null)
  [ "${#status}" -eq 3 ] || status=000
  printf '%s' "$status"
}

# token_setup: writes the full member's token into token_header, mode 0600; prints why it could
# not, or nothing.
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

# grants_read LABEL [ENROLLMENT GRANT]: run the same read-only adapter each time, and validate its
# JSON with Bun. The parser classifies valid evidence with exit 0 and exactly one line in
# grants-LABEL.probe: `none`, or the safe enrollment and grant ids, tab-separated. Any other parser
# exit or output is no evidence. Returns 0 for a validated pair (the given ENROLLMENT and GRANT
# where they are given), 1 for `none`, which means no eligible control, and 2 for unavailable or
# malformed evidence. Only fixed diagnostics are printed: adapter stdout/stderr and parser errors
# may contain private metadata.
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
  # One newline-ended line and nothing after it; a line cut short or a second line is no result.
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

# grants_read_before: retain the real holder and safe probe, never a person-facing grant list.
grants_read_before() {
  grants_problem=$(grants_read before)
  grants_status=$?
  [ -z "$grants_problem" ] || return 0
  IFS="$tab" read -r grants_enrollment grants_probe <"$work/grants-before.probe"
}

# The preflight, where this file runs alone.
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
