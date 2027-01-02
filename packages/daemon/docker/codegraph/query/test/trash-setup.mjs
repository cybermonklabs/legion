// Shared by the tests of removals that must not hold back the service's own work (F12): the store removes through
// trash/ by one rm child process at a time (trash.mjs), never through libuv's thread pool, which also runs every DNS
// lookup, nor by rmSync, which holds the whole process.
import fs from "node:fs";
import http from "node:http";
import path from "node:path";

// The bound of a DNS lookup (each sample), and of a Kubernetes call or a status read (the median), during a removal.
export const BOUND_MS = 200;

// dirs × files empty files under top/legion/d<i>/f<j>, as a checkout's many files.
export function fillTree(top, { dirs = 10, files = 400 } = {}) {
  for (let d = 0; d < dirs; d++) {
    const dir = path.join(top, "legion", `d${d}`);
    fs.mkdirSync(dir, { recursive: true });
    for (let f = 0; f < files; f++) fs.closeSync(fs.openSync(path.join(dir, `f${f}`), "w"));
  }
}

// Leftovers as a process that ended leaves them: checkouts in staging/ (entries × dirs × files empty files) and one
// entry of trash/ whose removal the process did not finish. Returns the number of entries.
export function plantLeftovers(dataRoot, { entries = 24, dirs = 10, files = 400 } = {}) {
  const at = (...parts) => path.join(dataRoot, ...parts);
  for (let e = 0; e < entries; e++) {
    const top =
      e === 0 ? at("trash", "1146927990-old.0a1b") : at("staging", `1146927990-c${e}.x${e}`);
    fillTree(top, { dirs, files });
  }
  return entries;
}

// The Kubernetes API's Job list and GitHub's ls-refs (any token may clone), each answer on a connection it closes.
export async function fakeApis() {
  const pkt = (line) => `${(Buffer.byteLength(line) + 4).toString(16).padStart(4, "0")}${line}`;
  const server = http.createServer((req, res) => {
    req.resume();
    req.on("end", () => {
      res.setHeader("Connection", "close");
      if (
        req.method === "GET" &&
        req.url.startsWith("/apis/batch/v1/namespaces/engineering/jobs?")
      ) {
        res.setHeader("Content-Type", "application/json");
        return res.end('{"items":[]}');
      }
      if (req.method === "POST" && req.url.endsWith(".git/git-upload-pack")) {
        res.setHeader("Content-Type", "application/x-git-upload-pack-result");
        return res.end(`${pkt(`${"a".repeat(40)} HEAD symref-target:refs/heads/main\n`)}0000`);
      }
      res.statusCode = 404;
      res.end();
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const base = `http://localhost:${server.address().port}`;
  // The first fetch in a process costs about 200 ms of its own; it is spent here, before any measure.
  await (await fetch(`${base}/x/y.git/git-upload-pack`, { method: "POST" })).arrayBuffer();
  return { base, close: () => new Promise((resolve) => server.close(resolve)) };
}

export async function timed(fn) {
  const started = performance.now();
  await fn();
  return performance.now() - started;
}

// Starts each probe every 50 ms while busy() holds, none waiting for an earlier one, so a slow answer hides no later
// sample; resolves { name: [{ ms, ok }] } once every probe answered. A probe is ok unless it throws or returns false.
export async function sampleWhile(busy, probes) {
  const samples = Object.fromEntries(Object.keys(probes).map((name) => [name, []]));
  const pending = [];
  for (let i = 0; busy(); i++) {
    for (const [name, probe] of Object.entries(probes)) {
      const started = performance.now();
      pending.push(
        Promise.resolve()
          .then(() => probe(i))
          .then(
            (result) => result !== false,
            () => false
          )
          .then((ok) => samples[name].push({ ms: performance.now() - started, ok }))
      );
    }
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
  await Promise.all(pending);
  return samples;
}

export function summary(samples) {
  const sorted = samples.map((s) => s.ms).sort((a, b) => a - b);
  return `n=${sorted.length} p50=${sorted[sorted.length >> 1]?.toFixed(1)} max=${sorted.at(-1)?.toFixed(1)} ms`;
}
