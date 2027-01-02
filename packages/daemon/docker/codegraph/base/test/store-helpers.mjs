// Scaffolding of the pod store's rows (gc, holds, the limit): real bases put in a store by a real pod step, padded
// bases, a second engine, a reader that holds a base, and readings of the store's bytes.
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import zlib from "node:zlib";
import { digestFile } from "../lib/digest.mjs";
import { readEngine } from "../lib/engine.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import { bucketsOf, ID, REPO } from "./flow-helpers.mjs";
import { FAKE_ENGINE, HERE, tmpdir } from "./helpers.mjs";

export const MiB = 1024 * 1024;
// A second engine: the same bundle with an engine setting, which changes the engine hash.
export const E2_ENV = { CODEGRAPH_VALUE_REFS: "1" };
export const ENGINE2 = readEngine(FAKE_ENGINE, E2_ENV).hash;
const ENGINE1 = readEngine(FAKE_ENGINE, {}).hash;
const HOLDS = path.join(HERE, "..", "lib", "holds.mjs");
const PODSTORE = path.join(HERE, "..", "lib", "podstore.mjs");
const INDEX_GENERATION = "00000000-0000-4000-8000-000000000000";

export function engineOf(extra = {}) {
  return extra.CODEGRAPH_VALUE_REFS ? ENGINE2 : ENGINE1;
}

// The directory of the repository's bases in the store, for one engine.
export function basesPath(store, engine = ENGINE1) {
  return path.join(store, engine, ...REPO.split("/"), String(ID), "bases");
}

// The generations in the store of one engine (no staging directory).
export function generationsIn(store, engine = ENGINE1) {
  try {
    return fs
      .readdirSync(basesPath(store, engine))
      .filter((name) => !name.startsWith("."))
      .sort();
  } catch {
    return [];
  }
}

export function stagingIn(store, engine = ENGINE1) {
  try {
    return fs
      .readdirSync(basesPath(store, engine))
      .filter((name) => name.startsWith(".staging-"))
      .sort();
  } catch {
    return [];
  }
}

// The bytes of every file in the store, as the volume sees them.
export function storeBytes(store) {
  let total = 0;
  const walk = (dir) => {
    let names = [];
    try {
      names = fs.readdirSync(dir, { withFileTypes: true });
    } catch {}
    for (const d of names) {
      const p = path.join(dir, d.name);
      if (d.isDirectory()) walk(p);
      else if (d.isFile())
        try {
          total += fs.statSync(p).size;
        } catch {}
    }
  };
  walk(store);
  return total;
}

// The newest index entry of the chain in bucket.
export async function newest(e, bucket = "west", extra = {}) {
  const backend = createFileBackend(bucketsOf(e));
  const got = await backend.read(
    bucket,
    objectNames(REPO, ID, engineOf(extra), INDEX_GENERATION).index
  );
  return JSON.parse(got.data).entries.at(-1);
}

// Rewrites an index entry in both buckets with change(entry, index).
export async function editEntry(e, generation, change, extra = {}) {
  const backend = createFileBackend(bucketsOf(e));
  const name = objectNames(REPO, ID, engineOf(extra), INDEX_GENERATION).index;
  for (const bucket of ["west", "central"]) {
    const current = await backend.read(bucket, name);
    const index = JSON.parse(current.data);
    const entry = index.entries.find((x) => x.generation === generation);
    await change(entry, index, bucket, backend);
    await backend.upload(
      bucket,
      name,
      { data: Buffer.from(JSON.stringify(index)) },
      { ifGenerationMatch: current.generation }
    );
  }
}

export async function withdraw(e, generations, extra = {}) {
  for (const g of generations)
    await editEntry(
      e,
      g,
      (entry) => {
        entry.withdrawn = true;
      },
      extra
    );
}

// Pads a published base to rawBytes (a table of zero blobs in its database), and points its index entries in both
// buckets at the new object and its digests.
export async function pad(e, generation, rawBytes, extra = {}) {
  const work = tmpdir("cgb-pad.");
  const db = path.join(work, "codegraph.db");
  const backend = createFileBackend(bucketsOf(e));
  const engine = engineOf(extra);
  const names = objectNames(REPO, ID, engine, generation);
  let packed = null;
  await editEntry(
    e,
    generation,
    async (entry, _index, bucket) => {
      if (!packed) {
        const zst = path.join(work, "in.zst");
        await backend.download(bucket, names.database, entry.database.objectGeneration, zst);
        fs.writeFileSync(db, zlib.zstdDecompressSync(fs.readFileSync(zst)));
        const handle = new DatabaseSync(db);
        handle.exec("PRAGMA journal_mode=DELETE; CREATE TABLE IF NOT EXISTS pad (b BLOB)");
        const grow = handle.prepare("INSERT INTO pad VALUES (zeroblob(?))");
        let size = fs.statSync(db).size;
        if (size + 256 * 1024 < rawBytes) grow.run(rawBytes - size - 256 * 1024);
        for (size = fs.statSync(db).size; size < rawBytes - 8192; size = fs.statSync(db).size)
          grow.run(Math.max(512, Math.floor((rawBytes - size) / 2)));
        handle.close();
        fs.writeFileSync(`${db}.zst`, zlib.zstdCompressSync(fs.readFileSync(db)));
        packed = { raw: digestFile(db), zst: digestFile(`${db}.zst`) };
      }
      const put = await backend.upload(
        bucket,
        names.database,
        { file: `${db}.zst` },
        { ifGenerationMatch: entry.database.objectGeneration }
      );
      entry.database = {
        ...entry.database,
        objectGeneration: put.generation,
        size: packed.zst.size,
        sha256: packed.zst.sha256,
      };
      entry.raw = { size: packed.raw.size, sha256: packed.raw.sha256 };
    },
    extra
  );
  return packed.raw.size;
}

// A reader that holds a base of the store, as a running command does: it takes the hold under the store lock, says
// "held" and keeps it until it ends. Returns { child, ended }.
export async function holdBase(store, generation, engine = ENGINE1) {
  const repoDir = path.join(store, engine, ...REPO.split("/"), String(ID));
  const code = `
    const { lockFile, withLockFile } = await import(${JSON.stringify(HOLDS)});
    const { storeLockPath } = await import(${JSON.stringify(PODSTORE)});
    await withLockFile(storeLockPath(${JSON.stringify(store)}, ${JSON.stringify(REPO)}, ${ID}), async () => {
      globalThis.hold = await lockFile(${JSON.stringify(path.join(repoDir, "holds", `${generation}.lock`))}, { shared: true });
    });
    process.stdout.write("held\\n");
    setInterval(() => {}, 1000);`;
  const child = spawn(process.execPath, ["--input-type=module", "-e", code], {
    stdio: ["ignore", "pipe", "inherit"],
  });
  const ended = new Promise((resolve) => child.on("close", resolve));
  await new Promise((resolve, reject) => {
    child.stdout.on("data", (d) => String(d).includes("held") && resolve());
    child.on("close", () => reject(new Error("the reader ended before it held the base")));
  });
  return { child, ended };
}

// A process that holds a repository's store lock until it ends, as a stuck holder does. Returns { child, ended }.
export async function lockStore(store, repo, repositoryId) {
  const code = `
    const { lockFile } = await import(${JSON.stringify(HOLDS)});
    const { storeLockPath } = await import(${JSON.stringify(PODSTORE)});
    globalThis.lock = await lockFile(storeLockPath(${JSON.stringify(store)}, ${JSON.stringify(repo)}, ${repositoryId}), {});
    process.stdout.write("locked\\n");
    setInterval(() => {}, 1000);`;
  const child = spawn(process.execPath, ["--input-type=module", "-e", code], {
    stdio: ["ignore", "pipe", "inherit"],
  });
  const ended = new Promise((resolve) => child.on("close", resolve));
  await new Promise((resolve, reject) => {
    child.stdout.on("data", (d) => String(d).includes("locked") && resolve());
    child.on("close", () => reject(new Error("the locker ended before it took the lock")));
  });
  return { child, ended };
}

// Puts the published base of generation into store as a pod step's download leaves it (verified bytes, mode 0400 and
// the record of the index entry and bucket it came from), in this process: a faster seed than a pod step.
export async function seedDirect(e, generation, store, extra = {}, bucket = "west") {
  const backend = createFileBackend(bucketsOf(e));
  const engine = engineOf(extra);
  const index = JSON.parse(
    (await backend.read(bucket, objectNames(REPO, ID, engine, INDEX_GENERATION).index)).data
  );
  const entry = index.entries.find((x) => x.generation === generation);
  const names = objectNames(REPO, ID, engine, generation);
  const dir = path.join(basesPath(store, engine), generation);
  fs.mkdirSync(dir, { recursive: true });
  await backend.download(
    bucket,
    names.manifest,
    entry.manifest.objectGeneration,
    path.join(dir, "manifest.json")
  );
  const zst = path.join(dir, "codegraph.db.zst");
  await backend.download(bucket, names.database, entry.database.objectGeneration, zst);
  fs.writeFileSync(path.join(dir, "codegraph.db"), zlib.zstdDecompressSync(fs.readFileSync(zst)));
  fs.rmSync(zst);
  const raw = digestFile(path.join(dir, "codegraph.db"));
  if (raw.sha256 !== entry.raw.sha256) throw new Error("seedDirect: raw digest differs");
  fs.chmodSync(path.join(dir, "codegraph.db"), 0o400);
  fs.writeFileSync(path.join(dir, "entry.json"), JSON.stringify({ entry, bucket }));
  return generation;
}
// Samples the store's bytes every few milliseconds until stop(); returns the readings in order.
export function sampler(store, { when = () => true } = {}) {
  const readings = [];
  let running = true;
  const loop = (async () => {
    while (running) {
      if (when()) readings.push(storeBytes(store));
      await new Promise((resolve) => setTimeout(resolve, 5));
    }
  })();
  return {
    async stop() {
      running = false;
      await loop;
      return readings;
    },
  };
}

// Runs the tool without blocking this process, so a sampler can read the store meanwhile: { child, done } where done
// resolves to { code, signal, stdout, stderr, json }.
export function start(args, environment) {
  const child = spawn(
    process.execPath,
    ["--disable-warning=ExperimentalWarning", path.join(HERE, "..", "codegraph-base.mjs"), ...args],
    { env: environment, stdio: ["ignore", "pipe", "pipe"] }
  );
  let stdout = "";
  let stderr = "";
  child.stdout.on("data", (d) => {
    stdout += d;
  });
  child.stderr.on("data", (d) => {
    stderr += d;
  });
  const done = new Promise((resolve) =>
    child.on("close", (code, signal) => {
      let json = null;
      try {
        json = JSON.parse(stdout.trim().split("\n").filter(Boolean).at(-1));
      } catch {}
      resolve({ code, signal, stdout, stderr, json });
    })
  );
  return { child, done };
}

// A base directory as a pod step leaves it, with a database of bytes zero bytes, for the rows of gc that need no real
// base: its record names the generation, run sequence and raw size.
export function fakeBase(store, generation, runSequence, bytes = 4096, engine = ENGINE1) {
  const dir = path.join(basesPath(store, engine), generation);
  fs.mkdirSync(dir, { recursive: true });
  fs.writeFileSync(path.join(dir, "codegraph.db"), Buffer.alloc(bytes));
  fs.chmodSync(path.join(dir, "codegraph.db"), 0o400);
  const created = new Date(1767225600000 + runSequence * 1000).toISOString();
  fs.writeFileSync(
    path.join(dir, "entry.json"),
    JSON.stringify({
      entry: { generation, runSequence, created, raw: { size: bytes } },
      bucket: "west",
    })
  );
  return generation;
}

export function gen(n) {
  return `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
}
