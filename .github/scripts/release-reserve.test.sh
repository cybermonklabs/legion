#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-reserve.XXXXXXXX")
source=1111111111111111111111111111111111111111
later=2222222222222222222222222222222222222222
mode=${1:?case}
mkdir -p "$work/.github/scripts" "$work/bin"
ln -s "$scripts/release-current-source.sh" "$work/.github/scripts/"
yq -e -r '.jobs.reserve_releases.steps[] | select(.id == "reserve") | .run' \
  "$scripts/../workflows/dispatch-grant-backfill.yaml" > "$work/reserve.sh"
cat > "$work/.github/scripts/release-worker-tip.sh" <<'SH'
#!/usr/bin/env bash
set -eu
printf '%s\n' "$WORKER_PROOF"
SH
cat > "$work/.github/scripts/release-create.sh" <<'SH'
#!/usr/bin/env bash
set -eu
[[ $# == 4 && $1 == --reserve && $3 == --object-file ]]
printf '%s\t%s\n' "$2" "$GITHUB_SHA" >> "$EFFECTS"
printf '%s\n' "$GITHUB_SHA" > "$4"
echo state=reserved
SH
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
set -eu
case "$*" in
  'api repos/example/release/releases/tags/legion-v1.2.3 --jq '*) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
  'api repos/example/release') echo '{"full_name":"example/release","permissions":{"push":true}}' ;;
  'api --paginate --slurp repos/example/release/releases?per_page=100')
    if [[ $DRAFT == true ]]; then
      echo '[[{"id":441,"tag_name":"legion-v1.2.3","draft":true,"prerelease":false}]]'
    else
      echo '[[]]'
    fi ;;
  *) exit 92 ;;
esac
SH
chmod +x "$work/bin/gh" "$work/.github/scripts/"release-{create,worker-tip}.sh
plan=$(jq -cn '
  def reserve($family): {tag:($family+"-v1.2.3"),version:"1.2.3",previous:"1.2.2",skip:"false",superseded:"false",notes:"false",resolved_version:"1.2.3"};
  {legion_targets:["linux/amd64"],legion:reserve("legion"),legion_envoy:reserve("legion-envoy"),envoy_infra:reserve("envoy-infra"),
   pi_envoy:reserve("pi-envoy"),pi_legion:reserve("pi-legion"),pi_dispatch:reserve("pi-dispatch"),claude_envoy:reserve("claude-envoy"),
   codex_envoy:reserve("codex-envoy"),pi_cipher:reserve("pi-cipher"),claude_code_cipher:reserve("claude-code-cipher"),codex_cipher:reserve("codex-cipher"),claude_code_dispatch:reserve("claude-code-dispatch"),codex_dispatch:reserve("codex-dispatch")}')
reserve() {
  local input=$1 selected=$2 proof=$3 draft=$4
  : > "$work/output"; : > "$work/summary"; : > "$work/effects"
  env PATH="$work/bin:$PATH" TMPDIR="$work" GITHUB_WORKSPACE="$work" GITHUB_SHA="$selected" GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main \
    GITHUB_REPOSITORY=example/release GITHUB_OUTPUT="$work/output" GITHUB_STEP_SUMMARY="$work/summary" EFFECTS="$work/effects" \
    PLAN="$input" PLAN_ATTEMPT=1 GITHUB_RUN_ATTEMPT=1 CHECKED_TIP="$later" WORKER_RELEASE_KEY="$source" WORKER_PROOF="$proof" DRAFT="$draft" \
    bash -e -o pipefail "$work/reserve.sh"
}
assert_state() { grep -Fxq "${1}_state=$2" "$work/output"; }
assert_reserve() { grep -Fxq "$1"$'\t'"$2" "$work/effects"; }
assert_no_reserve() { if grep -q "^$1"$'\t' "$work/effects"; then exit 1; fi; }

case $mode in
  npm)
    for family in pi_dispatch pi_envoy codex_envoy pi_cipher claude_code_cipher codex_cipher claude_code_dispatch codex_dispatch; do
      failed=$(jq -c --arg family "$family" '.[$family] |= (.planning_error="npm-version" | .skip="true" | .notes="false" | .tag="" | .version="" | .resolved_version="")' <<< "$plan")
      reserve "$failed" "$source" true false
      assert_state "$family" failed
      assert_no_reserve "${family//_/-}-v1.2.3"
      assert_reserve legion-v1.2.3 "$source"
      assert_reserve pi-legion-v1.2.3 "$source"
      assert_reserve claude-envoy-v1.2.3 "$source"
      grep -Fq "Could not read the npm version for \`$family\`" "$work/summary"
      case $family in pi_dispatch|pi_envoy) embed=false ;; *) embed=true ;; esac
      sed -n 's/^plan=//p' "$work/output" | jq -e --argjson embed "$embed" '.legion_embed_ready==$embed and .worker_eligible' >/dev/null
    done
    if reserve "$(jq -c '.pi_envoy.version="bad"' <<< "$plan")" "$source" true false; then exit 1; fi
    [[ ! -s $work/effects ]] ;;
  draft)
    reserve "$plan" "$source" true true
    assert_state legion failed
    assert_no_reserve legion-v1.2.3
    assert_reserve pi-legion-v1.2.3 "$source"
    grep -Fq 'Release ID `441` for `legion-v1.2.3` is still a draft.' "$work/summary"
    reserve "$plan" "$source" true false
    assert_state legion reserved
    assert_reserve legion-v1.2.3 "$source" ;;
  equivalent)
    reserve "$plan" "$source" true false
    assert_state legion reserved
    assert_reserve legion-v1.2.3 "$source"
    covered=$(jq -c '.legion |= (.skip="true" | .superseded="true" | .tag="" | .version="")' <<< "$plan")
    reserve "$covered" "$source" false false
    assert_state legion superseded
    assert_no_reserve legion-v1.2.3 ;;
  supersession)
    reserve "$plan" "$source" false false
    assert_state legion deferred
    assert_no_reserve legion-v1.2.3
    assert_reserve pi-dispatch-v1.2.3 "$source"
    grep -Fq 'release run for the current tip of main' "$work/summary"
    reserve "$plan" "$later" true false
    assert_state legion reserved
    assert_reserve legion-v1.2.3 "$later" ;;
  *) exit 2 ;;
esac
printf 'PASS reserve %s\n' "$mode"
