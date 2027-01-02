// deploy/deploy.sh: its code archive is a function of the commit alone (the same commit gives the same SHA-256, which
// the server and each build Job compare), and its live-pod lookup prints nothing and succeeds while no server pod runs
// (under `set -e` a failed lookup would end the deploy). The test runs the script's own one-line functions.
import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { GIT_ENV, QUERY_DIR, git, tmpdir, write } from "./helpers.mjs";

const DEPLOY = path.join(QUERY_DIR, "deploy", "deploy.sh");
const QUERY_PATH = "packages/daemon/docker/codegraph/query";
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Runs the named one-line functions of deploy.sh (with the variables they read), then script, in bash; resolves
// { status, stdout (Buffer), stderr }. Asynchronous: kubectl may talk to a fake API server of this process.
function runFunctions(names, script, env = {}) {
  const prelude = [
    "set -euo pipefail",
    `QUERY_PATH=${QUERY_PATH} CONTEXT=theorem-us-central1 NAMESPACE=engineering SELECTOR=batch.kubernetes.io/job-name=codegraph-query`,
    `eval "$(grep -E '^(${names.join("|")})\\(\\) ' "$DEPLOY")"`,
    ...names.map((n) => `declare -F ${n} > /dev/null || { echo "deploy.sh has no one-line function ${n}" >&2; exit 90; }`),
  ].join("\n");
  return new Promise((resolve) => {
    const child = spawn("bash", ["-c", `${prelude}\n${script}`], { env: { ...GIT_ENV, ...env, DEPLOY } });
    const out = [];
    const err = [];
    child.stdout.on("data", (c) => out.push(c));
    child.stderr.on("data", (c) => err.push(c));
    child.on("close", (status) => resolve({ status, stdout: Buffer.concat(out), stderr: Buffer.concat(err).toString() }));
  });
}

test("the code archive of one commit has one SHA-256, whenever it is made", async () => {
  const repo = tmpdir("cgq-deploy-repo.");
  git(repo, "init", "--quiet", "--initial-branch=main", "--template=");
  write(repo, { [`${QUERY_PATH}/src/main.mjs`]: "export {};\n", [`${QUERY_PATH}/deploy/deploy.sh`]: "#!/bin/sh\n", "README": "x\n" });
  git(repo, "add", "-A");
  git(repo, "commit", "--quiet", "-m", "c");
  const commit = git(repo, "rev-parse", "HEAD");
  const archive = async () => {
    const r = await runFunctions(["code_archive"], 'code_archive "$REPO" "$COMMIT"', { REPO: repo, COMMIT: commit });
    assert.equal(r.status, 0, r.stderr);
    return r.stdout;
  };
  const first = await archive();
  await sleep(1100); // tar times have 1 s resolution
  const second = await archive();
  const sha = (b) => execFileSync("sha256sum", { input: b }).toString().split(" ")[0];
  assert.equal(sha(second), sha(first), "the same commit gave two archives");
  const listing = execFileSync("tar", ["-tz"], { input: first }).toString().split("\n").filter(Boolean).sort();
  assert.deepEqual(listing.filter((e) => !e.endsWith("/")), ["deploy/deploy.sh", "src/main.mjs"]);
});

// The Kubernetes API's discovery and pod list, enough for kubectl get pods.
async function fakePodApi(pods) {
  const server = http.createServer((req, res) => {
    const u = new URL(req.url, "http://x");
    const send = (v) => {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify(v));
    };
    if (u.pathname === "/api") return send({ kind: "APIVersions", versions: ["v1"], serverAddressByClientCIDRs: [{ clientCIDR: "0.0.0.0/0", serverAddress: "127.0.0.1" }] });
    if (u.pathname === "/apis") return send({ kind: "APIGroupList", apiVersion: "v1", groups: [] });
    if (u.pathname === "/api/v1")
      return send({ kind: "APIResourceList", groupVersion: "v1", resources: [{ name: "pods", singularName: "pod", namespaced: true, kind: "Pod", verbs: ["get", "list"] }] });
    if (u.pathname === "/api/v1/namespaces/engineering/pods")
      return send({ kind: "PodList", apiVersion: "v1", metadata: {}, items: pods.map((name) => ({ metadata: { name, namespace: "engineering" }, status: { phase: "Running" } })) });
    res.writeHead(404).end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return { url: `http://127.0.0.1:${server.address().port}`, close: () => new Promise((resolve) => server.close(resolve)) };
}

const kubectl = spawnSync("kubectl", ["version", "--client"], { stdio: "ignore" }).status === 0;

test("live_pod prints nothing and succeeds while no server pod runs, else the first pod's name", { skip: !kubectl && "no kubectl on PATH" }, async () => {
  for (const [pods, want] of [
    [[], ""],
    [["codegraph-query-abcde", "codegraph-query-fghij"], "codegraph-query-abcde"],
  ]) {
    const api = await fakePodApi(pods);
    try {
      const home = tmpdir("cgq-kube-home.");
      const config = path.join(home, "config");
      fs.writeFileSync(
        config,
        `apiVersion: v1\nkind: Config\nclusters: [{name: fake, cluster: {server: "${api.url}"}}]\nusers: [{name: u, user: {token: t}}]\ncontexts: [{name: theorem-us-central1, context: {cluster: fake, user: u}}]\ncurrent-context: theorem-us-central1\n`,
      );
      const r = await runFunctions(["kc", "live_pod"], 'pod=$(live_pod); printf "%s" "$pod"', { KUBECONFIG: config, HOME: home });
      assert.equal(r.stderr, "", `no error output with ${pods.length} pods`);
      assert.equal(r.status, 0);
      assert.equal(r.stdout.toString(), want);
    } finally {
      await api.close();
    }
  }
});
