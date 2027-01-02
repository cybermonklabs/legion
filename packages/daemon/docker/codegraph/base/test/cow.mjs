// The shared-page layer (../../cgcow, INFRA-6812) for the cow rows, as the image installs it: a directory that holds
// cgcow.so and preload.cjs. CODEGRAPH_TEST_CGCOW_DIR names one; Bazel's targets put the built cgcow.so beside its
// source; in a checkout without it, this builds one with cc into a private directory.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { READER_GRACE_MS } from "../lib/podstore.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, FAKE_CLI, HERE, repo, run, tmpdir } from "./helpers.mjs";
import { newest, seedDirect } from "./store-helpers.mjs";

const SOURCE = path.join(HERE, "..", "..", "cgcow");
export const POINTER_MAGIC = "CGCOW-POINTER-1\n";
let built = null;

export function layerDir() {
  if (built) return built;
  if (process.env.CODEGRAPH_TEST_CGCOW_DIR) built = process.env.CODEGRAPH_TEST_CGCOW_DIR;
  else if (fs.existsSync(path.join(SOURCE, "cgcow.so"))) built = SOURCE;
  else {
    built = tmpdir("cgb-layer.");
    execFileSync("sh", [path.join(SOURCE, "build.sh"), built], {
      stdio: ["ignore", "ignore", "inherit"],
    });
  }
  return built;
}

// NODE_OPTIONS that load the layer, as the image's codegraph launcher sets them.
export function preload() {
  return `--require="${path.join(layerDir(), "preload.cjs")}"`;
}

const shm = [];
process.on("exit", () => {
  for (const dir of shm) fs.rmSync(dir, { recursive: true, force: true });
});

// A pod store on another filesystem than the checkouts (the tmpfs /dev/shm), where cgcow_attach cannot link the base
// and names its store path instead (base_ref "path"). Throws when there is none: a row that needs it never passes
// without it.
export function storeElsewhere() {
  const dir = fs.mkdtempSync("/dev/shm/cgb-store.");
  shm.push(dir);
  if (fs.statSync(dir).dev === fs.statSync(tmpdir()).dev)
    throw new Error(
      "UNKNOWN: /dev/shm is on the checkouts' filesystem, so no base_ref path row can run"
    );
  return dir;
}

// A row's environment with the layer installed; the pod store is on the checkouts' filesystem unless extra says not.
export function cowEnv(extra = {}) {
  return env({ CODEGRAPH_BASE_CGCOW_DIR: layerDir(), ...extra });
}

// A row's environment with the layer installed and the pod store elsewhere (base_ref "path"). /dev/shm is small in
// some sandboxes (CI's), so the store keeps no free-space reserve there: the rows' bases are a few KiB.
export function pathEnv(extra = {}) {
  return cowEnv({
    CODEGRAPH_BASES_STORE: storeElsewhere(),
    CODEGRAPH_BASES_RESERVE_BYTES: "0",
    ...extra,
  });
}

// The fake CLI's query in checkout, with the layer loaded unless bare: { code, out }.
export function query(checkout, { bare = false, extra = {} } = {}) {
  const r = spawnSync(FAKE_CLI, ["query", checkout], {
    encoding: "utf8",
    env: { ...process.env, NODE_OPTIONS: bare ? "" : preload(), ...extra },
  });
  return { code: r.status, out: `${r.stdout}${r.stderr}` };
}

export function head(file, bytes = 16) {
  const fd = fs.openSync(file, "r");
  try {
    const buf = Buffer.alloc(bytes);
    fs.readSync(fd, buf, 0, bytes, 0);
    return buf.toString("latin1");
  } finally {
    fs.closeSync(fd);
  }
}

export function sha256(file) {
  return crypto.createHash("sha256").update(fs.readFileSync(file)).digest("hex");
}

// The containers in an index directory: codegraph.db.cgcow-<32 hex>.
export function containers(indexDir) {
  return fs
    .readdirSync(indexDir)
    .filter((name) => /^codegraph\.db\.cgcow-[0-9a-f]{32}$/.test(name));
}

export function repositoryStore(e, engine, id) {
  return path.join(
    e.CODEGRAPH_BASES_STORE,
    engine,
    "github.com",
    "cybermonklabs",
    "legion",
    String(id)
  );
}

export function storedGenerations(e, engine, id) {
  const bases = path.join(repositoryStore(e, engine, id), "bases");
  return fs.existsSync(bases)
    ? fs
        .readdirSync(bases)
        .filter((n) => !n.startsWith("."))
        .sort()
    : [];
}

export function readerRecords(e, engine, id) {
  const dir = path.join(repositoryStore(e, engine, id), "readers");
  return fs.existsSync(dir)
    ? fs
        .readdirSync(dir)
        .filter((n) => n.endsWith(".json"))
        .map((n) => JSON.parse(fs.readFileSync(path.join(dir, n), "utf8")))
    : [];
}

// Sets the mtime of every reader record of the repository to just past the grace period (READER_GRACE_MS), as if gc
// last saw each live that long ago: a record whose container path is gone then keeps nothing.
export function expireReaders(e, engine = ENGINE, id = ID) {
  const dir = path.join(repositoryStore(e, engine, id), "readers");
  const then = new Date(Date.now() - READER_GRACE_MS - 60_000);
  for (const name of fs.readdirSync(dir)) fs.utimesSync(path.join(dir, name), then, then);
}

// Puts the newest published base into the store, as another pod step's download leaves it. Returns its generation.
export async function seedNewest(e) {
  return seedDirect(e, (await newest(e)).generation, e.CODEGRAPH_BASES_STORE);
}

// Three bases, one checkout of each, the oldest first; each prepare downloads its base.
export function retentionWorld(e) {
  const { dir, commits } = repo(HISTORY);
  const generations = [];
  const checkouts = [];
  for (const at of [0, 1, 2]) {
    assert.equal(publish(e, dir, commits[at]).code, 0);
    const checkout = checkoutAt(dir, commits[3]);
    const result = run(["prepare", checkout], e);
    assert.equal(result.code, 0, result.stderr);
    assert.equal(result.json.baseCommit, commits[at]);
    generations.push(result.json.generation);
    checkouts.push(checkout);
  }
  return { generations, checkouts, repoDir: repositoryStore(e, ENGINE, ID) };
}
