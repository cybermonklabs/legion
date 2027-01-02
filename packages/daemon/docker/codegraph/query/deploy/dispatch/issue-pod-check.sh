#!/usr/bin/env bash
# Checks the hosted CodeGraph query service (INFRA-6812) from a Legion issue pod of cluster dispatch, as an agent's
# omp tool calls it, with no model: it clones sjawhar/pi-codegraph at a pinned commit and calls the registered
# `codegraph` tool's execute on the service's default URL.
#   - c-r35: cybermonklabs/legion at the default branch, at branch infra-6812/hs-test-branch and at PR 22443;
#   - c-r18-hosted: theorem-labs/agent-infra with this pod's own GitHub credential, then with no credential.
# It prints JSON lines. It prints no token, and of agent-infra only HTTP status, state, commits, exit status, and
# SHA-256 digests and byte counts (never a path, symbol or source; its query is a public legion term).
#
#   bash issue-pod-check.sh [minutes] [issue key]
#
# minutes: the longest wait for an answer at each ref (default 30). issue key (default: from a Legion issue pod's
# name, legion-<daemon>-<project>-<number>): if `dispatch` is on PATH, the output is attached to that Dispatch
# issue as hs-issue-pod-check-<time>.txt when the check ends.
set -uo pipefail

TOOL_COMMIT=ff5a2dd1b282467f533ff30ecbc060dca97ea3fd
TYPEBOX=1.3.6
minutes=${1:-30}
issue=${2:-}
[[ $minutes =~ ^[0-9]+$ ]] || { echo "minutes must be a whole number" >&2; exit 2; }
if [ -z "$issue" ] && [[ $(hostname) =~ ^legion-[a-z0-9]+-([a-z]+)-([0-9]+)$ ]]; then
  issue="${BASH_REMATCH[1]^^}-${BASH_REMATCH[2]}"
fi
url=${CODEGRAPH_QUERY_URL:-http://codegraph-query.engineering.svc.cluster.local:8080}
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
out="$work/output.txt"
stamp=$(date -u +%Y%m%dT%H%M%SZ)

emit() { printf '%s\n' "$1" | tee -a "$out"; }
jstr() { python3 -c 'import json,sys; print(json.dumps(sys.argv[1]))' "$1" 2>/dev/null || printf '"%s"' "${1//\"/}"; }
ver() { "$@" 2>&1 | head -n1; }
# Replaces each GitHub token with [redacted]: classic gh?_ tokens, the installation tokens of several hundred characters
# with ".", "-" and "_" inside, and fine-grained github_pat_ tokens. Each tail below is redacted before it is cut, so a
# cut cannot separate a token from its prefix. test/issue-pod-check.test.mjs runs this one-line function.
redact() { sed -E 's/(gh[pousr]_|github_pat_)[A-Za-z0-9._-]*/[redacted]/g'; }

emit "{\"check\":\"start\",\"at\":\"$(date -u +%FT%T.%3NZ)\",\"host\":$(jstr "$(hostname)"),\"issue\":$(jstr "$issue"),\"url\":$(jstr "$url"),\"tool\":\"$TOOL_COMMIT\",\"minutes\":$minutes}"
ns=$(cat /var/run/secrets/kubernetes.io/serviceaccount/namespace 2>/dev/null || echo unknown)
emit "{\"check\":\"pod\",\"kernel\":$(jstr "$(uname -r)"),\"namespace\":$(jstr "$ns"),\"legionEnvNames\":$(jstr "$(env | sed -n 's/^\(LEGION_[A-Z_]*\)=.*/\1/p' | sort | tr '\n' ' ')"),\"git\":$(jstr "$(ver git --version)"),\"bun\":$(jstr "$(ver bun --version)"),\"node\":$(jstr "$(ver node --version)"),\"gcc\":$(jstr "$(ver gcc --version)")}"
emit "{\"check\":\"healthz\",\"result\":$(jstr "$(curl -sS -m 10 -o /dev/null -w '%{http_code} %{remote_ip} %{time_total}s' "$url/healthz" 2>&1)")}"
# Whether this pod's own credential can read agent-infra (the service decides by the same test).
ai=$(GIT_TERMINAL_PROMPT=0 timeout 60 git ls-remote https://github.com/theorem-labs/agent-infra.git HEAD >/dev/null 2>&1; echo $?)
emit "{\"check\":\"own-credential-ls-remote\",\"repo\":\"theorem-labs/agent-infra\",\"exit\":$ai}"

if ! git -c advice.detachedHead=false clone -q --filter=blob:none https://github.com/sjawhar/pi-codegraph.git "$work/tool" 2>"$work/clone.err" \
  || ! git -C "$work/tool" checkout -q "$TOOL_COMMIT" 2>>"$work/clone.err"; then
  emit "{\"check\":\"setup\",\"error\":$(jstr "$(redact < "$work/clone.err" | tail -c 400)")}"
  exit 1
fi
printf '{"private":true,"dependencies":{"typebox":"%s"}}\n' "$TYPEBOX" > "$work/package.json"
if ! (cd "$work" && bun install --ignore-scripts > "$work/install.log" 2>&1); then
  emit "{\"check\":\"setup\",\"error\":$(jstr "$(redact < "$work/install.log" | tail -c 400)")}"
  exit 1
fi
emit "{\"check\":\"setup\",\"toolRevision\":\"$(git -C "$work/tool" rev-parse HEAD)\"}"

cat > "$work/harness.ts" <<'TS'
import { createHash } from 'node:crypto';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { unlinkSync } from 'node:fs';
import { join } from 'node:path';
import { setTimeout as wait } from 'node:timers/promises';

const [plugin, minutesText] = process.argv.slice(2);
const { default: register } = await import(join(plugin, 'src/index.ts'));
let tool: any;
register({ on() {}, registerTool(t: any) { tool = t; } });
if (tool?.name !== 'codegraph') throw new Error('the codegraph tool did not register');
const url = process.env.CODEGRAPH_QUERY_URL ?? 'http://codegraph-query.engineering.svc.cluster.local:8080';
const LEGION = 'cybermonklabs/legion', AI = 'theorem-labs/agent-infra';
const now = () => new Date().toISOString();
const sha = (t: string) => createHash('sha256').update(t, 'utf8').digest('hex');
const git = promisify(execFile);
const emit = (o: object) => console.log(JSON.stringify(o));

// Observe the tool's own request and the raw reply, before the tool formats it.
const rawFetch = globalThis.fetch;
let tap: any = null;
globalThis.fetch = async (input: any, init?: any) => {
  if (!tap) return rawFetch(input, init);
  tap.sent = { at: now(), hasBearer: new Headers(init?.headers).get('authorization') !== null, request: JSON.parse(init.body) };
  const res = await rawFetch(input, init);
  tap.http = res.status;
  tap.body = await res.clone().json().catch(() => null);
  return res;
};

async function head(repo: string, gitRef: string) {
  try {
    const { stdout } = await git('git', ['ls-remote', `https://github.com/${repo}.git`, gitRef], { env: { ...process.env, GIT_TERMINAL_PROMPT: '0' }, timeout: 30000 });
    return { commit: stdout.split('\t')[0] || null, at: now() };
  } catch { return { commit: null, at: now(), error: true }; }
}

async function call(label: string, repo: string, ref: string, args: Record<string, unknown>, identity: string, expected?: object) {
  const isPrivate = repo === AI;
  tap = {};
  const t0 = performance.now();
  let text = '', details: any = {};
  try {
    const r = await tool.execute('hs-issue-pod-check', { ...args, repo, ref }, undefined, undefined, {});
    text = r?.content?.[0]?.text ?? ''; details = r?.details ?? {};
  } catch (e) { text = `threw ${e instanceof Error ? e.name : 'Error'}`; }
  const b = tap.body ?? {}, sent = tap.sent, http = tap.http ?? null;
  tap = null;
  const row: any = {
    check: 'call', label, identity, repo, ref, action: args.action, at: sent?.at ?? now(), ms: Math.round(performance.now() - t0),
    serviceCode, github: expected ?? null, requestSent: !!sent, hasBearer: sent?.hasBearer ?? null, http, state: b.state ?? null,
    requestedCommit: b.requestedCommit ?? null, commit: b.commit ?? null, toolCommit: details?.hosted?.commit ?? null, exitCode: b.exitCode ?? null,
    stdoutSha256: typeof b.stdout === 'string' ? sha(b.stdout) : null, stdoutBytes: typeof b.stdout === 'string' ? Buffer.byteLength(b.stdout) : null,
    stderrSha256: typeof b.stderr === 'string' ? sha(b.stderr) : null, stderrBytes: typeof b.stderr === 'string' ? Buffer.byteLength(b.stderr) : null,
    // A refusal's reason is the service's own text.
    reason: b.state === 'refused' && typeof b.reason === 'string' ? b.reason.slice(0, 200) : null,
  };
  if (isPrivate) row.argvSha256 = sent ? sha(JSON.stringify(sent.request.argv)) : null;
  else { row.argv = sent?.request?.argv ?? null; row.toolFirstLine = text.split('\n', 1)[0]; }
  const saved = details?.output_path;
  if (isPrivate && typeof saved === 'string' && saved) try { unlinkSync(saved); } catch {}
  emit(row);
  return row;
}

// The service's code, as /v1/status gives it (any field named code*, or a top-level 40-hex string), and the legion
// part of the status; printed only when it changes. Each call row carries the code seen just before it.
let serviceCode: any = null, lastStatus = '';
async function status() {
  try {
    const d: any = await (await rawFetch(`${url}/v1/status`, { signal: AbortSignal.timeout(10000) })).json();
    serviceCode = Object.fromEntries(Object.entries(d).filter(([k, v]) => /^code/i.test(k) || (typeof v === 'string' && /^[0-9a-f]{40}$/.test(v))));
    const mine = (d.repositories ?? []).find((r: any) => r.repo === `github.com/${LEGION}`);
    const prep = (d.preparing ?? []).filter((p: any) => String(p.repo ?? '').endsWith(LEGION)).map((p: any) => p.commit ?? null);
    const snap = JSON.stringify({ serviceCode, statusKeys: Object.keys(d), legionReady: mine?.commits ?? null, legionDefaultBranchCommit: mine?.defaultBranchCommit ?? null, legionPreparing: prep });
    if (snap !== lastStatus) { lastStatus = snap; emit({ check: 'status', at: now(), ...JSON.parse(snap) }); }
  } catch (e) { serviceCode = { error: e instanceof Error ? e.message : 'error' }; emit({ check: 'status', at: now(), error: serviceCode.error }); lastStatus = ''; }
}

const term = 'QueueAppendWithLogins';
const search = { action: 'search', query: term, limit: 10 };
const node = { action: 'node', symbol: term };
// exact: the answer must name the ref's head as GitHub gives it; otherwise any commit the tool names (the default
// branch answers from a ready ancestor; judge that from the rows and the service's log).
const arms = [
  { label: 'legion-default', repo: LEGION, ref: '', gitRef: 'HEAD', exact: false, actions: [search, node] },
  { label: 'legion-branch', repo: LEGION, ref: 'infra-6812/hs-test-branch', gitRef: 'refs/heads/infra-6812/hs-test-branch', exact: true, actions: [search, node] },
  { label: 'legion-pr', repo: LEGION, ref: 'pr:22443', gitRef: 'refs/pull/22443/head', exact: true, actions: [search, node] },
  { label: 'agent-infra-default', repo: AI, ref: '', gitRef: 'HEAD', exact: false, actions: [search] },
];
const keys = arms.flatMap((a) => a.actions.map((x) => `${a.label}/${x.action}`));

// Each arm and action until it is answered (or, for agent-infra, refused), at most once a minute each.
const end = Date.now() + Number(minutesText) * 60_000;
const done = new Map<string, any>();
const next = new Map<string, number>();
await status();
while (Date.now() < end && done.size < keys.length) {
  for (const arm of arms) {
    for (const args of arm.actions) {
      const key = `${arm.label}/${args.action}`;
      if (done.has(key) || (next.get(key) ?? 0) > Date.now()) continue;
      await status();
      const h = await head(arm.repo, arm.gitRef);
      const row = await call(arm.label, arm.repo, arm.ref, args, 'own', h);
      next.set(key, Date.parse(row.at) + 60_000);
      const answered = row.http === 200 && row.state === 'answered' && !!row.commit && row.toolCommit === row.commit
        && (!arm.exact || (row.commit === h.commit && row.requestedCommit === h.commit));
      if (answered || (arm.repo === AI && row.http === 403)) done.set(key, { http: row.http, serviceCode: row.serviceCode, commit: row.commit, requestedCommit: row.requestedCommit, githubHead: h.commit, at: row.at });
    }
  }
  const pending = keys.filter((k) => !done.has(k));
  if (pending.length) {
    await wait(Math.max(1000, Math.min(...pending.map((k) => next.get(k) ?? 0)) - Date.now()));
  }
}
await status();
const pick = (prefix: string) => Object.fromEntries([...done].filter(([k]) => k.startsWith(prefix)));
emit({ check: 'c-r35', answered: pick('legion-'), unanswered: keys.filter((k) => k.startsWith('legion-') && !done.has(k)) });

// c-r18-hosted without a credential: no credential helper, no global or system git config.
Object.assign(process.env, { GIT_CONFIG_COUNT: '0', GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null', GIT_ASKPASS: '/bin/false', SSH_ASKPASS: '/bin/false', GIT_TERMINAL_PROMPT: '0', GH_TOKEN: '', GITHUB_TOKEN: '' });
const noneAi = await call('agent-infra-default', AI, '', search, 'none');
const noneLegion = await call('legion-default', LEGION, '', search, 'none');
emit({ check: 'c-r18-hosted', own: pick('agent-infra-')['agent-infra-default/search'] ?? 'no answer and no refusal within the deadline', none: { agentInfra: { http: noneAi.http, hasBearer: noneAi.hasBearer }, legion: { http: noneLegion.http, hasBearer: noneLegion.hasBearer } } });
TS

mkdir -p "$work/cwd"
(cd "$work/cwd" && CODEGRAPH_QUERY_URL="$url" timeout $(( minutes * 60 + 600 )) bun "$work/harness.ts" "$work/tool" "$minutes") 2>"$work/harness.err" | tee -a "$out"
rc=${PIPESTATUS[0]}
[ -s "$work/harness.err" ] && emit "{\"check\":\"harness-stderr\",\"bytes\":$(wc -c < "$work/harness.err"),\"tail\":$(jstr "$(redact < "$work/harness.err" | tail -c 600)")}"
emit "{\"check\":\"end\",\"at\":\"$(date -u +%FT%T.%3NZ)\",\"harnessExit\":$rc}"

if [ -n "$issue" ] && command -v dispatch >/dev/null; then
  cp "$out" "$work/hs-issue-pod-check-$stamp.txt"
  dispatch artifact --issue "$issue" --name "hs-issue-pod-check-$stamp.txt" --path "$work/hs-issue-pod-check-$stamp.txt" >&2 \
    && echo "attached hs-issue-pod-check-$stamp.txt to $issue" >&2
fi
exit "$rc"
