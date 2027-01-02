// The stock engine: its identity (the object and hash that name a chain of bases) and the functions of its own that
// the checks use, read from the installed CodeGraph bundle (/opt/codegraph beside this tool).
import crypto from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const require = createRequire(import.meta.url);

// The environment settings that CodeGraph 1.6.4 reads and that change what it extracts or resolves (read from
// lib/dist: extraction/index.js, extraction/parse-budget.js, extraction/tree-sitter.js, extraction/kernel/*.js,
// resolution/name-matcher.js, resolution/c-fnptr-synthesizer.js, index.js). CODEGRAPH_NO_REBIND=1 turns off sync's
// rebinding of resolution edges, the Python attribute retry among them. Settings of the UI, the daemon, worker counts
// and timings change no stored row. Only a set value enters the hash, so an unset one keeps the engine's hash.
export const ENGINE_SETTINGS = [
  "CODEGRAPH_AMBIGUOUS_NAME_CEILING",
  "CODEGRAPH_KERNEL",
  "CODEGRAPH_KERNEL_CFNPTR",
  "CODEGRAPH_KERNEL_LANGS",
  "CODEGRAPH_KERNEL_PATH",
  "CODEGRAPH_NO_REBIND",
  "CODEGRAPH_PARSE_TIMEOUT_MS",
  "CODEGRAPH_PY_ATTR_RETRY_CEILING",
  "CODEGRAPH_VALUE_REFS",
];

// The installed CodeGraph bundle: CODEGRAPH_BASE_ENGINE_ROOT, else the directory three above this file where it holds
// the engine (installed: /opt/codegraph/libexec/codegraph-base/lib -> /opt/codegraph), else /opt/codegraph (the tool
// run from a checkout of its source).
export function engineRoot(env = process.env) {
  if (env.CODEGRAPH_BASE_ENGINE_ROOT) return env.CODEGRAPH_BASE_ENGINE_ROOT;
  const beside = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..", "..");
  return fs.existsSync(path.join(beside, "lib", "dist", "extraction")) ? beside : "/opt/codegraph";
}

// CodeGraph's own launcher, which the image moves to libexec; CODEGRAPH_BASE_CLI names another.
export function codegraphCli(env = process.env) {
  return env.CODEGRAPH_BASE_CLI || path.join(engineRoot(env), "libexec", "codegraph");
}

// JSON with sorted keys and no spaces: the canonical form the engine hash is taken over.
export function canonicalJson(value) {
  if (Array.isArray(value)) return `[${value.map(canonicalJson).join(",")}]`;
  if (value && typeof value === "object")
    return `{${Object.keys(value)
      .sort()
      .map((key) => `${JSON.stringify(key)}:${canonicalJson(value[key])}`)
      .join(",")}}`;
  return JSON.stringify(value);
}

// The engine object with its keys in canonical order, so JSON.stringify of it is its canonical JSON (and s2's
// ManifestEngineHash of it, which keeps the member order, is the same hash).
function sorted(value) {
  if (Array.isArray(value)) return value.map(sorted);
  if (value && typeof value === "object")
    return Object.fromEntries(
      Object.keys(value)
        .sort()
        .map((key) => [key, sorted(value[key])])
    );
  return value;
}

export function engineHash(engine) {
  return crypto.createHash("sha256").update(canonicalJson(engine)).digest("hex");
}

// { engine, hash } of the bundle at root under env: {cli, extraction, kind: "stock", schema, settings}.
export function readEngine(root = engineRoot(), env = process.env) {
  const dist = path.join(root, "lib", "dist");
  const cli = JSON.parse(fs.readFileSync(path.join(root, "package.json"), "utf8")).version;
  const { EXTRACTION_VERSION } = require(path.join(dist, "extraction", "extraction-version.js"));
  const { CURRENT_SCHEMA_VERSION } = require(path.join(dist, "db", "migrations.js"));
  if (!cli || !Number.isInteger(EXTRACTION_VERSION) || !Number.isInteger(CURRENT_SCHEMA_VERSION))
    throw Object.assign(new Error("cannot read the engine's version"), {
      code: "engine-unreadable",
    });
  const settings = {};
  for (const name of ENGINE_SETTINGS) {
    const value = env[name]?.trim();
    if (value) settings[name] = value;
  }
  const engine = sorted({
    cli,
    extraction: EXTRACTION_VERSION,
    kind: "stock",
    schema: CURRENT_SCHEMA_VERSION,
    settings,
  });
  return { engine, hash: engineHash(engine) };
}

// The engine's own functions that the checks use, with its identity: scanDirectory (the file set sync uses),
// hashContent, and readForHash, which reads a file as sync does (readSourceOrStamp in extraction/index.js): an
// oversize file is its size stamp, an MPEG transport stream named .ts is null (CodeGraph stores no row for it).
export function loadEngine(root = engineRoot(), env = process.env) {
  const dist = path.join(root, "lib", "dist");
  const extraction = require(path.join(dist, "extraction", "index.js"));
  const limits = require(path.join(dist, "file-limits.js"));
  const grammars = require(path.join(dist, "extraction", "grammars.js"));
  const identity = readEngine(root, env);
  const readForHash = (file, relative) => {
    const { stats, bytes } = limits.readBoundedSourceSync(file);
    if (bytes === null) return { stats, content: limits.oversizeStamp(stats.size) };
    if (
      grammars.hasMpegTsExtension(relative) &&
      grammars.isMpegTransportStream(bytes.subarray(0, grammars.MPEG_TS_SNIFF_BYTES))
    )
      return { stats, content: null };
    return { stats, content: bytes.toString("utf8") };
  };
  return {
    ...identity,
    scanDirectory: (dir) => extraction.scanDirectory(dir),
    hashContent: (content) => extraction.hashContent(content),
    readForHash,
  };
}
