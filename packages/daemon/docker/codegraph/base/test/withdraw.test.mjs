// c-r20's tool arms: withdraw writes only as the builder, marks each bucket on its own with a record of who and why,
// changes nothing on a second run, a commit-level mark marks the commit for the trigger and the builder to skip, and a
// failed bucket reports no storage text.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { indexName } from "../lib/model.mjs";
import { commitWithdrawn, generationWithdrawn, TEST_ACCOUNT } from "../lib/withdraw.mjs";
import { bucketsOf, ENGINE, ID, index, REPO } from "./flow-helpers.mjs";
import { env, run, TOOL } from "./helpers.mjs";
import { AS_TEST, fourBases, PAIR, withdraw } from "./withdraw-helpers.mjs";

test("withdraw refuses without the builder's identity and writes nothing", async () => {
  const { e, gens } = await fourBases();
  const before = await index(e, "west");
  const none = withdraw(e, gens[1], { CODEGRAPH_BASES_TEST_IDENTITY: "" });
  assert.equal(none.code, 3, none.stdout + none.stderr);
  assert.match(none.stderr, /writes as the builder/);
  const other = withdraw(e, gens[1], {
    CODEGRAPH_BASES_TEST_IDENTITY: "engineering-pods@theorem-agent-infra.iam.gserviceaccount.com",
  });
  assert.equal(other.code, 3);
  // The builder's test identity may not mark a production pair.
  const prod = run(
    [
      "withdraw",
      "--repo",
      REPO,
      "--repository-id",
      String(ID),
      "--engine",
      ENGINE,
      "--generation",
      gens[1],
      "--reason",
      "x",
      "--production-buckets",
      "west,central",
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
    ],
    { ...e, ...AS_TEST }
  );
  assert.equal(prod.code, 3);
  const after = await index(e, "west");
  assert.equal(after.objectGeneration, before.objectGeneration, "the index was not written");
});

test("withdraw refuses on the GCS backend when the metadata server names another account", async (t) => {
  const server = http.createServer((_req, res) =>
    res.end("someone@example.iam.gserviceaccount.com")
  );
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const e = env();
  // The tool runs as its own process while this one serves the metadata answer (a synchronous spawn would block it).
  const child = spawn(
    process.execPath,
    [
      "--disable-warning=ExperimentalWarning",
      TOOL,
      "withdraw",
      "--repo",
      REPO,
      "--repository-id",
      String(ID),
      "--engine",
      ENGINE,
      "--generation",
      "11111111-1111-4111-8111-111111111111",
      "--reason",
      "x",
      ...PAIR,
    ],
    {
      env: {
        ...e,
        CODEGRAPH_BASES_METADATA: "",
        GCE_METADATA_HOST: `127.0.0.1:${server.address().port}`,
        CODEGRAPH_BASES_BACKEND: "gcs",
        CODEGRAPH_BASES_GCS_ENDPOINT: "http://127.0.0.1:9",
      },
    }
  );
  let stderr = "";
  child.stderr.on("data", (c) => (stderr += c));
  const code = await new Promise((resolve) => child.on("close", resolve));
  assert.equal(code, 3, stderr);
  assert.match(stderr, /someone@example/);
});

test("withdraw marks each bucket on its own, keeps a record of who and why, and a second run changes nothing", async (t) => {
  const { e, gens } = await fourBases();
  // central cannot be written: west still gets its mark.
  const central = path.join(bucketsOf(e), "central");
  fs.chmodSync(central, 0o555);
  t.after(() => fs.chmodSync(central, 0o755));
  const partial = withdraw(e, gens[1]);
  assert.equal(partial.code, 1, partial.stdout);
  const west = await index(e, "west");
  assert.ok(west.withdrawn.includes(gens[1]));
  const backendNow = createFileBackend(bucketsOf(e));
  assert.equal(await generationWithdrawn(backendNow, "west", REPO, ID, ENGINE, gens[1]), true);
  assert.equal(await generationWithdrawn(backendNow, "central", REPO, ID, ENGINE, gens[1]), false);
  assert.equal(west.entries.find((x) => x.generation === gens[1]).withdrawn, true);
  fs.chmodSync(central, 0o755);
  const full = withdraw(e, gens[1]);
  assert.equal(full.code, 0, full.stdout + full.stderr);
  const states = Object.fromEntries(full.json.buckets.map((b) => [b.bucket, b.state]));
  assert.deepEqual(states, { west: "already", central: "marked" });
  assert.ok((await index(e, "central")).withdrawn.includes(gens[1]));
  const backend = createFileBackend(bucketsOf(e));
  const recordName = indexName(REPO, ID, ENGINE).replace(
    /index\.json$/,
    `withdrawals/${gens[1]}.json`
  );
  const record = JSON.parse((await backend.read("central", recordName)).data);
  assert.deepEqual(
    [record.by, record.requestedBy, record.reason],
    [TEST_ACCOUNT, "tester", "c-r20 test"]
  );
});

test("a commit-level mark withdraws its generations and marks the commit for the trigger and the builder to skip", async () => {
  const { e, source, gens } = await fourBases();
  const backend = createFileBackend(bucketsOf(e));
  assert.equal(await commitWithdrawn(backend, "west", REPO, ID, source.commits[2]), false);
  const r = withdraw(e, source.commits[2]);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  for (const bucket of ["west", "central"]) {
    assert.equal(await commitWithdrawn(backend, bucket, REPO, ID, source.commits[2]), true);
    assert.equal(await commitWithdrawn(backend, bucket, REPO, ID, source.commits[1]), false);
    const idx = await index(e, bucket);
    assert.deepEqual(idx.withdrawn, [gens[2]]);
  }
});

test("a failed bucket reports its operation and a stable code, never the storage error's text", async () => {
  const { e, gens } = await fourBases();
  const backend = createFileBackend(bucketsOf(e));
  const name = indexName(REPO, ID, ENGINE);
  const live = await backend.stat("west", name);
  await backend.upload(
    "west",
    name,
    { data: Buffer.from('{"a": sentinel-7f3a}') },
    { ifGenerationMatch: live.generation }
  );
  const r = withdraw(e, gens[1]);
  assert.equal(r.code, 1, r.stdout + r.stderr);
  assert.ok(!(r.stdout + r.stderr).includes("sentinel-7f3a"), r.stdout + r.stderr);
  assert.ok(!(r.stdout + r.stderr).includes(bucketsOf(e)), r.stdout + r.stderr);
  const west = r.json.buckets.find((b) => b.bucket === "west");
  assert.deepEqual(west, {
    bucket: "west",
    state: "failed",
    operation: "index",
    code: "invalid-json",
  });
  assert.equal(r.json.buckets.find((b) => b.bucket === "central").state, "marked");
});
