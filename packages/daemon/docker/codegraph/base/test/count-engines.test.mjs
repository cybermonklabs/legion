// c-r32's tool arms: the count of running consumers by engine, against a fake kubectl and a fake crane. A population
// with one known E1 pod shows 1; a count that reads no pod, a place it cannot list, or a pod whose engine it cannot
// read is UNKNOWN, never 0; the removal check for an engine passes only at 0 with nothing UNKNOWN.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { ENGINE_LABEL } from "../lib/count-engines.mjs";
import { env, run, tmpdir } from "./helpers.mjs";

const E1 = "1".repeat(64);
const E2 = "2".repeat(64);
const D1 = `sha256:${"a".repeat(64)}`;
const D2 = `sha256:${"b".repeat(64)}`;
const D3 = `sha256:${"c".repeat(64)}`;
const SIDECAR = `sha256:${"d".repeat(64)}`;

// A fake kubectl that prints <dir>/<context>__<namespace>.tsv for `get pods` (and fails for a place with no file),
// logging its arguments; and a fake crane that prints <dir>/<digest>.json.
function fakes() {
  const dir = tmpdir("cgb-kube.");
  const log = path.join(dir, "kubectl.log");
  const kubectl = path.join(dir, "kubectl");
  fs.writeFileSync(
    kubectl,
    `#!/usr/bin/env node
const fs = require("fs"), path = require("path");
const a = process.argv.slice(2);
fs.appendFileSync(${JSON.stringify(log)}, JSON.stringify(a) + "\\n");
const ctx = a[a.indexOf("--context") + 1], ns = a[a.indexOf("--namespace") + 1];
const file = path.join(${JSON.stringify(dir)}, ctx + "__" + ns + ".tsv");
if (fs.existsSync(file + ".hang")) { setTimeout(() => {}, 60000); return; }
if (!fs.existsSync(file)) { console.error("Error from server (Forbidden): pods is forbidden"); process.exit(1); }
process.stdout.write(fs.readFileSync(file, "utf8"));
`,
    { mode: 0o755 }
  );
  const crane = path.join(dir, "crane");
  fs.writeFileSync(
    crane,
    `#!/usr/bin/env node
const fs = require("fs"), path = require("path");
const digest = (process.argv[3].match(/sha256:[0-9a-f]{64}/) || [""])[0];
const file = path.join(${JSON.stringify(dir)}, digest + ".json");
if (!fs.existsSync(file)) { console.error("MANIFEST_UNKNOWN"); process.exit(1); }
process.stdout.write(fs.readFileSync(file, "utf8"));
`,
    { mode: 0o755 }
  );
  const image = (digest, hash) =>
    fs.writeFileSync(
      path.join(dir, `${digest}.json`),
      JSON.stringify({ config: { Labels: hash ? { [ENGINE_LABEL]: hash } : { other: "x" } } })
    );
  image(D1, E1);
  image(D2, E2);
  image(SIDECAR, null);
  const pods = (context, namespace, rows) =>
    fs.writeFileSync(
      path.join(dir, `${context}__${namespace}.tsv`),
      rows
        .map(([name, phase, digests]) =>
          [
            namespace,
            name,
            phase,
            "2027-01-02T05:00:00Z",
            digests.map((d, i) => `c${i}=docker-pullable://ghcr.io/x/y@${d},`).join(""),
            '{"app":"x"}',
          ].join("\t")
        )
        .join("\n") + (rows.length ? "\n" : "")
    );
  const consumers = path.join(dir, "consumers.json");
  fs.writeFileSync(
    consumers,
    JSON.stringify([
      { context: "issue-cluster", namespace: "legion", kind: "legion-issue" },
      { context: "session-cluster", namespace: "agent-sessions", kind: "session" },
      { context: "grade-cluster", namespace: "agent-sessions", kind: "session-job" },
    ])
  );
  const e = { ...env(), CODEGRAPH_BASES_KUBECTL: kubectl, CODEGRAPH_BASES_CRANE: crane };
  return { dir, log, pods, consumers, e };
}

function count(f, extra = []) {
  return run(["count-engines", "--consumers", f.consumers, ...extra], f.e);
}

test("a population with one known E1 pod counts 1 on E1", () => {
  const f = fakes();
  f.pods("issue-cluster", "legion", [["p1", "Running", [D1, SIDECAR]]]);
  f.pods("session-cluster", "agent-sessions", [
    ["s1", "Running", [D2]],
    ["done", "Succeeded", [D1]],
  ]);
  f.pods("grade-cluster", "agent-sessions", [["j1", "Pending", [D2]]]);
  const r = count(f);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  assert.equal(r.json.state, "complete");
  assert.equal(r.json.engines[E1].count, 1);
  assert.equal(r.json.engines[E1].pods[0].pod, "issue-cluster/legion/p1");
  assert.equal(
    r.json.engines[E2].count,
    2,
    "a pending session job pod counts, a finished pod does not"
  );
  assert.equal(r.json.pods, 3);
});

test("a count that reads no pod prints UNKNOWN, never 0", () => {
  const f = fakes();
  for (const [c, n] of [
    ["issue-cluster", "legion"],
    ["session-cluster", "agent-sessions"],
    ["grade-cluster", "agent-sessions"],
  ])
    f.pods(c, n, []);
  const r = count(f, ["--engine", E1]);
  assert.equal(r.code, 3);
  assert.equal(r.json.state, "UNKNOWN");
  assert.ok(r.json.reasons.includes("no consumer pod was enumerated"), r.stdout);
});

test("a place that lists no pod, or does not answer within --timeout, is UNKNOWN and named", () => {
  const f = fakes();
  f.pods("issue-cluster", "legion", [["p1", "Running", [D2]]]);
  f.pods("session-cluster", "agent-sessions", [
    ["s1", "Running", [D2]],
    ["done", "Succeeded", [D1]],
  ]);
  f.pods("grade-cluster", "agent-sessions", []);
  const empty = count(f, ["--engine", E1]);
  assert.equal(empty.code, 3, empty.stdout);
  const grade = empty.json.places.find((p) => p.context === "grade-cluster");
  assert.deepEqual(
    [grade.state, grade.reason],
    ["UNKNOWN", "the place lists no Pending or Running pod"]
  );
  f.pods("grade-cluster", "agent-sessions", [["j1", "Running", [D2]]]);
  fs.writeFileSync(path.join(f.dir, "session-cluster__agent-sessions.tsv.hang"), "");
  const hung = count(f, ["--engine", E1, "--timeout", "1"]);
  assert.equal(hung.code, 3, hung.stdout);
  const session = hung.json.places.find((p) => p.context === "session-cluster");
  assert.equal(session.state, "UNKNOWN");
  assert.match(session.reason, /timed out after 6 s/);
});

test("a place that cannot be listed makes the count UNKNOWN, and names the place", () => {
  const f = fakes();
  f.pods("issue-cluster", "legion", [["p1", "Running", [D2]]]);
  f.pods("session-cluster", "agent-sessions", [["s1", "Running", [D2]]]);
  const r = count(f, ["--engine", E1]);
  assert.equal(r.code, 3);
  const place = r.json.places.find((p) => p.context === "grade-cluster");
  assert.equal(place.state, "UNKNOWN");
  assert.match(place.reason, /Forbidden/);
});

test("a pod whose image carries no engine label is UNKNOWN until an engine map names its digest", () => {
  const f = fakes();
  f.pods("issue-cluster", "legion", [["old", "Running", [D3]]]);
  f.pods("session-cluster", "agent-sessions", [["s1", "Running", [D2]]]);
  f.pods("grade-cluster", "agent-sessions", [["nolabel", "Running", [SIDECAR]]]);
  const r = count(f);
  assert.equal(r.code, 3);
  assert.deepEqual(r.json.unknown.map((u) => u.pod).sort(), [
    "grade-cluster/agent-sessions/nolabel",
    "issue-cluster/legion/old",
  ]);
  const mapped = count(f, ["--engine-map", `${D3}=${E1}`, "--engine-map", `${SIDECAR}=${E2}`]);
  assert.equal(mapped.code, 0, mapped.stdout);
  assert.equal(mapped.json.engines[E1].count, 1);
});

test("the removal check of E1 fails while an E1 pod runs and passes once a complete count shows none", () => {
  const f = fakes();
  f.pods("issue-cluster", "legion", [["p1", "Running", [D1]]]);
  f.pods("session-cluster", "agent-sessions", [["p2", "Running", [D2]]]);
  f.pods("grade-cluster", "agent-sessions", [["j2", "Running", [D2]]]);
  const held = count(f, ["--engine", E1]);
  assert.equal(held.code, 1);
  assert.equal(held.json.engine.count, 1);
  f.pods("issue-cluster", "legion", [["p3", "Running", [D2]]]);
  const gone = count(f, ["--engine", E1]);
  assert.equal(gone.code, 0, gone.stdout);
  assert.equal(gone.json.engine.count, 0);
});

test("the pod list reads name, phase, start time, labels and image IDs only, never the environment", () => {
  const f = fakes();
  f.pods("issue-cluster", "legion", [["p1", "Running", [D1]]]);
  count(f);
  const calls = fs
    .readFileSync(f.log, "utf8")
    .trim()
    .split("\n")
    .map((l) => JSON.parse(l));
  assert.equal(calls.length, 3);
  for (const args of calls) {
    const output = args[args.indexOf("-o") + 1];
    assert.match(output, /^jsonpath=/);
    assert.doesNotMatch(output, /env|spec/);
  }
});
