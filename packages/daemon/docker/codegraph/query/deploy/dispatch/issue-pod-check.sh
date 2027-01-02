#!/usr/bin/env bash
# Checks the hosted CodeGraph query service (INFRA-6812) from a Legion issue pod of cluster dispatch, as an agent's
# omp tool calls it, with no model: it clones sjawhar/pi-codegraph at a pinned commit and calls the registered
# `codegraph` tool's execute on the service's default URL.
#   - c-r35: cybermonklabs/legion at the default branch, at branch infra-6812/hs-test-branch and at PR 22443;
#   - c-r18-hosted: theorem-labs/agent-infra with this pod's own GitHub credential, then with no credential.
# It prints JSON lines. It prints no token, and of agent-infra only HTTP status, state, commits, exit status, and
# SHA-256 digests and byte counts (never a path, symbol or source; its query is a public legion term). It reads
# GET /v1/status with this pod's own token (git credential fill), as the service shows a repository only to a token
# that may clone it.
# Its last line is the verdict, {"check":"verdict","verdict":...} with each arm's verdict and reason: PASS (exit 0) only
# when every arm passed; FAIL (exit 1) when a call got an HTTP status its arm does not allow (a 200 with no credential,
# a 403 with this pod's own, a 200 to a request of the pod's own arm that carried no bearer token) or an answer that
# requested another commit than the ref's head as GitHub gave it just before and just after the call (or, at an exact
# ref, that names another commit); else INCONCLUSIVE (exit 3) when an arm ended with no result (it timed out while
# preparing, or while the ref's head moved during each call), the harness declared no arm (or its arms row is not two
# lists of arm names), or the check could not run. Exit 2: a bad argument.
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
# The check could not run: an INCONCLUSIVE verdict line, exit 3.
cannot_run() { emit "{\"check\":\"verdict\",\"verdict\":\"INCONCLUSIVE\",\"exit\":3,\"arms\":[],\"reasons\":[$(jstr "$1")]}"; exit 3; }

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
  cannot_run "the tool could not be cloned"
fi
printf '{"private":true,"dependencies":{"typebox":"%s"}}\n' "$TYPEBOX" > "$work/package.json"
if ! (cd "$work" && bun install --ignore-scripts > "$work/install.log" 2>&1); then
  emit "{\"check\":\"setup\",\"error\":$(jstr "$(redact < "$work/install.log" | tail -c 400)")}"
  cannot_run "the tool's dependencies could not be installed"
fi
emit "{\"check\":\"setup\",\"toolRevision\":\"$(git -C "$work/tool" rev-parse HEAD)\"}"

# The verdict: classify (one call row) is also what the harness asks again by; run as a program, it reads the output's
# JSON lines and prints the verdict line. test/issue-pod-check-verdict.test.mjs runs this script with node for bun.
cat > "$work/verdict.mjs" <<'JS'
import { readFileSync, realpathSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const EXIT = { PASS: 0, FAIL: 1, INCONCLUSIVE: 3 };
const AI = 'theorem-labs/agent-infra';

// One call row: pass; fail; wait (the harness asks again: the service is preparing or busy, the tool sent no request,
// GitHub gave no head for the ref, or the head moved during the call); or inconclusive. ownReadsAgentInfra: whether this
// pod's own credential could git ls-remote agent-infra (undefined: not known). With the pod's own credential an arm
// takes 200 to a request that carried a bearer token (hasBearer: an Authorization header of the Bearer scheme with a
// token, as the service reads it), with an answer of the commit the tool names that requested the ref's head as GitHub
// gave it just before and just after the call (at an exact ref, the answer is of that head too); with no credential
// (no Authorization header of any scheme: hasAuthorization), 401.
export function classify(row, ownReadsAgentInfra) {
  const http = row.http ?? null;
  if (!row.requestSent) return { kind: 'wait', reason: 'the tool sent no request' };
  if (http === null) return { kind: 'fail', reason: 'the request got no HTTP response' };
  if (row.identity === 'none') {
    if (row.hasAuthorization || row.hasBearer)
      return { kind: 'inconclusive', reason: 'the tool sent an Authorization header in the no-credential arm' };
    return http === 401 ? { kind: 'pass' } : { kind: 'fail', reason: `HTTP ${http} with no credential (401 expected)` };
  }
  if (http === 200 && row.hasBearer !== true)
    return { kind: 'fail', reason: "HTTP 200 to a request of the pod's own-credential arm that carried no bearer token" };
  if (http === 202 && row.state === 'preparing') return { kind: 'wait', reason: 'preparing' };
  if (http === 503) return { kind: 'wait', reason: 'busy' };
  if (row.repo === AI && ownReadsAgentInfra === false && (http === 200 || http === 403))
    return { kind: 'inconclusive', reason: `HTTP ${http}, and this pod's own credential could not git ls-remote ${AI}` };
  if (http !== 200) return { kind: 'fail', reason: `HTTP ${http} with the pod's own credential (bearer sent: ${row.hasBearer})` };
  if (row.state !== 'answered' || !row.commit) return { kind: 'fail', reason: `HTTP 200 with state ${row.state} and commit ${row.commit}` };
  if (row.toolCommit !== row.commit) return { kind: 'fail', reason: `the tool names commit ${row.toolCommit}, the answer ${row.commit}` };
  const head = row.github?.commit ?? null;
  const after = row.githubAfter?.commit ?? null;
  if (!head || !after) return { kind: 'wait', reason: 'GitHub gave no head for the ref' };
  if (head !== after) return { kind: 'wait', reason: `the ref's head moved during the call (${head} before, ${after} after)` };
  if (row.requestedCommit !== head || (row.exact && row.commit !== head))
    return { kind: 'fail', reason: `the answer names commit ${row.commit} (requested ${row.requestedCommit}); the ref's head is ${head}` };
  return { kind: 'pass' };
}

// The verdict line from every row of the output: each arm the harness listed (its "arms" row: two lists of arm names,
// own and none, that name at least one arm between them), by all its call rows.
export function verdict(rows) {
  const listed = rows.find((r) => r.check === 'arms');
  const ls = rows.find((r) => r.check === 'own-credential-ls-remote');
  const end = rows.find((r) => r.check === 'end');
  const reasons = [];
  const names = (v) => Array.isArray(v) && v.every((k) => typeof k === 'string' && k !== '');
  const valid = !!listed && names(listed.own) && names(listed.none);
  if (!listed) reasons.push('the harness listed no arms');
  else if (!valid) reasons.push('the arms row is not two lists of arm names');
  else if (listed.own.length + listed.none.length === 0) reasons.push('the arms row names no arms');
  if (!end) reasons.push('the output has no end row');
  else if (end.harnessExit !== 0) reasons.push(`the harness exited ${end.harnessExit}`);
  const keys = valid ? [...listed.own.map((k) => `own:${k}`), ...listed.none.map((k) => `none:${k}`)] : [];
  const calls = rows.filter((r) => r.check === 'call');
  const arms = keys.map((key) => {
    const seen = calls.filter((r) => `${r.identity}:${r.label}/${r.action}` === key).map((r) => classify(r, ls ? ls.exit === 0 : undefined));
    const fail = seen.find((c) => c.kind === 'fail');
    if (fail) return { arm: key, verdict: 'FAIL', reason: fail.reason };
    if (seen.some((c) => c.kind === 'pass')) return { arm: key, verdict: 'PASS' };
    const inconclusive = seen.find((c) => c.kind === 'inconclusive');
    if (inconclusive) return { arm: key, verdict: 'INCONCLUSIVE', reason: inconclusive.reason };
    return { arm: key, verdict: 'INCONCLUSIVE', reason: seen.length ? `timed out while ${seen.at(-1).reason}` : 'never called' };
  });
  const result = arms.some((a) => a.verdict === 'FAIL') ? 'FAIL'
    : reasons.length || arms.some((a) => a.verdict !== 'PASS') ? 'INCONCLUSIVE' : 'PASS';
  return { check: 'verdict', verdict: result, exit: EXIT[result], arms, reasons };
}

if (process.argv[2] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  const rows = readFileSync(process.argv[2], 'utf8').split('\n').flatMap((line) => {
    try { const v = JSON.parse(line); return v && typeof v === 'object' ? [v] : []; } catch { return []; }
  });
  const v = verdict(rows);
  console.log(JSON.stringify(v));
  process.exit(v.exit);
}
JS

cat > "$work/harness.ts" <<'TS'
import { createHash } from 'node:crypto';
import { execFile, execFileSync } from 'node:child_process';
import { promisify } from 'node:util';
import { unlinkSync } from 'node:fs';
import { join } from 'node:path';
import { setTimeout as wait } from 'node:timers/promises';
import { classify } from './verdict.mjs';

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
  const auth = new Headers(init?.headers).get('authorization');
  // A bearer token as the service reads one (src/server.mjs bearer()): the Bearer scheme, then one token.
  const hasBearer = auth !== null && /^Bearer\s+\S+\s*$/i.test(auth);
  tap.sent = { at: now(), hasAuthorization: auth !== null, hasBearer, request: JSON.parse(init.body) };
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

// One call of the tool. With gitRef (the pod's own arms), the ref's head as GitHub gives it just before the call
// (github) and just after it (githubAfter): the answer must have requested a head that did not move across the call.
async function call(label: string, repo: string, ref: string, args: Record<string, unknown>, identity: string, gitRef?: string, exact = false) {
  const isPrivate = repo === AI;
  const before = gitRef ? await head(repo, gitRef) : null;
  tap = {};
  const t0 = performance.now();
  let text = '', details: any = {};
  try {
    const r = await tool.execute('hs-issue-pod-check', { ...args, repo, ref }, undefined, undefined, {});
    text = r?.content?.[0]?.text ?? ''; details = r?.details ?? {};
  } catch (e) { text = `threw ${e instanceof Error ? e.name : 'Error'}`; }
  const ms = Math.round(performance.now() - t0);
  const b = tap.body ?? {}, sent = tap.sent, http = tap.http ?? null;
  tap = null;
  const after = gitRef ? await head(repo, gitRef) : null;
  const row: any = {
    check: 'call', label, identity, repo, ref, action: args.action, exact, at: sent?.at ?? now(), ms,
    serviceCode, github: before, githubAfter: after, requestSent: !!sent, hasAuthorization: sent?.hasAuthorization ?? null,
    hasBearer: sent?.hasBearer ?? null, http, state: b.state ?? null,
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

// The pod's own GitHub token, read as the tool reads it (git credential fill), for GET /v1/status: the service shows a
// repository there only to a token that may clone it. Read once, before the no-credential arm; kept in memory alone.
function ownToken(): string | undefined {
  try {
    const out = execFileSync('git', ['credential', 'fill'], {
      input: `protocol=https\nhost=github.com\npath=${LEGION}.git\n\n`, encoding: 'utf8', timeout: 10000,
      stdio: ['pipe', 'pipe', 'ignore'], env: { ...process.env, GIT_TERMINAL_PROMPT: '0', GCM_INTERACTIVE: 'never' },
    });
    return /^password=(.+)$/m.exec(out)?.[1];
  } catch { return undefined; }
}
const statusToken = ownToken();

// The service's code, as /v1/status gives it (any field named code*, or a top-level 40-hex string), and the legion
// part of the status (shown only with the pod's token: bearer says whether it was sent); printed only when it
// changes. Each call row carries the code seen just before it.
let serviceCode: any = null, lastStatus = '';
async function status() {
  try {
    const headers: Record<string, string> = statusToken ? { authorization: `Bearer ${statusToken}` } : {};
    const d: any = await (await rawFetch(`${url}/v1/status`, { headers, signal: AbortSignal.timeout(10000) })).json();
    serviceCode = Object.fromEntries(Object.entries(d).filter(([k, v]) => /^code/i.test(k) || (typeof v === 'string' && /^[0-9a-f]{40}$/.test(v))));
    const mine = (d.repositories ?? []).find((r: any) => r.repo === `github.com/${LEGION}`);
    const prep = (d.preparing ?? []).filter((p: any) => mine && p.repositoryId === mine.repositoryId).map((p: any) => p.commit ?? null);
    const snap = JSON.stringify({ serviceCode, bearer: !!statusToken, statusKeys: Object.keys(d), legionReady: mine?.commits ?? null, legionDefaultBranchCommit: mine?.defaultBranchCommit ?? null, legionPreparing: prep });
    if (snap !== lastStatus) { lastStatus = snap; emit({ check: 'status', at: now(), ...JSON.parse(snap) }); }
  } catch (e) { serviceCode = { error: e instanceof Error ? e.message : 'error' }; emit({ check: 'status', at: now(), error: serviceCode.error }); lastStatus = ''; }
}

const term = 'QueueAppendWithLogins';
const search = { action: 'search', query: term, limit: 10 };
const node = { action: 'node', symbol: term };
// Every arm's answer must have requested the ref's head as GitHub gives it just before and after the call; exact: the
// answer must also be of that head; otherwise of any commit the tool names (the default branch answers from a ready
// ancestor; judge that from the rows and the service's log).
const arms = [
  { label: 'legion-default', repo: LEGION, ref: '', gitRef: 'HEAD', exact: false, actions: [search, node] },
  { label: 'legion-branch', repo: LEGION, ref: 'infra-6812/hs-test-branch', gitRef: 'refs/heads/infra-6812/hs-test-branch', exact: true, actions: [search, node] },
  { label: 'legion-pr', repo: LEGION, ref: 'pr:22443', gitRef: 'refs/pull/22443/head', exact: true, actions: [search, node] },
  { label: 'agent-infra-default', repo: AI, ref: '', gitRef: 'HEAD', exact: false, actions: [search] },
];
const keys = arms.flatMap((a) => a.actions.map((x) => `${a.label}/${x.action}`));
emit({ check: 'arms', own: keys, none: ['agent-infra-default/search', 'legion-default/search'] });

// Each arm and action until a reply decides it (classify: anything but preparing, busy, no request sent, or a head that
// GitHub did not give or that moved during the call), at most once a minute each; done keeps the ones answered (classify
// passed them) or, for agent-infra, refused, for the summary rows.
const end = Date.now() + Number(minutesText) * 60_000;
const done = new Map<string, any>();
const decided = new Set<string>();
const next = new Map<string, number>();
await status();
while (Date.now() < end && decided.size < keys.length) {
  for (const arm of arms) {
    for (const args of arm.actions) {
      const key = `${arm.label}/${args.action}`;
      if (decided.has(key) || (next.get(key) ?? 0) > Date.now()) continue;
      await status();
      const row = await call(arm.label, arm.repo, arm.ref, args, 'own', arm.gitRef, arm.exact);
      next.set(key, Date.parse(row.at) + 60_000);
      const kind = classify(row).kind;
      if (kind !== 'wait') decided.add(key);
      if (kind === 'pass' || (arm.repo === AI && row.http === 403)) done.set(key, { http: row.http, serviceCode: row.serviceCode, commit: row.commit, requestedCommit: row.requestedCommit, githubHead: row.github?.commit ?? null, at: row.at });
    }
  }
  const pending = keys.filter((k) => !decided.has(k));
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
emit({ check: 'c-r18-hosted', own: pick('agent-infra-')['agent-infra-default/search'] ?? 'no answer and no refusal within the deadline', none: { agentInfra: { http: noneAi.http, hasAuthorization: noneAi.hasAuthorization, hasBearer: noneAi.hasBearer }, legion: { http: noneLegion.http, hasAuthorization: noneLegion.hasAuthorization, hasBearer: noneLegion.hasBearer } } });
TS

mkdir -p "$work/cwd"
(cd "$work/cwd" && CODEGRAPH_QUERY_URL="$url" timeout $(( minutes * 60 + 600 )) bun "$work/harness.ts" "$work/tool" "$minutes") 2>"$work/harness.err" | tee -a "$out"
rc=${PIPESTATUS[0]}
[ -s "$work/harness.err" ] && emit "{\"check\":\"harness-stderr\",\"bytes\":$(wc -c < "$work/harness.err"),\"tail\":$(jstr "$(redact < "$work/harness.err" | tail -c 600)")}"
emit "{\"check\":\"end\",\"at\":\"$(date -u +%FT%T.%3NZ)\",\"harnessExit\":$rc}"

# The verdict line, from every row above (verdict.mjs); INCONCLUSIVE if that step itself gives none.
verdict=$(cd "$work/cwd" && bun "$work/verdict.mjs" "$out" 2>"$work/verdict.err")
vrc=$?
if [[ $vrc != [013] || $verdict != '{"check":"verdict"'* ]]; then
  verdict="{\"check\":\"verdict\",\"verdict\":\"INCONCLUSIVE\",\"exit\":3,\"arms\":[],\"reasons\":[$(jstr "the verdict step exited $vrc: $(redact < "$work/verdict.err" | tail -c 300)")]}"
  vrc=3
fi
emit "$verdict"

if [ -n "$issue" ] && command -v dispatch >/dev/null; then
  cp "$out" "$work/hs-issue-pod-check-$stamp.txt"
  dispatch artifact --issue "$issue" --name "hs-issue-pod-check-$stamp.txt" --path "$work/hs-issue-pod-check-$stamp.txt" >&2 \
    && echo "attached hs-issue-pod-check-$stamp.txt to $issue" >&2
fi
exit "$vrc"
