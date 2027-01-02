// deploy/deploy.sh, run whole against a fake kubectl: the ConfigMap codegraph-query-code is applied whenever it holds
// another archive than the chosen one, whether or not the server's container needs a restart (an interrupted deploy can
// leave the server on the new code and the ConfigMap on another, and each new build Job and the server's next start
// read the ConfigMap); the server restarts when the build token source it reports running with differs from env,
// whatever the mount holds; and the deploy reports success only once the server pod both mounts and runs the chosen
// archive and build token source. The fake kubectl keeps its objects in files and logs each change; a `sleep` (a wait
// that did not end at once) ends the shell that called it (deploy.sh, or the subshell of its wait_ready, where `set -e`
// does not hold), so a deploy that would wait for a mount or a source that never changes fails fast.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { describe, test } from "node:test";
import { GIT_ENV, git, QUERY_DIR, tmpdir, write } from "./helpers.mjs";

const DEPLOY = path.join(QUERY_DIR, "deploy", "deploy.sh");
const QUERY_PATH = "packages/daemon/docker/codegraph/query";
const IMAGE = `example.invalid/worker@sha256:${"a".repeat(64)}`;
const ENTRY = "/opt/codegraph-query/src/main.mjs";
const POD = "codegraph-query-abcde";

// The fake kubectl (test/fake-kubectl.sh): its objects are files, and it logs each ConfigMap apply and restart.
const FAKE_KUBECTL = path.join(QUERY_DIR, "test", "fake-kubectl.sh");

const FAKE_SLEEP = `#!/usr/bin/env bash
printf 'SLEEP %s\\n' "$*" >> "$FAKE_KUBE/log"
kill -TERM "$PPID"
exit 1
`;

// Runs the named one-line functions of deploy.sh, then script; resolves stdout (trimmed).
function functions(names, script, env) {
  const prelude = [
    "set -euo pipefail",
    `QUERY_PATH=${QUERY_PATH}`,
    `eval "$(grep -E '^(${names.join("|")})\\(\\) ' "$DEPLOY")"`,
  ].join("\n");
  return run("bash", ["-c", `${prelude}\n${script}`], { ...GIT_ENV, ...env, DEPLOY }).then((r) => {
    assert.equal(r.status, 0, r.stderr);
    return r.stdout.trim();
  });
}

function run(cmd, args, env) {
  return new Promise((resolve) => {
    const child = spawn(cmd, args, { env });
    const out = [];
    const err = [];
    child.stdout.on("data", (c) => out.push(c));
    child.stderr.on("data", (c) => err.push(c));
    child.on("close", (status) =>
      resolve({
        status,
        stdout: Buffer.concat(out).toString(),
        stderr: Buffer.concat(err).toString(),
      })
    );
  });
}

// One legion-shaped repository: c1 (src v1), c2 (src v2), c3 (c2 with a docs change: the same src/ tree).
async function fixture() {
  const repo = tmpdir("cgq-deploy-cm-repo.");
  git(repo, "init", "--quiet", "--initial-branch=main", "--template=");
  const commit = (files) => {
    write(repo, files);
    git(repo, "add", "-A");
    git(repo, "commit", "--quiet", "-m", "c");
    return git(repo, "rev-parse", "HEAD");
  };
  const c1 = commit({
    [`${QUERY_PATH}/src/main.mjs`]: "export {};\n",
    [`${QUERY_PATH}/deploy/README.md`]: "a\n",
  });
  const c2 = commit({ [`${QUERY_PATH}/src/main.mjs`]: "export const v = 2;\n" });
  const c3 = commit({ [`${QUERY_PATH}/deploy/README.md`]: "b\n" });
  // Each commit's served tree and archive SHA-256, by deploy.sh's own functions, in one bash run.
  const out = await functions(
    ["served_tree", "code_archive", "template_sha"],
    'template_sha "$T" "$I" "$E"; for c in $CS; do printf "%s %s %s\\n" "$c" "$(served_tree "$REPO" "$c")" "$(code_archive "$REPO" "$c" | sha256sum | cut -d" " -f1)"; done',
    {
      REPO: repo,
      CS: `${c1} ${c2} ${c3}`,
      T: path.join(QUERY_DIR, "deploy", "server-job.yaml"),
      I: IMAGE,
      E: ENTRY,
    }
  );
  const [template, ...rows] = out.split("\n");
  const [i1, i2, i3] = rows.map((row) => {
    const [commit, tree, sha] = row.split(" ");
    return { commit, tree, sha };
  });
  assert.deepEqual([i1.commit, i2.commit, i3.commit], [c1, c2, c3]);
  assert.equal(i2.tree, i3.tree, "the docs-only commit changed the served tree");
  assert.notEqual(i2.sha, i3.sha, "the docs-only commit left the archive as it was");
  return { repo, template, c1: i1, c2: i2, c3: i3 };
}

// Runs deploy.sh for commit against a fake cluster whose Job is this deploy's, with one Running server pod whose
// container runs the code `running`, and a live ConfigMap `live` ({commit, tree, sha, and source: its
// build.token.source, none when not given}). The server reports the build token source `effective` (default: the one it
// loaded from the live ConfigMap as it started; null: it reports none), and `sourceEnv` is the Job's
// CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE (none when not given). Resolves the run, the events, the ConfigMap's data and the
// server's reported build token source afterwards.
async function deploy(
  f,
  commit,
  { running, live, frozenMount, effective = live.source ?? "secret", sourceEnv }
) {
  const state = tmpdir("cgq-deploy-cm-kube.");
  const bin = tmpdir("cgq-deploy-cm-bin.");
  fs.copyFileSync(FAKE_KUBECTL, path.join(bin, "kubectl"));
  fs.chmodSync(path.join(bin, "kubectl"), 0o755);
  fs.writeFileSync(path.join(bin, "sleep"), FAKE_SLEEP, { mode: 0o755 });
  const files = {
    job: "codegraph-query",
    job_spec: `${IMAGE} ${ENTRY} ${f.template}`,
    job_failed: "",
    pod: POD,
    running,
    log: "",
    "cm/code.commit": live.commit,
    "cm/code.tree": live.tree,
    "cm/code.sha256": live.sha,
    ...(live.source === undefined ? {} : { "cm/build.token.source": live.source }),
    ...(frozenMount ? { mount_frozen: frozenMount } : {}),
    ...(effective === null ? {} : { effective }),
    ...(sourceEnv === undefined ? {} : { source_env: sourceEnv }),
  };
  fs.mkdirSync(path.join(state, "cm"));
  for (const [name, body] of Object.entries(files)) fs.writeFileSync(path.join(state, name), body);
  const r = await run("bash", [DEPLOY, "--image", IMAGE, "--repo", f.repo, commit], {
    ...GIT_ENV,
    PATH: `${bin}:${process.env.PATH}`,
    TMPDIR: state,
    FAKE_KUBE: state,
    CODEGRAPH_QUERY_DISPATCH_CONTEXT: "",
  });
  const log = fs.readFileSync(path.join(state, "log"), "utf8").split("\n");
  const cm = Object.fromEntries(
    fs
      .readdirSync(path.join(state, "cm"))
      .map((k) => [k, fs.readFileSync(path.join(state, "cm", k), "utf8")])
  );
  return {
    ...r,
    applied: log.filter((l) => l.startsWith("APPLY-CONFIGMAP ")).map((l) => l.split(" ")[1]),
    restarts: log.filter((l) => l.startsWith("RESTART ")).map((l) => l.split(" ")[1]),
    sleeps: log.filter((l) => l.startsWith("SLEEP ")).length,
    cm,
    running: fs.readFileSync(path.join(state, "running"), "utf8"),
    effective: fs.existsSync(path.join(state, "effective"))
      ? fs.readFileSync(path.join(state, "effective"), "utf8")
      : null,
  };
}

const fx = fixture();

describe("deploy.sh, whole, against a fake kubectl", { concurrency: true }, () => {
  test("a server already on the chosen code, with the ConfigMap on another tree and archive: the ConfigMap is applied, the server kept", async () => {
    const { c1, c2 } = await fx;
    const r = await deploy(await fx, c2.commit, {
      running: c2.sha,
      live: { ...c1, source: "env" },
    });
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(r.applied, [c2.sha], "the split-version deploy did not apply the ConfigMap");
    assert.deepEqual(r.cm["code.sha256"], c2.sha);
    assert.deepEqual(r.cm["code.tree"], c2.tree);
    assert.equal(
      r.cm["build.token.source"],
      "env",
      "the applied ConfigMap has no build.token.source=env"
    );
    assert.deepEqual(
      r.restarts,
      [],
      "the server already ran the chosen code, yet it was restarted"
    );
    assert.match(r.stderr, new RegExp(`is Ready.*${c2.sha}`));
  });

  test("the ConfigMap and the server on the chosen archive (or a docs-only change of it): both stay as they are", async () => {
    const f = await fx;
    const cases = [
      ["the live commit", f.c2.commit],
      ["a docs-only change", f.c3.commit],
    ];
    const runs = await Promise.all(
      cases.map(([, commit]) =>
        deploy(f, commit, { running: f.c2.sha, live: { ...f.c2, source: "env" } })
      )
    );
    for (const [i, r] of runs.entries()) {
      assert.equal(r.status, 0, r.stderr);
      assert.deepEqual(r.applied, [], `deploying ${cases[i][0]} applied the ConfigMap`);
      assert.deepEqual(r.restarts, [], `deploying ${cases[i][0]} restarted the server`);
      assert.match(r.stderr, /the ConfigMap and the server stay as they are/);
    }
  });

  test("a src/ change applies the ConfigMap and restarts the server on it", async () => {
    const { c1, c2 } = await fx;
    const r = await deploy(await fx, c2.commit, { running: c1.sha, live: c1 });
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(r.applied, [c2.sha]);
    assert.deepEqual(r.restarts, [c2.sha]);
    assert.equal(r.running, c2.sha);
    assert.equal(
      r.cm["build.token.source"],
      "env",
      "the applied ConfigMap has no build.token.source=env"
    );
  });

  // The server reads build.token.source once, as it starts: a ConfigMap written before that key existed gets it, and
  // the server restarts on it, though the archive is the chosen one.
  test("the ConfigMap on the chosen archive but with no build.token.source: it is applied with env, and the server restarted", async () => {
    const { c2 } = await fx;
    const r = await deploy(await fx, c2.commit, { running: c2.sha, live: c2 });
    assert.equal(r.status, 0, r.stderr);
    assert.deepEqual(r.applied, [c2.sha], "a ConfigMap without build.token.source was kept");
    assert.equal(r.cm["build.token.source"], "env");
    assert.deepEqual(
      r.restarts,
      [c2.sha],
      "the server was not restarted to read build.token.source"
    );
    assert.match(r.stderr, new RegExp(`is Ready.*${c2.sha}`));
  });

  test("a deploy whose pod never mounts the chosen archive does not report success", async () => {
    const { c1, c2 } = await fx;
    const r = await deploy(await fx, c2.commit, {
      running: c2.sha,
      live: { ...c1, source: "env" },
      frozenMount: c1.sha,
    });
    assert.doesNotMatch(
      r.stderr,
      /is Ready/,
      "the deploy reported success with the pod mounting another archive"
    );
    assert.notEqual(r.status, 0, "the deploy exited 0 with the pod mounting another archive");
    assert.doesNotMatch(
      r.stderr,
      /fake kubectl:/,
      "deploy.sh made a call the fake kubectl has no fake for"
    );
    assert.ok(r.sleeps >= 1, "the deploy ended without waiting for the mount");
  });

  // F06: the server reads build.token.source only as it starts, so a deploy interrupted after its ConfigMap apply leaves
  // env mounted while the server still runs with secret (or, on code from before the report, reports none).
  test("the ConfigMap and the server on the chosen archive with env mounted, but the server runs with secret: the server is restarted, and the deploy succeeds once it reports env", async () => {
    const f = await fx;
    const cases = [
      ["reports secret", "secret"],
      ["reports no build token source", null],
    ];
    const runs = await Promise.all(
      cases.map(([, effective]) =>
        deploy(f, f.c2.commit, { running: f.c2.sha, live: { ...f.c2, source: "env" }, effective })
      )
    );
    for (const [i, r] of runs.entries()) {
      const name = `a server that ${cases[i][0]}`;
      assert.equal(r.status, 0, `${name}: ${r.stderr}`);
      assert.deepEqual(
        r.restarts,
        [f.c2.sha],
        `${name}, with env mounted and the chosen archive, was not restarted`
      );
      assert.deepEqual(r.applied, [], `${name}: the ConfigMap, already as chosen, was applied`);
      assert.equal(
        r.effective,
        "env",
        `${name}: the server does not run with env after the deploy`
      );
      assert.match(r.stderr, new RegExp(`is Ready.*${f.c2.sha}`));
    }
  });

  test("a server that still runs with secret after its restart (the Job's variable wins over the ConfigMap): the deploy does not report success", async () => {
    const { c2 } = await fx;
    const r = await deploy(await fx, c2.commit, {
      running: c2.sha,
      live: { ...c2, source: "env" },
      effective: "secret",
      sourceEnv: "secret",
    });
    assert.doesNotMatch(
      r.stderr,
      /is Ready/,
      "the deploy reported success while the server runs with the build token source secret"
    );
    assert.notEqual(r.status, 0, "the deploy exited 0 while the server runs with secret");
    assert.doesNotMatch(
      r.stderr,
      /fake kubectl:/,
      "deploy.sh made a call the fake kubectl has no fake for"
    );
    assert.deepEqual(r.restarts, [c2.sha], "the server running with secret was not restarted");
    assert.ok(
      r.sleeps >= 1,
      "the deploy ended without waiting for the server's build token source"
    );
  });
});
