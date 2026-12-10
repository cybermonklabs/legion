#!/usr/bin/env bash
# Today's native x64/arm jj step still runs mise. Exercise its whole shell against an
# independent HTTP peer and a stand-in mise, uncached and cached, with and without a recorder.
# This does not assert the later direct-download/no-API jj cut: its post-cut recapture is separate.
set -euo pipefail
shopt -s inherit_errexit
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../.." && pwd)
work=$(mktemp -d)
peer_pid=''
cleanup() {
  [ -z "$peer_pid" ] || kill "$peer_pid" 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$root/.github/scripts/test-lib.sh"
real_node=$(node -p process.execPath)
python3 - "$here/action.yml" > "$work/step.sh" <<'PY'
import shlex
import sys
import yaml
step = next(step for step in yaml.safe_load(open(sys.argv[1]))['runs']['steps']
            if step.get('name') == "Install the worker image's jj")
for name, value in (step.get('env') or {}).items():
    value = str(value).replace('${{ github.token }}', 'install-jj-fixture-token')
    if '${{' in value:
        sys.exit('the jj step contains an unsupported test expression')
    print(f'export {name}={shlex.quote(value)}')
print(step['run'])
PY
mkdir -p "$work/actions/install-jj" "$work/scripts" "$work/bin" "$work/packages/daemon/docker"
printf 'ARG JJ_TOOL=github:example/jj@1.0.0\n' > "$work/packages/daemon/docker/worker.Dockerfile"
cat > "$work/scripts/ci-tools.sh" <<'SH'
ci_tools_source_name() { echo "$1-$2"; }
ci_tools_verify() { [ -x "$2" ]; }
ci_tools_fetch_fallback() { echo 'the fixture unexpectedly read the fallback' >&2; return 1; }
SH
printf '%s\n' '#!/bin/sh' 'echo "jj 1.0.0-stand-in"' > "$work/jj"
printf '%s\n' '#!/bin/sh' 'echo "$TEST_MACHINE"' > "$work/bin/uname"
chmod 0755 "$work/jj" "$work/bin/uname"
cat > "$work/mise.cjs" <<'JS'
const fs=require('node:fs'),http=require('node:http');
const env=process.env,command=process.argv[2],replacement=env.MISE_URL_REPLACEMENTS;
fs.appendFileSync(env.MISE_SEEN,JSON.stringify({command,replacement:replacement??null,
  forward:env.API_RECORD_FORWARD_URL??null,tokenPresent:Boolean(env.MISE_GITHUB_TOKEN)})+'\n');
async function send(path){
  const mapped=replacement?JSON.parse(replacement)['https://api.github.com']:null;
  const base=new URL(mapped||'http://'+env.API_RECORD_TEST_UPSTREAM);
  await new Promise((resolve,reject)=>{
    const req=http.request({host:base.hostname,port:base.port,path,
      headers:{Host:mapped?base.host:'api.github.com',Authorization:'Bearer '+env.MISE_GITHUB_TOKEN}},res=>{
        res.resume();res.on('end',()=>res.statusCode===200?resolve():reject(new Error('unexpected status')));});
    req.on('error',reject);req.end();});
}
(async()=>{
  if(command==='install'&&!fs.existsSync(env.MISE_CACHE_MARKER)){
    await send('/repos/example/jj/releases/tags/v1');
    await send('/repos/example/jj/attestations/sha256:abc');
    fs.writeFileSync(env.MISE_CACHE_MARKER,'installed');
  }
  if(command==='x')console.log(env.STAND_IN_JJ);
})().catch(error=>{console.error(error.message);process.exitCode=1;});
JS
: > "$work/peer.jsonl"
python3 - "$work" <<'PY' &
import http.server
import json
import os
import sys
work=sys.argv[1]
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        with open(work+'/peer.jsonl','a') as output:
            output.write(json.dumps({'method':self.command,'path':self.path,
                                     'host':self.headers.get('Host'),
                                     'authorized':self.headers.get('Authorization')==' '.join(('Bearer','install-jj-fixture-token'))})+'\n')
        self.send_response(200)
        self.send_header('Content-Length','0')
        self.end_headers()
    def log_message(self,*args):
        pass
server=http.server.HTTPServer(('127.0.0.1',0),Handler)
with open(work+'/peer.port','w') as output:
    output.write(str(server.server_address[1]))
server.serve_forever()
PY
peer_pid=$!
waited=0
while [ ! -s "$work/peer.port" ]; do
  sleep 0.05
  waited=$((waited + 1))
  [ "$waited" -lt 200 ] || exit 1
done
upstream="127.0.0.1:$(<"$work/peer.port")"
fixed=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print("127.0.0.1:"+str(s.getsockname()[1]));s.close()')
for machine in x86_64 aarch64; do
  for route in command-local fixed absent; do
    echo "case: today's $machine mise route $route, uncached then cached"
    case_dir="$work/$machine-$route"
    mkdir -p "$case_dir/home/.local/bin" "$case_dir/runtime"
    printf '#!%s\nrequire(%s);\n' "$real_node" "\"$work/mise.cjs\"" > "$case_dir/home/.local/bin/mise"
    chmod 0755 "$case_dir/home/.local/bin/mise"
    record_env=(env -u API_ALLOCATION -u NODE_OPTIONS -u API_RECORD_FORWARD_LISTEN
      RUNNER_TEMP="$case_dir/runtime" API_RECORD_TEST=1 API_RECORD_TEST_CHANNEL_PID=''
      API_RECORD_TEST_UPSTREAM="$upstream" INPUT_MATRIX='{}' GITHUB_REPOSITORY=example/project
      GITHUB_REPOSITORY_ID=42 GITHUB_RUN_ID=123 GITHUB_RUN_ATTEMPT=1 GITHUB_JOB=test
      GITHUB_WORKFLOW_REF=example/project/.github/workflows/test.yaml@main
      API_RECORD_JOB_WORKFLOW=.github/workflows/test.yaml GITHUB_EVENT_NAME=pull_request
      INPUT_GITHUB-TOKEN=install-jj-fixture-token)
    if [ "$route" != absent ]; then
      "${record_env[@]}" "$real_node" "$root/.github/actions/api-record/main.cjs" > "$case_dir/open" 2>&1
    fi
    extra=()
    [ "$route" != fixed ] || extra=(API_RECORD_FORWARD_LISTEN="$fixed")
    : > "$case_dir/seen"
    before=$(wc -l < "$work/peer.jsonl" 2>/dev/null || echo 0)
    for cache in uncached cached; do
      set +e
      out=$(cd "$work" && "${record_env[@]}" "${extra[@]}" HOME="$case_dir/home" TEST_MACHINE="$machine" \
        PATH="$work/bin:$PATH" GITHUB_ACTION_PATH="$work/actions/install-jj" \
        MISE_SEEN="$case_dir/seen" MISE_CACHE_MARKER="$case_dir/cache" STAND_IN_JJ="$work/jj" \
        bash --noprofile --norc -eo pipefail "$work/step.sh" 2>&1)
      status=$?
      set -e
      check "$cache install succeeds" "$(is "$status" 0)"
      now=$(wc -l < "$work/peer.jsonl")
      check "$cache sends exactly the uncached pair, and cached sends nothing more" "$(is "$((now - before))" 2)"
    done
    check "today's mise still receives its intended job credential" \
      "$(is "$(jq -s 'all(.tokenPresent)' "$case_dir/seen")" true)"
    if [ "$route" = absent ]; then
      check "without a recorder, each child uses its normal API URL" \
        "$(is "$(jq -s 'all(.replacement == null and .forward == null)' "$case_dir/seen")" true)"
    else
      check "only the two API requests are recorded, with their responses" \
        "$(is "$(jq -s '[.[] | select(.kind == "request_start" or .kind == "response")] | length' "$case_dir/runtime/api-record/journal.jsonl")" 4)"
      check "the journal attributes the credential without storing it" \
        "$(is "$(jq -s '[.[] | select(.kind == "request_start")] | all(.budget_owner_kind == "actions_repository" and .budget_owner_id == "42")' "$case_dir/runtime/api-record/journal.jsonl")" true)"
      check "the stored records contain no credential" \
        "$(is "$(contains "$(<"$case_dir/runtime/api-record/journal.jsonl")" 'install-jj-fixture-token')" false)"
      check "each replacement equals the URL passed to that child" \
        "$(is "$(jq -s 'all(. as $call | (.replacement | fromjson | .["https://api.github.com"]) == $call.forward)' "$case_dir/seen")" true)"
      if [ "$route" = fixed ]; then
        check "every command uses the job's one fixed address" \
          "$(is "$(jq -rs --arg fixed "http://$fixed" 'all(.forward == $fixed)' "$case_dir/seen")" true)"
      fi
    fi
  done
done
check "the independent peer sees only the two known authenticated GET routes" \
  "$(is "$(jq -s 'length == 12 and all(.method == "GET" and .host == "api.github.com" and .authorized and (.path == "/repos/example/jj/releases/tags/v1" or .path == "/repos/example/jj/attestations/sha256:abc"))' "$work/peer.jsonl")" true)"
for machine in x86_64 aarch64; do
  for allocation in '' 100; do
    echo "case: $machine with API_ALLOCATION set to '$allocation' refuses mise without ready"
    case_dir=$(mktemp -d "$work/allocated.XXXXXX")
    mkdir -p "$case_dir/home/.local/bin" "$case_dir/runtime"
    printf '#!%s\nrequire(%s);\n' "$real_node" "\"$work/mise.cjs\"" > "$case_dir/home/.local/bin/mise"
    chmod 0755 "$case_dir/home/.local/bin/mise"
    : > "$case_dir/seen"
    before=$(wc -l < "$work/peer.jsonl")
    set +e
    out=$(cd "$work" && "${record_env[@]}" RUNNER_TEMP="$case_dir/runtime" API_ALLOCATION="$allocation" \
      HOME="$case_dir/home" TEST_MACHINE="$machine" PATH="$work/bin:$PATH" \
      GITHUB_ACTION_PATH="$work/actions/install-jj" MISE_SEEN="$case_dir/seen" \
      MISE_CACHE_MARKER="$case_dir/cache" STAND_IN_JJ="$work/jj" \
      bash --noprofile --norc -eo pipefail "$work/step.sh" 2>&1)
    status=$?
    set -e
    check "the allocated install refuses" "$(is "$status" 1)"
    check "mise never starts" "$(is "$(<"$case_dir/seen")" '')"
    check "the independent peer receives no request" "$(is "$(wc -l < "$work/peer.jsonl")" "$before")"
    check "the refusal names API_ALLOCATION" "$(contains "$out" 'API_ALLOCATION')"
  done
done
echo 'R3 post-cut no-API/no-MISE_GITHUB_TOKEN assertion: not claimed by this measurement harness.'
summary "install-jj native recorder routes (stand-in mise; no post-cut no-API claim)"
