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
// (read with `crane config`), or --engine-map's entry for its digest. Pending and Running pods count.
//
// In the same pass, the cover list: in each cluster of the places, the Pending and Running pods that carry a place's
// consumer label (its selector), in every namespace. A consumer pod in a namespace that no place of that cluster and
// label names makes the count UNKNOWN, and the output names its cluster and namespace ("outside"). So a place list
// that misses a namespace fails closed when the count runs. A place that lists without error and holds no consumer
// pod counts 0 and is named "<cluster>/<namespace>: listed, 0 consumer pods" ("empty"), when its label's cover list
// was read; a place with no selector, or whose cover list cannot be read, stays UNKNOWN when it holds no pod. A place
// that cannot be listed in time, a cover list that cannot be read, a pod whose engine cannot be read, and a count that
// enumerates no consumer pod at all make the count UNKNOWN, never 0.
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

export async function kubectlLabelled({ context, selector }, kubectl = "kubectl", timeoutS = 60) {
  const args = [
    "--context",
    context,
    "get",
    "pods",
    "--all-namespaces",
    "--selector",
    selector,
    `--request-timeout=${timeoutS}s`,
    "-o",
    `jsonpath=${JSONPATH}`,
  ];
  return parsePodLines(await exec(kubectl, args, (timeoutS + 5) * 1000));
}

// The cover list of each cluster and consumer label of the places: { covers, outside, read }, where read(place) says
// whether the place's label was listed in every namespace of its cluster.
export async function coverLists(consumers, listLabelled) {
  const groups = new Map();
  for (const place of consumers) {
    if (!place.selector) continue;
    const key = `${place.context}\0${place.selector}`;
    if (!groups.has(key))
      groups.set(key, { context: place.context, selector: place.selector, namespaces: new Set() });
    groups.get(key).namespaces.add(place.namespace);
  }
  const covers = [];
  const outside = [];
  const readKeys = new Set();
  for (const [key, { context, selector, namespaces }] of groups) {
    let list;
    try {
      list = await listLabelled({ context, selector });
    } catch (error) {
      covers.push({
        context,
        selector,
        state: "UNKNOWN",
        reason: `cannot list the label in every namespace: ${String(error.message || error).split("\n")[0]}`,
      });
      continue;
    }
    readKeys.add(key);
    const counted = list.filter((p) => COUNTED.has(p.phase));
    covers.push({ context, selector, state: "read", pods: counted.length });
    for (const pod of counted)
      if (!namespaces.has(pod.namespace))
        outside.push({
          pod: `${context}/${pod.namespace}/${pod.name}`,
          cluster: context,
          namespace: pod.namespace,
          selector,
        });
  }
  const read = (place) =>
    Boolean(place.selector) && readKeys.has(`${place.context}\0${place.selector}`);
  return { covers, outside, read };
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

export async function countEngines({
  consumers,
  engineMap = new Map(),
  listPods,
  listLabelled,
  imageEngine,
}) {
  const places = [];
  const engines = {};
  const unknown = [];
  const cache = new Map();
  let pods = 0;
  const listed = [];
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
    listed.push({ place, list });
  }
  const { covers, outside, read } = await coverLists(consumers, listLabelled);
  const empty = [];
  for (const { place, list } of listed) {
    const counted = list.filter((p) => COUNTED.has(p.phase));
    if (counted.length === 0) {
      if (read(place)) {
        const line = `${place.context}/${place.namespace}: listed, 0 consumer pods`;
        empty.push(line);
        places.push({ ...place, state: "empty", pods: 0, reason: line });
      } else
        places.push({
          ...place,
          state: "UNKNOWN",
          pods: 0,
          reason:
            "the place lists no Pending or Running pod, and no list of its consumer label in every namespace guards it",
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
    reasons.push("a place could not be listed, or lists no pod with no cover list to guard it");
  for (const c of covers.filter((x) => x.state === "UNKNOWN"))
    reasons.push(
      `the cover list of ${c.selector} in every namespace of ${c.context} could not be read`
    );
  const strays = new Map();
  for (const o of outside)
    strays.set(`${o.cluster}/${o.namespace}`, (strays.get(`${o.cluster}/${o.namespace}`) ?? 0) + 1);
  for (const [where, n] of strays)
    reasons.push(`consumer pods outside the places: ${where} (${n})`);
  if (unknown.length) reasons.push(`${unknown.length} pods with no readable engine`);
  if (pods === 0) reasons.push("no consumer pod was enumerated");
  return {
    state: reasons.length ? "UNKNOWN" : "complete",
    reasons,
    pods,
    places,
    empty,
    covers,
    outside,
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
    } else throw new Usage(`unknown argument at position ${i + 1}`);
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
    listLabelled: (group) =>
      kubectlLabelled(group, env.CODEGRAPH_BASES_KUBECTL || "kubectl", opts.timeoutS),
    imageEngine: (ref) => craneEngine(ref, env.CODEGRAPH_BASES_CRANE || "crane"),
  });
  const output = { ...result };
  if (opts.engine)
    output.engine = { hash: opts.engine, count: result.engines[opts.engine]?.count ?? 0 };
  process.stdout.write(`${JSON.stringify(output)}\n`);
  if (result.state !== "complete") return 3;
  return opts.engine && output.engine.count > 0 ? 1 : 0;
}
