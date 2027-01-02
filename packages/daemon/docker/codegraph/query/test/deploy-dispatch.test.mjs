// deploy/dispatch/deploy-dispatch.sh: it takes only an internal (RFC 1918) address of the load balancer for the
// forwarder, so a load balancer that came out external stops the deploy; and it fills the forwarder's one placeholder.
// The test runs the script's own one-line functions, and the script itself for the cases that change nothing.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { QUERY_DIR, tmpdir } from "./helpers.mjs";

const SCRIPT = path.join(QUERY_DIR, "deploy", "dispatch", "deploy-dispatch.sh");
const FORWARDER = path.join(QUERY_DIR, "deploy", "dispatch", "forwarder.yaml");

// Runs the named one-line functions of deploy-dispatch.sh, then script, in bash.
function runFunctions(names, script, env = {}) {
  const prelude = [
    "set -euo pipefail",
    `eval "$(grep -E '^(${names.join("|")})\\(\\) ' "$SCRIPT")"`,
    ...names.map(
      (n) =>
        `declare -F ${n} > /dev/null || { echo "deploy-dispatch.sh has no one-line function ${n}" >&2; exit 90; }`
    ),
  ].join("\n");
  return spawnSync("bash", ["-c", `${prelude}\n${script}`], {
    env: { PATH: process.env.PATH, ...env, SCRIPT },
    encoding: "utf8",
  });
}

test("only an RFC 1918 IPv4 address passes as the load balancer's", () => {
  const internal = ["10.112.2.54", "10.0.0.0", "172.16.0.1", "172.31.255.255", "192.168.0.1"];
  const other = [
    "34.118.224.5",
    "35.230.105.90",
    "172.15.0.1",
    "172.32.0.1",
    "192.169.0.1",
    "10.256.0.1",
    "10.1.2",
    "1.2.3.4.5",
    "",
    "fd00::1",
    "10.1.2.3 ",
  ];
  const lines = [...internal, ...other].map(
    (a) => `if lb_address_ok ${JSON.stringify(a)}; then echo ok; else echo no; fi`
  );
  const r = runFunctions(["lb_address_ok"], lines.join("\n"));
  assert.equal(r.status, 0, r.stderr);
  assert.deepEqual(r.stdout.trim().split("\n"), [
    ...internal.map(() => "ok"),
    ...other.map(() => "no"),
  ]);
});

test("the forwarder's rendering fills its placeholders (the upstream address, its own SHA-256) and leaves none", () => {
  assert.equal(
    fs
      .readFileSync(FORWARDER, "utf8")
      .match(/@[A-Z_0-9]*@/g)
      ?.join(),
    "@FORWARDER_SHA256@,@UPSTREAM@"
  );
  const r = runFunctions(["render_forwarder"], 'render_forwarder "$FORWARDER" 10.112.2.54:8080', {
    FORWARDER,
  });
  assert.equal(r.status, 0, r.stderr);
  assert.doesNotMatch(r.stdout, /@[A-Z_0-9]*@/);
  assert.match(r.stdout, /- name: UPSTREAM\n\s+value: "10\.112\.2\.54:8080"/);
});

// HAProxy reads haproxy.cfg only as it starts: a new configuration must roll the forwarder's pods.
test("a change of haproxy.cfg changes the forwarder pods' template, so the Deployment rolls", () => {
  const edited = path.join(tmpdir("cgq-forwarder."), "forwarder.yaml");
  const original = fs.readFileSync(FORWARDER, "utf8");
  fs.writeFileSync(edited, original.replace("timeout connect 10s", "timeout connect 5s"));
  assert.notEqual(fs.readFileSync(edited, "utf8"), original, "the test's edit did not apply");
  const annotation = (file, upstream) => {
    const r = runFunctions(["render_forwarder"], `render_forwarder "$F" ${upstream}`, { F: file });
    assert.equal(r.status, 0, r.stderr);
    return r.stdout.match(/codegraph-query\/forwarder-sha256: "([0-9a-f]{64})"/)?.[1];
  };
  const first = annotation(FORWARDER, "10.112.2.54:8080");
  assert.ok(first, "the pod template carries no forwarder SHA-256");
  assert.equal(annotation(FORWARDER, "10.112.2.54:8080"), first, "one rendering gives one SHA-256");
  assert.notEqual(
    annotation(edited, "10.112.2.54:8080"),
    first,
    "a haproxy.cfg change left the pod template as it was"
  );
  assert.notEqual(
    annotation(FORWARDER, "10.112.2.55:8080"),
    first,
    "a new upstream address left the pod template as it was"
  );
});

test("with no dispatch context, or the server's own cluster as it, the script changes nothing", () => {
  // A PATH with bash and dirname alone: a kubectl call would fail the run.
  const bin = tmpdir("cgq-deploy-dispatch-bin.");
  for (const tool of ["bash", "dirname"])
    fs.symlinkSync(
      execFileSync("bash", ["-c", `command -v ${tool}`], { encoding: "utf8" }).trim(),
      path.join(bin, tool)
    );
  const cases = [
    { CODEGRAPH_QUERY_DISPATCH_CONTEXT: "" },
    { CODEGRAPH_QUERY_CONTEXT: "dispatch", CODEGRAPH_QUERY_DISPATCH_CONTEXT: "dispatch" },
  ];
  for (const env of cases) {
    const r = spawnSync(path.join(bin, "bash"), [SCRIPT], {
      env: { PATH: bin, ...env },
      encoding: "utf8",
    });
    assert.equal(r.status, 0, r.stderr);
    assert.match(r.stderr, /nothing to do/);
  }
});
