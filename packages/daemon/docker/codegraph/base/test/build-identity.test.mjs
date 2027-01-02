// Rows for c-r10's builder arm: codegraph-base build runs only as the builder's Google account (or the acceptance
// account on the test bucket pair). Outside a builder Job it refuses before any clone, build, workdir or bucket write.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, REPO } from "./flow-helpers.mjs";
import { env, git, repo, TOOL, tmpdir } from "./helpers.mjs";

const POD = "11111111-2222-4333-8444-555555555555";

const BUILDER = "codegraph-base-builder@theorem-agent-infra.iam.gserviceaccount.com";
const ACCEPTANCE = "codegraph-bases-acceptance@theorem-agent-infra.iam.gserviceaccount.com";
const TEST_PAIR = "theorem-codegraph-bases-test,theorem-codegraph-bases-test-us-central1";
const PRODUCTION_PAIR = "theorem-codegraph-bases,theorem-codegraph-bases-us-central1";

function runAsync(args, environment) {
  return new Promise((resolve) => {
    const child = spawn(
      process.execPath,
      ["--disable-warning=ExperimentalWarning", TOOL, ...args],
      { env: environment, stdio: ["ignore", "pipe", "pipe"] }
    );
    let stdout = "";
    let stderr = "";
    child.stdout.on("data", (c) => (stdout += c));
    child.stderr.on("data", (c) => (stderr += c));
    child.on("close", (code) => {
      let json = null;
      try {
        json = JSON.parse(stdout.trim().split("\n").at(-1));
      } catch {}
      resolve({ code, stdout, stderr, json });
    });
  });
}

// A GCE metadata server whose default service account is email; it records each request.
async function metadataServer(email) {
  const requests = [];
  const srv = http.createServer((req, res) => {
    requests.push(req.url);
    if (
      req.headers["metadata-flavor"] === "Google" &&
      req.url === "/computeMetadata/v1/instance/service-accounts/default/email"
    )
      res.end(email);
    else res.writeHead(404).end();
  });
  await new Promise((resolve) => srv.listen(0, "127.0.0.1", resolve));
  return {
    host: `127.0.0.1:${srv.address().port}`,
    requests,
    close: () => new Promise((resolve) => srv.close(resolve)),
  };
}

// One build of a fresh repository's commit as a case sets it up: { result, work, e, log, metadataRequests }. A case
// without a source (source: false) names a GitHub API and a GCS endpoint that answer nothing, so no state of the
// builder reaches the real ones. job and podUID are the --job and --pod-uid values (null: no flag); extra is more
// environment.
async function buildAs({
  metadata,
  identity,
  pair = "west,central",
  role = "--test-buckets",
  backend,
  source = true,
  job = "cgb-test",
  podUID = POD,
  extra = {},
}) {
  const server = metadata ? await metadataServer(metadata) : null;
  try {
    const home = tmpdir("cgb-identity.");
    const log = path.join(home, "codegraph.log");
    const e = env({
      FAKE_CODEGRAPH_LOG: log,
      ...(server ? { CODEGRAPH_BASES_METADATA: "", GCE_METADATA_HOST: server.host } : {}),
      ...(identity ? { CODEGRAPH_BASES_TEST_IDENTITY: identity } : {}),
      ...(source
        ? {}
        : {
            CODEGRAPH_BASES_GITHUB_API: "http://127.0.0.1:1",
            CODEGRAPH_BASES_GCS_ENDPOINT: "http://127.0.0.1:1",
          }),
      ...extra,
    });
    const { dir, commits } = repo(HISTORY);
    git(dir, "update-ref", "refs/heads/main", commits[1]);
    const work = path.join(home, "work");
    const result = await runAsync(
      [
        "build",
        "--repo",
        REPO,
        "--repository-id",
        String(ID),
        "--branch",
        "main",
        role,
        pair,
        "--backend",
        backend ?? e.CODEGRAPH_BASES_BACKEND,
        ...(source ? ["--source-url", `file://${dir}`] : []),
        "--workdir",
        work,
        ...(job === null ? [] : ["--job", job]),
        ...(podUID === null ? [] : ["--pod-uid", podUID]),
      ],
      e
    );
    return { result, work, e, log, metadataRequests: server?.requests ?? [] };
  } finally {
    await server?.close();
  }
}

function assertNothingWritten({ result, work, e, log }, label) {
  assert.equal(result.code, 2, `${label}: ${result.stderr}`);
  assert.ok(!fs.existsSync(work) || fs.readdirSync(work).length === 0, `${label}: no workdir`);
  const buckets = bucketsOf(e);
  assert.ok(
    !fs.existsSync(buckets) || fs.readdirSync(buckets).length === 0,
    `${label}: no bucket object, marker or receipt`
  );
  assert.ok(!fs.existsSync(log), `${label}: no CodeGraph process ran, so no codegraph.db`);
}

test("outside a builder Job, build refuses and writes nothing: no identity, another identity, the acceptance identity on the production pair", async () => {
  const none = await buildAs({});
  assertNothingWritten(none, "no identity");
  assert.match(none.result.stderr, /runs only in a builder Job/);
  const other = await buildAs({ metadata: "someone@theorem-agent-infra.iam.gserviceaccount.com" });
  assertNothingWritten(other, "another identity");
  assert.match(other.result.stderr, /runs only in a builder Job/);
  assert.deepEqual(other.metadataRequests, [
    "/computeMetadata/v1/instance/service-accounts/default/email",
  ]);
  const acceptance = await buildAs({
    metadata: ACCEPTANCE,
    role: "--production-buckets",
    pair: PRODUCTION_PAIR,
  });
  assertNothingWritten(acceptance, "acceptance identity, production pair");
  assert.match(acceptance.result.stderr, /builds only the test bucket pair/);
});

test("the test switch replaces the metadata read only with a file:// backend, and names one of the two identities", async () => {
  const stranger = await buildAs({ identity: "someone@example.com" });
  assertNothingWritten(stranger, "switch with another identity");
  assert.match(stranger.result.stderr, /runs only in a builder Job/);
  const production = await buildAs({
    identity: ACCEPTANCE,
    role: "--production-buckets",
    pair: PRODUCTION_PAIR,
  });
  assertNothingWritten(production, "switch with the acceptance identity, production pair");
  const gcs = await buildAs({ identity: BUILDER, backend: "gcs", source: false });
  assert.equal(gcs.result.code, 2, gcs.result.stderr);
  assert.match(
    gcs.result.stderr,
    /CODEGRAPH_BASES_TEST_IDENTITY is for tests with a file:\/\/ backend/
  );
  assert.ok(!fs.existsSync(gcs.work) && !fs.existsSync(gcs.log));
});

test("the builder identity, the acceptance identity on the test pair, and the switch with a file:// backend build", async () => {
  for (const [label, setup] of [
    ["metadata: builder", { metadata: BUILDER }],
    ["metadata: acceptance, test pair", { metadata: ACCEPTANCE, pair: TEST_PAIR }],
    ["switch: builder", { identity: BUILDER }],
    ["switch: acceptance, test pair", { identity: ACCEPTANCE, pair: TEST_PAIR }],
  ]) {
    const { result, log, e } = await buildAs(setup);
    assert.equal(result.code, 0, `${label}: ${result.stderr}`);
    assert.equal(result.json.state, "published", label);
    assert.match(fs.readFileSync(log, "utf8"), /^init /, `${label}: the full build ran`);
    const account = setup.metadata ?? setup.identity;
    const [west] = (setup.pair ?? "west,central").split(",");
    const receipt = await createFileBackend(bucketsOf(e)).read(
      west,
      `runs/v1/${REPO}/repositories/${ID}/${ENGINE}/cgb-test/${POD}.json`
    );
    assert.ok(receipt, `${label}: the receipt exists`);
    assert.equal(
      JSON.parse(receipt.data).googleAccount,
      account,
      `${label}: the receipt names the account it ran as`
    );
  }
});

test("a Job name or pod UID that is not one, from its flag or the Job's environment, is refused before any fetch or bucket write, and the output names no part of it (review 3-7)", async () => {
  const dir = tmpdir("cgb-names.");
  const marker = "NAME-MARKER-3-7";
  for (const [label, value, setup] of [
    ["--job, an absolute path", path.join(dir, "flag", "cgb-job"), (v) => ({ job: v })],
    ["--job with a marker", `cgb-${marker}`, (v) => ({ job: v })],
    [
      "POD_JOB_NAME, an absolute path",
      path.join(dir, "env", "cgb-job"),
      (v) => ({ job: null, extra: { POD_JOB_NAME: v } }),
    ],
    ["--job ending in '-'", "cgb-name-marker-3-7-", (v) => ({ job: v })],
    [
      "POD_JOB_NAME of 64 characters",
      "a".repeat(64),
      (v) => ({ job: null, extra: { POD_JOB_NAME: v } }),
    ],
    ["--pod-uid, an absolute path", path.join(dir, "flag", "pod"), (v) => ({ podUID: v })],
    ["POD_UID with a marker", `${marker}-pod`, (v) => ({ podUID: null, extra: { POD_UID: v } })],
  ]) {
    const built = await buildAs({ identity: BUILDER, ...setup(value) });
    assertNothingWritten(built, label);
    assert.match(
      built.result.stderr,
      /POD_UID|pod-uid/.test(label) ? /pod UID/ : /Job name/,
      `${label}: CONTROL: the refusal is the value's`
    );
    const output = `${built.result.stdout}${built.result.stderr}`;
    assert.ok(!output.includes(value), `${label}: the output names the value`);
    assert.ok(!output.includes(dir), `${label}: the output names the value's directory`);
    assert.ok(!output.includes(marker), `${label}: the output names the marker`);
  }
});
