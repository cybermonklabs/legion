// census: the f2 census of the consumer pods after the rollout (INFRA-6812 c-r10-count, and c-r19's census arm), read
// from each pod's own lines (lib/census.mjs) in its container log, with `kubectl logs` and no exec into the pod.
//
//   census --consumers <file> [--started-after <RFC 3339>] [--window <minutes>] [--timeout <s>] [--parallel <n>]
//
// The population is count-engines' (lib/count-engines.mjs): each consumer place of --consumers listed on its own, and
// in the same pass the cover list of each place's consumer label in every namespace of its cluster. A place that
// cannot be listed, a cover list that cannot be read, a consumer pod outside the places, and a place that holds no
// consumer pod with no cover list to guard it make both checks UNKNOWN. Each Running pod, and each finished pod still
// listed, that started at or after --started-after is read once: the last --window minutes of its log (40 by default:
// the loop writes its lines every 30 minutes, after its walk), of which it takes the newest line per repository. A
// Pending pod has not started; it is counted, not read. A pod that started before --started-after is counted, not read.
//
// c-r10-count, per pod: its full builds, the sum of its lines' full-builds. The pod is UNKNOWN when its log cannot be
// read or holds no line in the window, when its own start is more than 2 minutes after Kubernetes' start of the pod
// (its count would miss the start of its life), when its walk was cut short (walk-incomplete), when it found a worktree that it could not
// read, when the receipts or state lines name a worktree that it did not read, and when a field is UNKNOWN. The check
// fails on any full build. Else it is UNKNOWN when a place or a pod is UNKNOWN, when it read no pod, or when it read no
// worktree; else it passes.
// c-r19, per pod: each repository's store, over its limit outside R19's exception when over=1 and exception=0. The pod
// is UNKNOWN when it has no line or a store field is UNKNOWN. The check fails on any such store; else it is UNKNOWN
// when a place or a pod is UNKNOWN or it read no pod; else it passes.
//
// Output: one line for each pod and each place, then one line per check with its verdict and counts, then one JSON
// line with all of it. It names pods, clusters, namespaces and repository IDs, and counts; nothing a line does not hold.
// Exit 0: both checks pass; 1: a check fails; 3: UNKNOWN and none fails; 2: usage.
import { spawn } from "node:child_process";
import fs from "node:fs";
import { parseLines } from "./census.mjs";
import { coverLists, kubectlLabelled, kubectlPods } from "./count-engines.mjs";

const STARTED = new Set(["Running", "Succeeded", "Failed"]);
const CONSUMING = new Set(["Pending", "Running"]);
const START_SLACK_MS = 120_000;

function firstLine(error) {
  return String(error?.message || error).split("\n")[0];
}

// The census lines in a pod's log of the last windowMin minutes, scanned as the log streams in.
export function kubectlCensusLines(
  { context, namespace, name },
  { kubectl = "kubectl", windowMin = 40, timeoutS = 60 } = {}
) {
  return new Promise((resolve, reject) => {
    const child = spawn(
      kubectl,
      [
        "--context",
        context,
        "--namespace",
        namespace,
        "logs",
        name,
        `--since=${windowMin}m`,
        `--request-timeout=${timeoutS}s`,
      ],
      { stdio: ["ignore", "pipe", "pipe"] }
    );
    const found = [];
    let carry = "";
    let stderr = "";
    const timer = setTimeout(() => child.kill("SIGKILL"), (timeoutS + 5) * 1000);
    child.stdout.setEncoding("latin1");
    child.stdout.on("data", (chunk) => {
      const text = carry + chunk;
      const end = text.lastIndexOf("\n");
      if (end < 0) {
        carry = text;
        return;
      }
      found.push(...parseLines(text.slice(0, end)));
      carry = text.slice(end + 1);
    });
    child.stderr.on("data", (d) => {
      stderr += d;
    });
    child.on("error", (error) => {
      clearTimeout(timer);
      reject(error);
    });
    child.on("close", (code, signal) => {
      clearTimeout(timer);
      if (code !== 0) {
        const why = signal ? `timed out after ${timeoutS} s` : `exited ${code}`;
        const said = stderr
          .split("\n")
          .filter((l) => l && !l.startsWith("Defaulted container"))
          .at(0);
        return reject(new Error(`kubectl logs ${why}: ${said ?? ""}`));
      }
      found.push(...parseLines(carry));
      resolve(found);
    });
  });
}

// The newest line of each repository; repo=none only when no repository has a line as new as it.
export function newestLines(lines) {
  const newest = new Map();
  for (const l of lines) {
    const prev = newest.get(l.repo);
    if (!prev || l.at > prev.at) newest.set(l.repo, l);
  }
  const none = newest.get("none");
  if (none && [...newest.values()].some((l) => l.repo !== "none" && l.at >= none.at))
    newest.delete("none");
  return [...newest.values()];
}

const count = (v) => (/^[0-9]+$/.test(v) ? Number(v) : null);

// The verdicts of one pod from its lines: { r10, r19 } with a state of "read", "FAIL" or "UNKNOWN", counts and reasons.
export function podVerdict(pod, lines) {
  const mine = newestLines(lines);
  if (mine.length === 0) {
    const reasons = ["no census line in the window"];
    return { r10: { state: "UNKNOWN", reasons }, r19: { state: "UNKNOWN", reasons } };
  }
  const r10 = { fullBuilds: 0, worktrees: 0, read: 0, earlier: 0, namedUnread: 0, reasons: [] };
  const r19 = { stores: 0, overOutside: [], reasons: [] };
  const walk = {
    state: mine[0].walk,
    ms: count(mine[0]["walk-ms"]),
    dirs: count(mine[0]["walk-dirs"]),
  };
  const start = Date.parse(mine[0]["pod-start"]);
  const k8sStart = Date.parse(pod.startTime);
  if (!Number.isFinite(start)) r10.reasons.push("the pod could not read its own start");
  else if (Number.isFinite(k8sStart) && start > k8sStart + START_SLACK_MS)
    r10.reasons.push(
      `the pod's own start is ${Math.round((start - k8sStart) / 1000)} s after Kubernetes' start`
    );
  for (const l of mine) {
    if (l.walk !== "complete")
      r10.reasons.push(`repository ${l.repo}: walk-incomplete (the walk stopped at its bound)`);
    if (l.repo === "none") continue;
    const n = {
      full: count(l["full-builds"]),
      worktrees: count(l.worktrees),
      read: count(l.read),
      earlier: count(l.earlier),
      unread: count(l["named-unread"]),
    };
    if (Object.values(n).some((v) => v === null))
      r10.reasons.push(`repository ${l.repo}: a count is UNKNOWN`);
    r10.fullBuilds += n.full ?? 0;
    r10.worktrees += n.worktrees ?? 0;
    r10.read += n.read ?? 0;
    r10.earlier += n.earlier ?? 0;
    r10.namedUnread += n.unread ?? 0;
    if (n.worktrees !== null && n.read !== null && n.read < n.worktrees)
      r10.reasons.push(
        `repository ${l.repo}: ${n.worktrees - n.read} worktrees found and not read`
      );
    if (n.unread)
      r10.reasons.push(
        `repository ${l.repo}: ${n.unread} worktrees that receipts or state lines name were not read`
      );
    if (["over", "exception", "bytes", "limit"].some((f) => l[f] === "UNKNOWN")) {
      r19.reasons.push(`repository ${l.repo}: the store could not be read`);
      continue;
    }
    r19.stores++;
    if (l.over === "1" && l.exception === "0")
      r19.overOutside.push({
        repo: Number(l.repo),
        bytes: Number(l.bytes),
        limit: Number(l.limit),
      });
  }
  r10.state = r10.fullBuilds > 0 ? "FAIL" : r10.reasons.length ? "UNKNOWN" : "read";
  r19.state = r19.overOutside.length ? "FAIL" : r19.reasons.length ? "UNKNOWN" : "read";
  return { r10, r19, walk };
}

async function pool(items, n, fn) {
  const out = new Array(items.length);
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(n, items.length) }, async () => {
      while (next < items.length) {
        const i = next++;
        out[i] = await fn(items[i]);
      }
    })
  );
  return out;
}

export async function census({
  consumers,
  listPods,
  listLabelled,
  readLines,
  startedAfter = null,
  parallel = 8,
}) {
  const places = [];
  const listed = [];
  for (const place of consumers) {
    try {
      listed.push({ place, list: await listPods(place) });
    } catch (error) {
      places.push({
        ...place,
        state: "UNKNOWN",
        reason: `cannot list pods: ${firstLine(error)}`,
      });
    }
  }
  const { covers, outside, read: coverRead } = await coverLists(consumers, listLabelled);
  const toRead = [];
  let pending = 0;
  let before = 0;
  for (const { place, list } of listed) {
    const consuming = list.filter((p) => CONSUMING.has(p.phase));
    let state = "listed";
    let reason;
    if (consuming.length === 0 && !coverRead(place)) {
      state = "UNKNOWN";
      reason =
        "the place lists no Pending or Running pod, and no list of its consumer label in every namespace guards it";
    } else if (consuming.length === 0)
      reason = `${place.context}/${place.namespace}: listed, 0 consumer pods`;
    places.push({ ...place, state, pods: list.length, ...(reason ? { reason } : {}) });
    for (const pod of list) {
      if (pod.phase === "Pending") pending++;
      if (!STARTED.has(pod.phase)) continue;
      if (startedAfter !== null && !(Date.parse(pod.startTime) >= startedAfter)) {
        before++;
        continue;
      }
      toRead.push({ place, pod });
    }
  }
  const pods = await pool(toRead, parallel, async ({ place, pod }) => {
    const id = `${place.context}/${pod.namespace}/${pod.name}`;
    let lines;
    try {
      lines = await readLines(place, pod);
    } catch (error) {
      const reasons = [`cannot read the pod's log: ${firstLine(error)}`];
      return {
        pod: id,
        kind: place.kind,
        lines: 0,
        r10: { state: "UNKNOWN", reasons },
        r19: { state: "UNKNOWN", reasons },
      };
    }
    return { pod: id, kind: place.kind, lines: lines.length, ...podVerdict(pod, lines) };
  });
  const placeUnknown = places.filter((p) => p.state === "UNKNOWN");
  const coverUnknown = covers.filter((c) => c.state === "UNKNOWN");
  const common = [];
  for (const p of placeUnknown) common.push(`place ${p.context}/${p.namespace}: ${p.reason}`);
  for (const c of coverUnknown) common.push(`${c.reason} (${c.context})`);
  for (const o of outside)
    common.push(`a consumer pod outside the places: ${o.cluster}/${o.namespace}`);
  const podsRead = pods.filter((p) => p.lines > 0).length;
  const verdict = (arm, extra) => {
    const failed = pods.filter((p) => p[arm].state === "FAIL");
    const unknown = pods.filter((p) => p[arm].state === "UNKNOWN");
    const reasons = [...common];
    if (unknown.length) reasons.push(`${unknown.length} pods UNKNOWN`);
    if (podsRead === 0) reasons.push("no pod was read");
    reasons.push(...extra);
    return {
      state: failed.length ? "FAIL" : reasons.length ? "UNKNOWN" : "PASS",
      failed: failed.map((p) => p.pod),
      unknown: unknown.length,
      reasons,
    };
  };
  const sum = (f) => pods.reduce((n, p) => n + (p.r10[f] ?? 0), 0);
  const worktreesRead = sum("read");
  const r10 = {
    ...verdict("r10", worktreesRead === 0 ? ["no worktree was read"] : []),
    podsRead,
    worktrees: sum("worktrees"),
    worktreesRead,
    earlier: sum("earlier"),
    fullBuilds: sum("fullBuilds"),
  };
  const r19 = {
    ...verdict("r19", []),
    podsRead,
    stores: pods.reduce((n, p) => n + (p.r19.stores ?? 0), 0),
    overOutside: pods.reduce((n, p) => n + (p.r19.overOutside?.length ?? 0), 0),
  };
  return { r10, r19, pods, places, covers, outside, pending, before, listed: toRead.length };
}

class Usage extends Error {}

export function parseCensusArgs(args) {
  const opts = { windowMin: 40, timeoutS: 60, parallel: 8, startedAfter: null };
  const whole = (flag, v, min) => {
    const n = Number(v);
    if (!Number.isInteger(n) || n < min)
      throw new Usage(`${flag} takes a whole number from ${min}`);
    return n;
  };
  for (let i = 0; i < args.length; i++) {
    const flag = args[i];
    const value = () => {
      if (i + 1 >= args.length) throw new Usage(`${flag} needs a value`);
      return args[++i];
    };
    if (flag === "--consumers") opts.consumers = JSON.parse(fs.readFileSync(value(), "utf8"));
    else if (flag === "--started-after") {
      opts.startedAfter = Date.parse(value());
      if (!Number.isFinite(opts.startedAfter))
        throw new Usage("--started-after takes an RFC 3339 time");
    } else if (flag === "--window") opts.windowMin = whole(flag, value(), 1);
    else if (flag === "--timeout") opts.timeoutS = whole(flag, value(), 1);
    else if (flag === "--parallel") opts.parallel = whole(flag, value(), 1);
    else throw new Usage(`unknown argument at position ${i + 1}`);
  }
  if (!Array.isArray(opts.consumers) || opts.consumers.length === 0)
    throw new Usage("--consumers names a JSON list of { context, namespace, kind, selector? }");
  for (const p of opts.consumers)
    if (!p.context || !p.namespace || !p.kind)
      throw new Usage("each consumer place needs context, namespace and kind");
  return opts;
}

function podLine(p) {
  const r10 =
    p.r10.state === "UNKNOWN"
      ? `UNKNOWN (${p.r10.reasons.join("; ")})`
      : `${p.r10.state} full-builds=${p.r10.fullBuilds} worktrees=${p.r10.worktrees} read=${p.r10.read} earlier=${p.r10.earlier}`;
  const r19 =
    p.r19.state === "UNKNOWN"
      ? `UNKNOWN (${p.r19.reasons.join("; ")})`
      : `${p.r19.state} stores=${p.r19.stores} over-outside-exception=${p.r19.overOutside.length}`;
  const walk = p.walk ? `; walk ${p.walk.state} ${p.walk.ms} ms ${p.walk.dirs} dirs` : "";
  return `pod ${p.pod} (${p.kind}): c-r10-count ${r10}; c-r19 ${r19}${walk}`;
}

export async function main(args, env = process.env) {
  let opts;
  try {
    opts = parseCensusArgs(args);
  } catch (error) {
    process.stderr.write(`codegraph-base census: ${error.message}\n`);
    return 2;
  }
  const kubectl = env.CODEGRAPH_BASES_KUBECTL || "kubectl";
  const result = await census({
    consumers: opts.consumers,
    listPods: (place) => kubectlPods(place, kubectl, opts.timeoutS),
    listLabelled: (group) => kubectlLabelled(group, kubectl, opts.timeoutS),
    readLines: (place, pod) =>
      kubectlCensusLines(
        { context: place.context, namespace: pod.namespace, name: pod.name },
        { kubectl, windowMin: opts.windowMin, timeoutS: opts.timeoutS }
      ),
    startedAfter: opts.startedAfter,
    parallel: opts.parallel,
  });
  const out = [];
  for (const p of result.places)
    out.push(
      `place ${p.context}/${p.namespace} (${p.kind}): ${p.state}${p.pods !== undefined ? ` pods=${p.pods}` : ""}${p.reason ? ` (${p.reason})` : ""}`
    );
  for (const p of result.pods) out.push(podLine(p));
  const { r10, r19 } = result;
  const why = (v) => (v.state === "PASS" ? "" : ` (${[...v.failed, ...v.reasons].join("; ")})`);
  out.push(
    `c-r10-count: ${r10.state} pods-read=${r10.podsRead} worktrees-read=${r10.worktreesRead} earlier=${r10.earlier} full-builds=${r10.fullBuilds} pending=${result.pending} started-before=${result.before}${why(r10)}`
  );
  out.push(
    `c-r19: ${r19.state} pods-read=${r19.podsRead} stores-read=${r19.stores} over-outside-exception=${r19.overOutside}${why(r19)}`
  );
  process.stdout.write(`${out.join("\n")}\n${JSON.stringify(result)}\n`);
  if (r10.state === "FAIL" || r19.state === "FAIL") return 1;
  return r10.state === "PASS" && r19.state === "PASS" ? 0 : 3;
}
