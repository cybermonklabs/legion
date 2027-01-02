// deploy/deploy.sh: its code archive is a function of the commit alone (the same commit gives the same SHA-256, which
// the server and each build Job compare), and its live-pod lookup prints nothing and succeeds while no server pod runs
// (under `set -e` a failed lookup would end the deploy). The test runs the script's own one-line functions.
import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { GIT_ENV, git, QUERY_DIR, tmpdir, write } from "./helpers.mjs";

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
    ...names.map(
      (n) =>
        `declare -F ${n} > /dev/null || { echo "deploy.sh has no one-line function ${n}" >&2; exit 90; }`
    ),
  ].join("\n");
  return new Promise((resolve) => {
    const child = spawn("bash", ["-c", `${prelude}\n${script}`], {
      env: { ...GIT_ENV, ...env, DEPLOY },
    });
    const out = [];
    const err = [];
    child.stdout.on("data", (c) => out.push(c));
    child.stderr.on("data", (c) => err.push(c));
    child.on("close", (status) =>
      resolve({ status, stdout: Buffer.concat(out), stderr: Buffer.concat(err).toString() })
    );
  });
}

test("the code archive of one commit has one SHA-256, whenever it is made", async () => {
  const repo = tmpdir("cgq-deploy-repo.");
  git(repo, "init", "--quiet", "--initial-branch=main", "--template=");
  write(repo, {
    [`${QUERY_PATH}/src/main.mjs`]: "export {};\n",
    [`${QUERY_PATH}/deploy/deploy.sh`]: "#!/bin/sh\n",
    README: "x\n",
  });
  git(repo, "add", "-A");
  git(repo, "commit", "--quiet", "-m", "c");
  const commit = git(repo, "rev-parse", "HEAD");
  const archive = async () => {
    const r = await runFunctions(["code_archive"], 'code_archive "$REPO" "$COMMIT"', {
      REPO: repo,
      COMMIT: commit,
    });
    assert.equal(r.status, 0, r.stderr);
    return r.stdout;
  };
  const first = await archive();
  await sleep(1100); // tar times have 1 s resolution
  const second = await archive();
  const sha = (b) => execFileSync("sha256sum", { input: b }).toString().split(" ")[0];
  assert.equal(sha(second), sha(first), "the same commit gave two archives");
  const listing = execFileSync("tar", ["-tz"], { input: first })
    .toString()
    .split("\n")
    .filter(Boolean)
    .sort();
  assert.deepEqual(
    listing.filter((e) => !e.endsWith("/")),
    ["deploy/deploy.sh", "src/main.mjs"]
  );
});

// The Kubernetes API's discovery and pod list, enough for kubectl get pods.
async function fakePodApi(pods) {
  const server = http.createServer((req, res) => {
    const u = new URL(req.url, "http://x");
    const send = (v) => {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify(v));
    };
    if (u.pathname === "/api")
      return send({
        kind: "APIVersions",
        versions: ["v1"],
        serverAddressByClientCIDRs: [{ clientCIDR: "0.0.0.0/0", serverAddress: "127.0.0.1" }],
      });
    if (u.pathname === "/apis") return send({ kind: "APIGroupList", apiVersion: "v1", groups: [] });
    if (u.pathname === "/api/v1")
      return send({
        kind: "APIResourceList",
        groupVersion: "v1",
        resources: [
          {
            name: "pods",
            singularName: "pod",
            namespaced: true,
            kind: "Pod",
            verbs: ["get", "list"],
          },
        ],
      });
    if (u.pathname === "/api/v1/namespaces/engineering/pods")
      return send({
        kind: "PodList",
        apiVersion: "v1",
        metadata: {},
        items: pods.map((name) => ({
          metadata: { name, namespace: "engineering" },
          status: { phase: "Running" },
        })),
      });
    res.writeHead(404).end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

const kubectl = spawnSync("kubectl", ["version", "--client"], { stdio: "ignore" }).status === 0;

test("live_pod prints nothing and succeeds while no server pod runs, else the first pod's name", {
  skip: !kubectl && "no kubectl on PATH",
}, async () => {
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
        `apiVersion: v1\nkind: Config\nclusters: [{name: fake, cluster: {server: "${api.url}"}}]\nusers: [{name: u, user: {token: t}}]\ncontexts: [{name: theorem-us-central1, context: {cluster: fake, user: u}}]\ncurrent-context: theorem-us-central1\n`
      );
      const r = await runFunctions(["kc", "live_pod"], 'pod=$(live_pod); printf "%s" "$pod"', {
        KUBECONFIG: config,
        HOME: home,
      });
      assert.equal(r.stderr, "", `no error output with ${pods.length} pods`);
      assert.equal(r.status, 0);
      assert.equal(r.stdout.toString(), want);
    } finally {
      await api.close();
    }
  }
});

// D5: a Job's pod template cannot change in place, so a deploy that keeps the Job must not keep a template that differs
// from server-job.yaml in any field (an env entry, a volume), not only the image or the entry.
test("a server-job.yaml change in any field replaces the Job; the same template updates it in place", async () => {
  const dir = tmpdir("cgq-deploy-template.");
  const template = path.join(dir, "server-job.yaml");
  const original = fs.readFileSync(path.join(QUERY_DIR, "deploy", "server-job.yaml"), "utf8");
  const image = "example.invalid/worker@sha256:" + "a".repeat(64);
  const entry = "/opt/codegraph-query/src/main.mjs";
  const render = async (text) => {
    fs.writeFileSync(template, text);
    const r = await runFunctions(
      ["template_sha", "render_job"],
      `s=$(template_sha "$T" "$I" "$E"); printf '%s\\n' "$s"; render_job "$T" "$I" "$E" "$s"`,
      { T: template, I: image, E: entry }
    );
    assert.equal(r.status, 0, r.stderr);
    const [sha, ...rest] = r.stdout.toString().split("\n");
    return { sha, yaml: rest.join("\n") };
  };
  const first = await render(original);
  assert.match(first.sha, /^[0-9a-f]{64}$/);
  assert.equal((await render(original)).sha, first.sha, "one template gives one SHA-256");
  assert.doesNotMatch(first.yaml, /@[A-Z_0-9]*@/, "the rendered Job has a field left unfilled");
  assert.ok(
    first.yaml.includes(`codegraph-query/template-sha256: "${first.sha}"`),
    "the Job carries its template's SHA-256"
  );
  assert.ok(first.yaml.includes(image) && first.yaml.includes(entry));
  const edited = original.replace(
    "            - {name: CODEGRAPH_QUERY_KUBE_API,",
    "            - {name: CODEGRAPH_QUERY_EXTRA, value: x}\n            - {name: CODEGRAPH_QUERY_KUBE_API,"
  );
  assert.notEqual(edited, original, "the test's edit did not apply");
  const second = await render(edited);
  assert.notEqual(
    second.sha,
    first.sha,
    "an env entry added to server-job.yaml left its SHA-256 unchanged"
  );

  const want = `${image} ${entry} ${first.sha}`;
  const action = async (job, live, failed) => {
    const r = await runFunctions(["job_action"], 'job_action "$J" "$L" "$F" "$W"', {
      J: job,
      L: live,
      F: failed,
      W: want,
    });
    assert.equal(r.status, 0, r.stderr);
    return r.stdout.toString().trim();
  };
  assert.equal(await action("", "", ""), "create");
  assert.equal(await action("codegraph-query", want, ""), "update");
  assert.match(
    await action("codegraph-query", `${image} ${entry} ${second.sha}`, ""),
    /^replace: /,
    "a Job of another template was kept"
  );
  assert.match(
    await action("codegraph-query", `${image} ${entry} `, ""),
    /^replace: /,
    "a Job without a template SHA-256 (deployed before D5) was kept"
  );
  assert.match(
    await action("codegraph-query", `other@sha256:${"b".repeat(64)} ${entry} ${first.sha}`, ""),
    /^replace: /,
    "a Job of another image was kept"
  );
  assert.match(
    await action("codegraph-query", want, "True"),
    /^replace: /,
    "a failed Job was kept"
  );
});

// A test-only or docs-only commit changes the archive's SHA-256 but not the files the server and its build Jobs run
// (src/): such a deploy keeps the ConfigMap and the running server, so no in-flight build is killed.
test("a docs-only change keeps the live code and the server; a src/ change updates and restarts them", async () => {
  const repo = tmpdir("cgq-deploy-tree.");
  git(repo, "init", "--quiet", "--initial-branch=main", "--template=");
  const commit = (files) => {
    write(repo, files);
    git(repo, "add", "-A");
    git(repo, "commit", "--quiet", "-m", "c");
    return git(repo, "rev-parse", "HEAD");
  };
  const c1 = commit({
    [`${QUERY_PATH}/src/main.mjs`]: "export {};\n",
    [`${QUERY_PATH}/test/a.test.mjs`]: "1\n",
    [`${QUERY_PATH}/deploy/README.md`]: "a\n",
  });
  const docs = commit({
    [`${QUERY_PATH}/test/a.test.mjs`]: "2\n",
    [`${QUERY_PATH}/deploy/README.md`]: "b\n",
  });
  const code = commit({ [`${QUERY_PATH}/src/main.mjs`]: "export const x = 1;\n" });
  const run = async (names, script, env) => {
    const r = await runFunctions(names, script, { REPO: repo, ...env });
    assert.equal(r.status, 0, r.stderr);
    return r.stdout.toString().trim();
  };
  const tree = (c) => run(["served_tree"], 'served_tree "$REPO" "$C"', { C: c });
  const sha = async (c) =>
    execFileSync("sha256sum", {
      input: (
        await runFunctions(["code_archive"], 'code_archive "$REPO" "$C"', { REPO: repo, C: c })
      ).stdout,
    })
      .toString()
      .split(" ")[0];
  assert.notEqual(
    await sha(docs),
    await sha(c1),
    "the docs-only commit's archive differs, so the SHA-256 alone would restart the server"
  );
  const [t1, tDocs, tCode] = [await tree(c1), await tree(docs), await tree(code)];
  assert.match(t1, /^[0-9a-f]{40}$/);
  const action = (liveTree, newTree, liveSha, runningSha) =>
    run(["code_action"], 'code_action "$A" "$B" "$C" "$D"', {
      A: liveTree,
      B: newTree,
      C: liveSha,
      D: runningSha,
    });
  assert.equal(
    await action(t1, tDocs, "s1", "s1"),
    "keep",
    "a docs-only change restarted the server"
  );
  assert.equal(await action(t1, tCode, "s1", "s1"), "update", "a src/ change kept the old code");
  assert.equal(
    await action("", tDocs, "s1", "s1"),
    "update",
    "a ConfigMap without a recorded tree was kept"
  );
  assert.equal(
    await action(t1, tDocs, "s1", "s0"),
    "update",
    "a server not yet on the ConfigMap's code was kept"
  );
});
