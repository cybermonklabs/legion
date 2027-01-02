// c-r14 (R14): a consumer installs a whole verified base or none. The pod step reads a fake Cloud Storage server that
// keeps every version of an object name: it installs the version the index names, not the live one; it refuses each
// candidate with one fault and tries the next; killed just before or just after its store rename, it leaves no
// directory of the generation or a whole one.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { indexReady } from "../lib/check.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import { fakeGcs } from "./fake-gcs.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, TOOL } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";

const INDEX = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
const sha256 = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");

// One base published by the builder to file:// buckets: its entry and the bytes of its manifest and database objects.
async function builtBase() {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const files = createFileBackend(bucketsOf(e));
  const idx = JSON.parse((await files.read("west", INDEX)).data);
  const entry = idx.entries.at(-1);
  const manifest = JSON.parse(
    (
      await files.read("west", entry.manifest.object, {
        generation: entry.manifest.objectGeneration,
      })
    ).data
  );
  const database = (
    await files.read("west", entry.database.object, { generation: entry.database.objectGeneration })
  ).data;
  return { dir, commits, idx, entry, manifest, database };
}

// Puts a candidate of the base under a new generation into bucket: its manifest (naming that generation) and database
// objects, and returns its index entry; fault(entry) spoils one field.
function candidate(gcs, bucket, base, runSequence, fault = () => {}) {
  const generation = crypto.randomUUID();
  const names = objectNames(REPO, ID, ENGINE, generation);
  const manifestBytes = Buffer.from(JSON.stringify({ ...base.manifest, generation }));
  const m = gcs.put(bucket, names.manifest, manifestBytes);
  const d = gcs.put(bucket, names.database, base.database);
  const entry = structuredClone(base.entry);
  Object.assign(entry, { generation, runSequence });
  entry.manifest = {
    ...entry.manifest,
    object: names.manifest,
    objectGeneration: m.generation,
    size: manifestBytes.length,
    sha256: sha256(manifestBytes),
  };
  entry.database = { ...entry.database, object: names.database, objectGeneration: d.generation };
  fault(entry, names);
  return entry;
}

// A metadata server that gives the pod step a token for the fake server (and no zone, so both buckets, west first).
async function metadata(token) {
  const server = http.createServer((req, res) => {
    if (req.url.endsWith("/service-accounts/default/token"))
      return res
        .writeHead(200, { "content-type": "application/json" })
        .end(JSON.stringify({ access_token: token, expires_in: 3600 }));
    res.writeHead(404).end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return { host: `127.0.0.1:${server.address().port}`, close: () => server.close() };
}

// The fake server and metadata server, and the environment that points the pod step at them.
async function fakeBuckets() {
  const gcs = fakeGcs();
  const endpoint = await gcs.listen();
  const meta = await metadata(gcs.state.token);
  const e = env({
    CODEGRAPH_BASES_BACKEND: "gcs",
    CODEGRAPH_BASES_GCS_ENDPOINT: endpoint,
    CODEGRAPH_BASES_METADATA: "",
    CODEGRAPH_BASES_METADATA_HOSTS: meta.host,
  });
  return {
    gcs,
    e,
    close: async () => {
      meta.close();
      await gcs.close();
    },
  };
}

function setIndex(gcs, bucket, base, entries) {
  gcs.put(bucket, INDEX, JSON.stringify({ ...base.idx, entries, withdrawn: [], retired: [] }));
}

// The pod step, as the test's child: { child, done } where done resolves to { code, json }.
function prepare(checkout, environment) {
  const child = spawn(
    process.execPath,
    ["--disable-warning=ExperimentalWarning", TOOL, "prepare", checkout],
    {
      env: environment,
      stdio: ["ignore", "pipe", "pipe"],
    }
  );
  let stdout = "";
  child.stdout.on("data", (c) => {
    stdout += c;
  });
  const done = new Promise((resolve) =>
    child.on("close", (code, signal) => {
      let json = null;
      try {
        json = JSON.parse(stdout.trim().split("\n").at(-1));
      } catch {}
      resolve({ code, signal, json });
    })
  );
  return { child, done };
}

function basesDir(e) {
  return path.join(e.CODEGRAPH_BASES_STORE, ENGINE, ...REPO.split("/"), String(ID), "bases");
}

test("the pod step installs the object version its index names, and refuses each candidate with one fault", async () => {
  const base = await builtBase();
  const { gcs, e, close } = await fakeBuckets();
  try {
    const faults = {
      "compressed size": (x) => {
        x.database.size += 1;
      },
      "raw size": (x) => {
        x.raw.size += 1;
      },
      "missing object": (x) => {
        x.database.objectGeneration += 7;
      },
      "compressed SHA-256": (x) => {
        x.database.sha256 = "0".repeat(64);
      },
      "raw SHA-256": (x) => {
        x.raw.sha256 = "f".repeat(64);
      },
    };
    const good = candidate(gcs, "west", base, 1);
    // A newer version of the good candidate's database object: the live one, which its index entry does not name.
    const newer = Buffer.from(base.database);
    newer[Math.floor(newer.length / 2)] ^= 0x01;
    gcs.put("west", good.database.object, newer);
    assert.notEqual(
      gcs.live("west", good.database.object).generation,
      good.database.objectGeneration
    );
    const bad = Object.entries(faults).map(([name, fault], i) => ({
      name,
      entry: candidate(gcs, "west", base, 100 - i, fault),
    }));
    setIndex(gcs, "west", base, [good, ...bad.map((b) => b.entry)]);
    const checkout = checkoutAt(base.dir, base.commits[1]);
    const result = await prepare(checkout, e).done;
    assert.equal(result.code, 0, JSON.stringify(result.json));
    assert.equal(result.json.generation, good.generation, "a faulty candidate was installed");
    assert.equal(result.json.objectGeneration, good.database.objectGeneration);
    assert.deepEqual(
      result.json.refused.map((r) => [r.generation, r.reason]),
      [
        [bad[0].entry.generation, "compressed-digest"],
        [bad[1].entry.generation, "raw-digest"],
        [bad[2].entry.generation, "object-missing"],
        [bad[3].entry.generation, "compressed-digest"],
        [bad[4].entry.generation, "raw-digest"],
      ],
      "each faulty candidate is refused, newest first, before the next is tried"
    );
    const stored = path.join(basesDir(e), good.generation, "codegraph.db");
    const raw = fs.readFileSync(stored);
    assert.equal(sha256(raw), good.raw.sha256, "the store holds the named version's bytes");
    assert.deepEqual(
      fs.readdirSync(basesDir(e)),
      [good.generation],
      "no faulty candidate is stored"
    );
    assert.equal(indexReady(path.join(checkout, ".codegraph", "codegraph.db")), true);
  } finally {
    await close();
  }
});

for (const point of ["before-install-rename", "after-install-rename"])
  test(`the pod step killed ${point.replace("-install-rename", "")} its store rename leaves ${point.startsWith("before") ? "no directory of the generation" : "a whole directory that passes a read"}`, async () => {
    const base = await builtBase();
    const { gcs, e, close } = await fakeBuckets();
    try {
      const good = candidate(gcs, "west", base, 1);
      setIndex(gcs, "west", base, [good]);
      const checkout = checkoutAt(base.dir, base.commits[1]);
      const pause = pauseAt(point);
      const run = prepare(checkout, { ...e, ...pause.env });
      const pid = await reached(pause.dir, point);
      assert.equal(pid, run.child.pid, "the pod step itself stopped there");
      run.child.kill("SIGKILL");
      const result = await run.done;
      assert.equal(result.signal, "SIGKILL");
      release(pause.dir, point);
      const dir = path.join(basesDir(e), good.generation);
      if (point.startsWith("before")) {
        assert.equal(
          fs.existsSync(dir),
          false,
          "a directory of the generation exists before the rename"
        );
      } else {
        assert.deepEqual(fs.readdirSync(dir).sort(), [
          "codegraph.db",
          "entry.json",
          "manifest.json",
        ]);
        const db = path.join(dir, "codegraph.db");
        assert.equal(sha256(fs.readFileSync(db)), good.raw.sha256);
        assert.equal(indexReady(db), true);
        const handle = new DatabaseSync(db, { readOnly: true });
        try {
          assert.equal(handle.prepare("PRAGMA quick_check").get().quick_check, "ok");
          assert.ok(handle.prepare("SELECT COUNT(*) AS n FROM files").get().n > 0);
        } finally {
          handle.close();
        }
        assert.equal(
          JSON.parse(fs.readFileSync(path.join(dir, "entry.json"), "utf8")).entry.generation,
          good.generation
        );
      }
      assert.equal(indexReady(path.join(checkout, ".codegraph", "codegraph.db")), false);
    } finally {
      await close();
    }
  });
