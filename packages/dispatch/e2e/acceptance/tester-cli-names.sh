#!/usr/bin/env bash
# Tester's throwaway drive, never committed: `dispatch artifact-delete --artifact` by id and by
# slug (R6), for an issue file's version, a whole issue file and a whole project file. Runs inside
# e2e/acceptance/with-harness.sh, from packages/dispatch of the checkout under test.
set -uo pipefail
base="http://127.0.0.1:$DISPATCH_E2E_PORT"
cli_entry="$PWD/../envoy-client/bin/dispatch.ts"
w="$(mktemp -d "$TMPDIR/cli-names.XXXXXX")"
trap 'rm -rf -- "$w"' EXIT
mkdir "$w/home" "$w/state"
curl -sS -o /dev/null -c "$w/jar" "$base/auth/_dev/signin?login=alice"
printf 'Authorization: Bearer e2e-token\n' >"$w/auth"
actor='{"kind":"session","id":"ses-other"}'
cli() {
  env -i PATH="$PATH" HOME="$w/home" TMPDIR="$TMPDIR" DISPATCH_STATE_DIR="$w/state" DISPATCH_HOST=omp \
    DISPATCH_SESSION_ID=ses-other DISPATCH_URL="$base" DISPATCH_TOKEN=e2e-token "$(command -v bun)" "$cli_entry" "$@"
}
agent() {
  local -a data=()
  [[ $# -lt 3 ]] || data=(-H 'Content-Type: application/json' --data-binary "$3")
  curl -sS -X "$1" -o "$w/body" -w '%{http_code}' -H "@$w/auth" "${data[@]}" "$base$2"
}
upload() { # OWNER_PATH NAME TEXT -> "id slug"
  printf '%%PDF-1.4\n%% %s\n' "$3" >"$w/f.pdf"
  curl -sS -X POST -o "$w/body" -b "$w/jar" -H "Origin: $base" -F "name=$2" \
    -F "file=@$w/f.pdf;type=application/pdf;filename=$2" "$base$1/artifacts" >/dev/null
  jq -r '"\(.artifact.id) \(.artifact.slug)"' "$w/body"
}
code() { agent GET "$1" >"$w/status"; printf '%s %s' "$(<"$w/status")" "$(jq -r '.code // empty' "$w/body" 2>/dev/null)"; }
step() { # WHAT ARGS...
  local what="$1"; shift
  cli "$@" >"$w/out" 2>&1; local rc=$?
  printf '== %s: dispatch %s -> exit %s\n' "$what" "$*" "$rc"; sed 's/^/   /' "$w/out" | head -8
}
project="CN$(printf '%04X' $((RANDOM % 65536)))"
echo "project create: $(agent POST /api/v1/projects "$(jq -cn --arg k "$project" --argjson a "$actor" '{key: $k, name: "Cli names", default_assignee: "alice", actor: $a}')")"
echo "issue create: $(agent POST /api/v1/issues "$(jq -cn --arg p "$project" --argjson a "$actor" '{project: $p, title: "Cli names", spec: "S.\n", force: true, actor: $a}')")"
key="$(jq -r .key "$w/body")"
read -r fid fslug < <(upload "/api/v1/issues/$key" report.pdf "First.")
upload "/api/v1/issues/$key" report.pdf "Second." >/dev/null
read -r gid gslug < <(upload "/api/v1/issues/$key" other.pdf "Other.")
read -r pid pslug < <(upload "/api/v1/projects/$project" plan.pdf "Plan.")
echo "report.pdf id=$fid slug=$fslug; other.pdf id=$gid slug=$gslug; project plan.pdf id=$pid slug=$pslug"
step "version 1 by slug" artifact-delete --issue "$key" --artifact "$fslug" --version 1
echo "   GET version 1: $(code "/api/v1/artifacts/$fid/versions/1"); GET version 2: $(code "/api/v1/artifacts/$fid/versions/2")"
step "whole file by id" artifact-delete --issue "$key" --artifact "$fid"
echo "   GET the file: $(code "/api/v1/artifacts/$fid"); GET version 2: $(code "/api/v1/artifacts/$fid/versions/2")"
step "whole file by slug" artifact-delete --issue "$key" --artifact "$gslug"
echo "   GET the file: $(code "/api/v1/artifacts/$gid")"
step "project file by id" artifact-delete --project "$project" --artifact "$pid"
echo "   GET the file: $(code "/api/v1/artifacts/$pid")"
step "control: an id that names no file" artifact-delete --issue "$key" --artifact 00000000-0000-0000-0000-000000000000
step "control: a slug that names no file" artifact-delete --issue "$key" --artifact no-such-file-pdf
