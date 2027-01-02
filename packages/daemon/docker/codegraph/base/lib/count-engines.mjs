// count-engines: the running consumers by engine (INFRA-6812 R32). The trigger keeps building an engine's bases while
// its engines list names it; an agent-infra change that removes an engine passes only when this count shows no
// running consumer on it and nothing UNKNOWN.
//
//   count-engines --consumers <file> [--engine <hash>] [--engine-map <image digest>=<engine hash>]... [--timeout <s>]
//
// --consumers names the population: a JSON list of { context, namespace, kind, selector? }, one per place where
// consumers run (Legion issue pods, session pods, session job pods), taken from agent-infra's configuration, not from
// the kube contexts this machine has. It lists each place on its own (kubectl, which pages the whole list) within
// --timeout seconds (60 by default), and reads only each pod's name, phase, start time, labels and container image
// IDs: never its environment. A pod's engine is the `dev.legion.codegraph-engine-hash` label of a container's image
// (read with `crane config`), or --engine-map's entry for its digest. Pending and Running pods count. A place that
// cannot be listed in time, a place that lists no Pending or Running pod, and a pod whose engine cannot be read make
// the count UNKNOWN, never 0.
//
// Exit 0: the count is complete (and with --engine, that engine has no consumer); 1: --engine has consumers;
// 3: UNKNOWN; 2: usage error.
import { execFile } from "node:child_process";
import fs from "node:fs";
import { validEngineHash } from "./model.mjs";

export const ENGINE_LABEL = "dev.legion.codegraph-engine-hash";
const COUNTED = new Set(["Pending", "Running"]);

// One line per pod: namespace, name, phase, start time, "container=imageID," and the labels map, tab-separated.
const JSONPATH =
  '{range .items[*]}{.metadata.namespace}{"\\t"}{.metadata.name}{"\\t"}{.status.phase}{"\\t"}{.status.startTime}{"\\t"}' +
  '{range .status.containerStatuses[*]}{.name}={.imageID}{","}{end}{"\\t"}{.metadata.labels}{"\\n"}{end}';

// Runs a command within timeoutMs; a failure carries the first line of its stderr (the server's refusal), never its
// command line.
function exec(cmd, args, timeoutMs = 120_000) {
  return new Promise((resolve, reject) =>
    execFile(
      cmd,
      args,
      { maxBuffer: 256 << 20, timeout: timeoutMs, killSignal: "SIGKILL" },
      (error, stdout, stderr) => {
        if (!error) return resolve(stdout);
        const why = error.killed
          ? `timed out after ${timeoutMs / 1000} s`
          : `exited ${error.code ?? error.signal}`;
        reject(
          new Error(`${cmd.split("/").at(-1)} ${why}: ${String(stderr).trim().split("\n")[0]}`)
        );
      }
    )
  );
}

export function parsePodLines(text) {
  const pods = [];
  for (const line of text.split("\n")) {
    if (!line.trim()) continue;
    const [namespace, name, phase, startTime, images, labels] = line.split("\t");
    let parsed = {};
    try {
      parsed = labels ? JSON.parse(labels) : {};
    } catch {}
    pods.push({
      namespace,
      name,
      phase,
      startTime,
      images: (images ?? "")
        .split(",")
        .filter(Boolean)
        .map((pair) => {
          const at = pair.indexOf("=");
          return { container: pair.slice(0, at), imageID: pair.slice(at + 1) };
        }),
      labels: parsed,
    });
  }
  return pods;
}

export async function kubectlPods(
  { context, namespace, selector },
  kubectl = "kubectl",
  timeoutS = 60
) {
  const args = [
    "--context",
    context,
    "get",
    "pods",
    "--namespace",
    namespace,
    `--request-timeout=${timeoutS}s`,
  ];
  args.push("-o", `jsonpath=${JSONPATH}`);
  if (selector) args.push("--selector", selector);
  return parsePodLines(await exec(kubectl, args, (timeoutS + 5) * 1000));
}

// The image reference of an image ID: kubelet may prefix docker-pullable:// or docker://.
export function imageRef(imageID) {
  return imageID.replace(/^[a-z-]+:\/\//, "");
}

export async function craneEngine(ref, crane = "crane") {
  const config = JSON.parse(await exec(crane, ["config", ref]));
  const hash = config?.config?.Labels?.[ENGINE_LABEL];
  return hash && validEngineHash(hash) ? hash : null;
}

export async function countEngines({ consumers, engineMap = new Map(), listPods, imageEngine }) {
  const places = [];
  const engines = {};
  const unknown = [];
  const cache = new Map();
  let pods = 0;
  for (const place of consumers) {
    let list;
    try {
      list = await listPods(place);
    } catch (error) {
      places.push({
        ...place,
        state: "UNKNOWN",
        reason: `cannot list pods: ${String(error.message || error).split("\n")[0]}`,
      });
      continue;
    }
    const counted = list.filter((p) => COUNTED.has(p.phase));
    if (counted.length === 0) {
      places.push({
        ...place,
        state: "UNKNOWN",
        pods: 0,
        reason: "the place lists no Pending or Running pod",
      });
      continue;
    }
    places.push({ ...place, state: "read", pods: counted.length });
    for (const pod of counted) {
      pods++;
      const id = `${place.context}/${pod.namespace}/${pod.name}`;
      const found = new Set();
      let reason =
        pod.images.length === 0 ? "no container image ID yet" : "no image carries the engine label";
      for (const { imageID } of pod.images) {
        const digest = imageID.match(/sha256:[0-9a-f]{64}/)?.[0];
        if (digest && engineMap.has(digest)) {
          found.add(engineMap.get(digest));
          continue;
        }
        const ref = imageRef(imageID);
        if (!cache.has(ref))
          cache.set(
            ref,
            imageEngine(ref).then(
              (h) => ({ h }),
              (e) => ({ e })
            )
          );
        const got = await cache.get(ref);
        if (got.h) found.add(got.h);
        else if (got.e)
          reason = `cannot read the image's labels: ${String(got.e.message || got.e).split("\n")[0]}`;
      }
      if (found.size === 0) {
        unknown.push({ pod: id, kind: place.kind, reason });
        continue;
      }
      for (const hash of found) {
        engines[hash] ??= { count: 0, pods: [] };
        engines[hash].count++;
        engines[hash].pods.push({ pod: id, kind: place.kind, startTime: pod.startTime });
      }
    }
  }
  const reasons = [];
  if (places.some((p) => p.state === "UNKNOWN"))
    reasons.push("a place could not be listed or lists no pod");
  if (unknown.length) reasons.push(`${unknown.length} pods with no readable engine`);
  if (pods === 0) reasons.push("no consumer pod was enumerated");
  return {
    state: reasons.length ? "UNKNOWN" : "complete",
    reasons,
    pods,
    places,
    engines,
    unknown,
  };
}

class Usage extends Error {}

export function parseCountArgs(args) {
  const opts = { engineMap: new Map(), timeoutS: 60 };
  for (let i = 0; i < args.length; i++) {
    const flag = args[i];
    const value = () => {
      if (i + 1 >= args.length) throw new Usage(`${flag} needs a value`);
      return args[++i];
    };
    if (flag === "--consumers") opts.consumers = JSON.parse(fs.readFileSync(value(), "utf8"));
    else if (flag === "--engine") opts.engine = value();
    else if (flag === "--timeout") {
      opts.timeoutS = Number(value());
      if (!Number.isInteger(opts.timeoutS) || opts.timeoutS < 1)
        throw new Usage("--timeout takes whole seconds");
    } else if (flag === "--engine-map") {
      const [digest, hash] = value().split("=");
      if (!/^sha256:[0-9a-f]{64}$/.test(digest ?? "") || !validEngineHash(hash ?? ""))
        throw new Usage("--engine-map takes sha256:<64 hex>=<engine hash>");
      opts.engineMap.set(digest, hash);
    } else throw new Usage(`unknown argument ${flag}`);
  }
  if (!Array.isArray(opts.consumers) || opts.consumers.length === 0)
    throw new Usage("--consumers names a JSON list of { context, namespace, kind, selector? }");
  for (const p of opts.consumers)
    if (!p.context || !p.namespace || !p.kind)
      throw new Usage("each consumer place needs context, namespace and kind");
  if (opts.engine !== undefined && !validEngineHash(opts.engine))
    throw new Usage("--engine takes a 64-hex engine hash");
  return opts;
}

export async function main(args, env = process.env) {
  let opts;
  try {
    opts = parseCountArgs(args);
  } catch (error) {
    process.stderr.write(`codegraph-base count-engines: ${error.message}\n`);
    return 2;
  }
  const result = await countEngines({
    consumers: opts.consumers,
    engineMap: opts.engineMap,
    listPods: (place) =>
      kubectlPods(place, env.CODEGRAPH_BASES_KUBECTL || "kubectl", opts.timeoutS),
    imageEngine: (ref) => craneEngine(ref, env.CODEGRAPH_BASES_CRANE || "crane"),
  });
  const output = { ...result };
  if (opts.engine)
    output.engine = { hash: opts.engine, count: result.engines[opts.engine]?.count ?? 0 };
  process.stdout.write(`${JSON.stringify(output)}\n`);
  if (result.state !== "complete") return 3;
  return opts.engine && output.engine.count > 0 ? 1 : 0;
}
