// Rows for the stock engine identity: the object read from the installed engine, its canonical JSON and its hash. The
// expected values come from the engine's own package files, read here without lib/engine.mjs: package.json's version,
// the modules' exported extraction and schema versions, and the environment names the engine's source reads.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import {
  canonicalJson,
  ENGINE_SETTINGS,
  engineHash,
  engineRoot,
  readEngine,
} from "../lib/engine.mjs";
import { FAKE_ENGINE, HERE } from "./helpers.mjs";

const INSTALLED = "/opt/codegraph";
const installed = fs.existsSync(
  path.join(INSTALLED, "lib", "dist", "extraction", "extraction-version.js")
);
// The pin of the engine the image installs (packages/daemon/docker/codegraph/package.json).
const PINNED = JSON.parse(fs.readFileSync(path.join(HERE, "..", "..", "package.json"), "utf8"))
  .dependencies["@colbymchenry/codegraph"];

// { cli, extraction, schema } of the engine at root under env, from its package files, in a Node process of its own.
function packageFacts(root, env = {}) {
  const cli = JSON.parse(fs.readFileSync(path.join(root, "package.json"), "utf8")).version;
  const out = execFileSync(
    process.execPath,
    [
      "-e",
      `const path = require("path");
       const dist = path.join(process.argv[1], "lib", "dist");
       console.log(JSON.stringify({
         extraction: require(path.join(dist, "extraction", "extraction-version.js")).EXTRACTION_VERSION,
         schema: require(path.join(dist, "db", "migrations.js")).CURRENT_SCHEMA_VERSION,
       }));`,
      root,
    ],
    { encoding: "utf8", env: { PATH: process.env.PATH, ...env } }
  );
  return { cli, ...JSON.parse(out) };
}

// The environment names the engine's JavaScript under lib/dist reads (process.env.NAME, process.env["NAME"]), each
// with the files that read it, relative to lib/dist.
function envReads(root) {
  const dist = path.join(root, "lib", "dist");
  const reads = new Map();
  const walk = (dir) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const file = path.join(dir, entry.name);
      if (entry.isDirectory()) walk(file);
      else if (entry.name.endsWith(".js")) {
        const text = fs.readFileSync(file, "utf8");
        for (const m of text.matchAll(
          /process\.env(?:\.([A-Za-z_]\w*)|\[\s*["']([A-Za-z_]\w*)["']\s*\])/g
        )) {
          const name = m[1] ?? m[2];
          if (!reads.has(name)) reads.set(name, new Set());
          reads.get(name).add(path.relative(dist, file));
        }
      }
    }
  };
  walk(dist);
  return reads;
}

// Every CodeGraph setting that the pinned engine's extraction, resolution and CodeGraph class (index.js) read, judged
// by reading where the engine uses it: true when it changes a row that init or sync stores, else why it does not.
const CLASSIFIED = {
  CODEGRAPH_AMBIGUOUS_NAME_CEILING: true,
  CODEGRAPH_KERNEL: true,
  CODEGRAPH_KERNEL_CFNPTR: true,
  CODEGRAPH_KERNEL_LANGS: true,
  CODEGRAPH_KERNEL_PATH: true,
  CODEGRAPH_NO_REBIND: true, // sync skips its edge rebinding and the Python attribute retry (whose ceiling is a setting)
  CODEGRAPH_PARSE_TIMEOUT_MS: true,
  CODEGRAPH_PY_ATTR_RETRY_CEILING: true,
  CODEGRAPH_VALUE_REFS: true,
  CODEGRAPH_KERNEL_DEBUG: "writes debug lines to stderr",
  CODEGRAPH_NO_FAST_INIT: "sets only the journal and synchronous pragmas of a fresh build",
  CODEGRAPH_NO_PARALLEL_RESOLVE: "chooses in-process or pooled resolution of the same references",
  CODEGRAPH_NO_RELAUNCH: "skips relaunching Node with WASM runtime flags",
  CODEGRAPH_NO_STORE_WORKER: "stores the same rows on the main thread",
  CODEGRAPH_NO_WAL_DEFER: "changes when the WAL checkpoints",
  CODEGRAPH_PARALLEL_RESOLVE_MIN: "the reference count at which the resolver pool starts",
  CODEGRAPH_PARSE_WORKERS: "the size of the parse worker pool",
  CODEGRAPH_RESOLVER_CACHE_SIZE: "the size of a lookup cache",
  CODEGRAPH_RESOLVE_PROFILE: "records resolution timings",
  CODEGRAPH_RESOLVE_WORKERS: "the size of the resolver pool",
  CODEGRAPH_SYNTH_MIN_INTERVAL_MS:
    "delays synthesis only after this process has synthesized once (a daemon), never in one CLI run",
  CODEGRAPH_SYNTH_TIMINGS: "writes timing lines to stderr",
  CODEGRAPH_WAL_VALVE_MB: "the WAL size at which a checkpoint runs",
};

function engineModule(file) {
  return file === "index.js" || file.startsWith("extraction/") || file.startsWith("resolution/");
}

test("reads the stock engine object of the installed engine's package files", () => {
  const facts = packageFacts(FAKE_ENGINE);
  assert.deepEqual(readEngine(FAKE_ENGINE, {}).engine, {
    cli: facts.cli,
    extraction: facts.extraction,
    kind: "stock",
    schema: facts.schema,
    settings: {},
  });
  assert.equal(facts.cli, PINNED, "the fake engine stands in for the pinned release");
});

test("hashes the sorted-key compact JSON, so the same engine gives the same hash in builder and pod", () => {
  const a = {
    schema: 16,
    kind: "stock",
    cli: "1.6.4",
    extraction: 29,
    settings: { B: "2", A: "1" },
  };
  const b = {
    cli: "1.6.4",
    extraction: 29,
    kind: "stock",
    schema: 16,
    settings: { A: "1", B: "2" },
  };
  // Fixed bytes and digest, derived outside the tool (review 10):
  //   printf '%s' '{"cli":"1.6.4","extraction":29,"kind":"stock","schema":16,"settings":{"A":"1","B":"2"}}' | sha256sum
  const canonical =
    '{"cli":"1.6.4","extraction":29,"kind":"stock","schema":16,"settings":{"A":"1","B":"2"}}';
  const digest = "c1cb00337da382351abf588020b13b330bb181fdd6c8d342202ab3e824f6b883";
  for (const [name, value] of Object.entries({ a, b })) {
    assert.equal(canonicalJson(value), canonical, `canonical bytes of ${name}`);
    assert.equal(engineHash(value), digest, `engine hash of ${name}`);
  }
  // Pinned: a change to the engine object's shape changes every published chain, so it must be deliberate.
  assert.equal(
    engineHash({ cli: "1.6.4", extraction: 29, kind: "stock", schema: 16, settings: {} }),
    crypto
      .createHash("sha256")
      .update('{"cli":"1.6.4","extraction":29,"kind":"stock","schema":16,"settings":{}}')
      .digest("hex")
  );
});

test("an engine-affecting setting changes the hash, and an unrelated variable does not", () => {
  const plain = readEngine(FAKE_ENGINE, {}).hash;
  // sha256 of {"cli":"1.6.4","extraction":29,"kind":"stock","schema":16,"settings":{}}: the 1.6.4 chain with no
  // setting, which adding a setting name to the list must not move.
  assert.equal(plain, "1e18a5c26f834bedba3666d32bf3a02ee83bd0939a7f8e1734db8dd73cfd3187");
  const noRebind = readEngine(FAKE_ENGINE, { CODEGRAPH_NO_REBIND: "1" });
  assert.notEqual(noRebind.hash, plain, "CODEGRAPH_NO_REBIND=1 is another engine");
  assert.deepEqual(noRebind.engine.settings, { CODEGRAPH_NO_REBIND: "1" });
  assert.equal(readEngine(FAKE_ENGINE, { CODEGRAPH_DIR: ".x", HOME: "/h" }).hash, plain);
  // 1.6.4's extraction/parse-budget.js reads it: the time a file may take to parse before CodeGraph gives up on it.
  const set = readEngine(FAKE_ENGINE, { CODEGRAPH_PARSE_TIMEOUT_MS: "5000" });
  assert.notEqual(set.hash, plain);
  assert.deepEqual(set.engine.settings, { CODEGRAPH_PARSE_TIMEOUT_MS: "5000" });
  assert.equal(
    readEngine(FAKE_ENGINE, { CODEGRAPH_PARSE_TIMEOUT_MS: "  " }).hash,
    plain,
    "a blank value is the default"
  );
});

test("the extraction version the engine's source reads from its environment is the engine's, and changes its hash", () => {
  // The fake engine's extraction-version.js reads one name from its environment; find it in the source.
  const names = [...envReads(FAKE_ENGINE)]
    .filter(([, files]) => files.has(path.join("extraction", "extraction-version.js")))
    .map(([name]) => name);
  assert.equal(names.length, 1, `the fake engine's extraction version reads ${names}`);
  const env = { [names[0]]: "30" };
  const expected = packageFacts(FAKE_ENGINE, env);
  assert.equal(expected.extraction, 30);
  // The engine module is read once per process; a fresh read of the value comes from a new process.
  const out = JSON.parse(
    execFileSync(
      process.execPath,
      [
        "--input-type=module",
        "-e",
        `import { readEngine } from ${JSON.stringify(new URL("../lib/engine.mjs", import.meta.url).href)}; console.log(JSON.stringify(readEngine(${JSON.stringify(FAKE_ENGINE)}, {})))`,
      ],
      { encoding: "utf8", env: { PATH: process.env.PATH, ...env } }
    )
  );
  assert.equal(out.engine.extraction, expected.extraction);
  assert.notEqual(out.hash, readEngine(FAKE_ENGINE, {}).hash);
});

test("the settings are the CodeGraph names the pinned engine's extraction and resolution read and that change a stored row", {
  skip: !installed,
}, () => {
  const reads = envReads(INSTALLED);
  const engineNames = [...reads]
    .filter(([name, files]) => name.startsWith("CODEGRAPH_") && [...files].some(engineModule))
    .map(([name]) => name)
    .sort();
  assert.ok(engineNames.length > 0, "UNKNOWN: the scan found no CodeGraph name in the engine");
  const unclassified = engineNames.filter((name) => !(name in CLASSIFIED));
  assert.deepEqual(unclassified, [], "a name the engine reads that no row has judged");
  for (const name of ENGINE_SETTINGS)
    assert.ok(
      engineNames.includes(name),
      `${name} is read by the engine's extraction or resolution`
    );
  const affecting = engineNames.filter((name) => CLASSIFIED[name] === true);
  assert.deepEqual([...ENGINE_SETTINGS].sort(), affecting);
  const plain = readEngine(INSTALLED, {}).hash;
  for (const name of engineNames) {
    const set = readEngine(INSTALLED, { [name]: "7" });
    if (CLASSIFIED[name] === true) assert.deepEqual(set.engine.settings, { [name]: "7" }, name);
    else assert.equal(set.hash, plain, `${name}: ${CLASSIFIED[name]}`);
  }
});

test("the engine root is three levels above lib where the engine is installed there, else /opt/codegraph", () => {
  // In the source tree (packages/daemon/docker/codegraph/base/lib), three levels up holds no engine.
  assert.equal(engineRoot({}), "/opt/codegraph");
  assert.equal(engineRoot({ CODEGRAPH_BASE_ENGINE_ROOT: "/elsewhere" }), "/elsewhere");
});

test("against the image's engine when it is installed: its package files and the pinned release", {
  skip: !installed,
}, () => {
  const facts = packageFacts(INSTALLED);
  const engine = readEngine(INSTALLED, {}).engine;
  assert.deepEqual(engine, {
    cli: facts.cli,
    extraction: facts.extraction,
    kind: "stock",
    schema: facts.schema,
    settings: {},
  });
  assert.equal(engine.cli, PINNED);
  assert.equal(engine.extraction, 29);
  assert.equal(engine.schema, 16);
});
