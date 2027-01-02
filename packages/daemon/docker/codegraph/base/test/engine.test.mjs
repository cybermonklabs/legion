// Rows for the stock engine identity: the object read from the installed engine, its canonical JSON and its hash.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import { test } from "node:test";
import {
  canonicalJson,
  ENGINE_SETTINGS,
  engineHash,
  engineRoot,
  readEngine,
} from "../lib/engine.mjs";
import { FAKE_ENGINE } from "./helpers.mjs";

test("reads the stock engine object from the installed engine", () => {
  const engine = readEngine(FAKE_ENGINE, {}).engine;
  assert.deepEqual(engine, {
    cli: "1.6.4",
    extraction: 29,
    kind: "stock",
    schema: 16,
    settings: {},
  });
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
  assert.equal(
    canonicalJson(a),
    '{"cli":"1.6.4","extraction":29,"kind":"stock","schema":16,"settings":{"A":"1","B":"2"}}'
  );
  assert.equal(engineHash(a), engineHash(b));
  assert.equal(engineHash(b), crypto.createHash("sha256").update(canonicalJson(b)).digest("hex"));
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
  assert.equal(readEngine(FAKE_ENGINE, { CODEGRAPH_DIR: ".x", HOME: "/h" }).hash, plain);
  const set = readEngine(FAKE_ENGINE, { CODEGRAPH_PARSE_TIMEOUT_MS: "5000" });
  assert.notEqual(set.hash, plain);
  assert.deepEqual(set.engine.settings, { CODEGRAPH_PARSE_TIMEOUT_MS: "5000" });
  assert.equal(
    readEngine(FAKE_ENGINE, { CODEGRAPH_PARSE_TIMEOUT_MS: "  " }).hash,
    plain,
    "a blank value is the default"
  );
});

test("lists the settings that CodeGraph 1.6.4 reads and that change what it extracts or resolves", () => {
  assert.deepEqual(ENGINE_SETTINGS, [
    "CODEGRAPH_AMBIGUOUS_NAME_CEILING",
    "CODEGRAPH_KERNEL",
    "CODEGRAPH_KERNEL_CFNPTR",
    "CODEGRAPH_KERNEL_LANGS",
    "CODEGRAPH_KERNEL_PATH",
    "CODEGRAPH_PARSE_TIMEOUT_MS",
    "CODEGRAPH_PY_ATTR_RETRY_CEILING",
    "CODEGRAPH_VALUE_REFS",
  ]);
});

test("a different extraction version is a different engine", () => {
  const before = readEngine(FAKE_ENGINE, {}).hash;
  process.env.FAKE_EXTRACTION_VERSION = "30";
  try {
    // The engine module is read once per process; a fresh read of the value comes from a new process.
    const out = execFileSync(
      process.execPath,
      [
        "--input-type=module",
        "-e",
        `import { readEngine } from ${JSON.stringify(new URL("../lib/engine.mjs", import.meta.url).href)}; console.log(readEngine(${JSON.stringify(FAKE_ENGINE)}, {}).hash)`,
      ],
      { encoding: "utf8", env: process.env }
    ).trim();
    assert.notEqual(out, before);
  } finally {
    delete process.env.FAKE_EXTRACTION_VERSION;
  }
});

test("the engine root is three levels above lib where the engine is installed there, else /opt/codegraph", () => {
  // In the source tree (packages/daemon/docker/codegraph/base/lib), three levels up holds no engine.
  assert.equal(engineRoot({}), "/opt/codegraph");
  assert.equal(engineRoot({ CODEGRAPH_BASE_ENGINE_ROOT: "/elsewhere" }), "/elsewhere");
});

test("against the image's engine when it is installed: 1.6.4, extraction 29, schema 16", {
  skip: !fs.existsSync("/opt/codegraph/lib/dist/extraction/extraction-version.js"),
}, () => {
  const engine = readEngine("/opt/codegraph", {}).engine;
  assert.equal(engine.cli, "1.6.4");
  assert.equal(engine.extraction, 29);
  assert.equal(engine.schema, 16);
  assert.equal(engine.kind, "stock");
});
