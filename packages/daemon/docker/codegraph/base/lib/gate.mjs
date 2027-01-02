// gate: may a consumer image move to its engine (INFRA-6812 R12)? It runs inside the consumer image, so it reads that
// image's own engine: the engine object from the pinned package files, under the consumer's settings (the image's
// environment and the CODEGRAPH_* lines of --env-file), and every CODEGRAPH_* name in the engine's source, each of
// which must be classified (engine-settings.mjs). Then each repository of the newest list needs a usable base of that
// engine in each bucket: the index lists it, no bucket's index withdraws it, and its manifest and database exist at the
// object generations and sizes that the index names.
//
//   gate (--production-buckets|--test-buckets) <us-west1>,<us-central1> [--env-file F] [--backend file://D]
//        [--unchanged-from <engine hash>] [--label <engine hash>] [--image <ref>]
//
// Prints one JSON line per (repository, bucket) and a summary line. Exit 0 pass, 1 fail, 2 usage error. A failure
// prints on stderr the two-phase steps that let the engine through.
import fs from "node:fs";
import { loadConfig } from "./config.mjs";
import { engineRoot, readEngine } from "./engine.mjs";
import { coverage } from "./engine-settings.mjs";
import { indexWithdrawals } from "./marks.mjs";
import {
  indexName,
  newestSources,
  objectNames,
  ROLE_NAME,
  SOURCES_NAME,
  validEngineHash,
} from "./model.mjs";
import { openBackend, readJson } from "./store.mjs";

class Usage extends Error {}

export function parseGateArgs(args) {
  const opts = {};
  for (let i = 0; i < args.length; i++) {
    const flag = args[i];
    const value = () => {
      if (i + 1 >= args.length) throw new Usage(`${flag} needs a value`);
      return args[++i];
    };
    if (flag === "--production-buckets" || flag === "--test-buckets") {
      if (opts.role) throw new Usage("name one bucket pair");
      opts.role = flag === "--production-buckets" ? "production" : "test";
      const pair = value().split(",");
      if (pair.length !== 2 || !pair[0] || !pair[1] || pair[0] === pair[1])
        throw new Usage(`${flag} takes <us-west1 bucket>,<us-central1 bucket>`);
      opts.buckets = { "us-west1": pair[0], "us-central1": pair[1] };
    } else if (flag === "--env-file") opts.envFile = value();
    else if (flag === "--backend") opts.backend = value();
    else if (flag === "--unchanged-from") opts.unchangedFrom = value();
    else if (flag === "--label") opts.label = value();
    else if (flag === "--image") opts.image = value();
    else throw new Usage(`unknown argument at position ${i + 1}`);
  }
  if (!opts.role) throw new Usage("name the bucket pair: --production-buckets or --test-buckets");
  for (const name of ["unchangedFrom", "label"])
    if (opts[name] !== undefined && !validEngineHash(opts[name]))
      throw new Usage(
        `--${name === "label" ? "label" : "unchanged-from"} takes a 64-hex engine hash`
      );
  return opts;
}

// The CODEGRAPH_* settings of an env file (KEY=VALUE lines, # comments): the deployment's pod environment, which
// overrides the image's own.
export function envFileSettings(file) {
  const out = {};
  for (const raw of fs.readFileSync(file, "utf8").split(/\r?\n/)) {
    const line = raw.replace(/^\uFEFF/, "").trim();
    if (!line || line.startsWith("#")) continue;
    const at = line.indexOf("=");
    if (at <= 0) throw new Usage(`${file}: a line without KEY=VALUE`);
    const key = line.slice(0, at).trim();
    if (key.startsWith("CODEGRAPH_")) out[key] = line.slice(at + 1);
  }
  return out;
}

// The newest usable entry of index in bucket, or { reason } naming why there is none.
async function usable(backend, bucket, repo, repositoryId, engineHash, index, withdrawn) {
  const entries = index?.entries ?? [];
  const reasons = [];
  for (let i = entries.length - 1; i >= 0; i--) {
    const entry = entries[i];
    if (withdrawn.has(entry.generation)) {
      reasons.push("withdrawn");
      continue;
    }
    let names;
    try {
      names = objectNames(repo, repositoryId, engineHash, entry.generation);
    } catch {
      reasons.push("invalid-entry");
      continue;
    }
    let missing = null;
    for (const part of ["manifest", "database"]) {
      const ref = entry[part];
      if (!ref || ref.object !== names[part]) {
        missing = "object-name";
        break;
      }
      const stat = await backend.stat(bucket, ref.object, { generation: ref.objectGeneration });
      if (!stat) {
        missing = `${part}-missing`;
        break;
      }
      if (stat.size !== ref.size) {
        missing = `${part}-size`;
        break;
      }
    }
    if (missing) {
      reasons.push(missing);
      continue;
    }
    return { entry };
  }
  return { reason: entries.length === 0 ? "no-base" : [...new Set(reasons)].join(",") };
}

export async function runGate(
  opts,
  env = process.env,
  out = (line) => process.stdout.write(`${line}\n`)
) {
  const root = engineRoot(env);
  const settings = opts.envFile ? envFileSettings(opts.envFile) : {};
  const { engine, hash } = readEngine(root, { ...env, ...settings });
  const scan = coverage(root);
  const rows = [];
  const emit = (row) => {
    rows.push(row);
    out(JSON.stringify(row));
  };
  out(
    JSON.stringify({
      kind: "engine",
      engineHash: hash,
      engine,
      settingsRead: scan.read.length,
      engineSettingsRead: scan.engine,
      unclassified: scan.unclassified,
      stale: scan.stale,
      note: scan.read.length === 0 ? "the engine source reads no CODEGRAPH_ setting" : undefined,
    })
  );
  const failures = [];
  if (!scan.ok) failures.push("settings-unreviewed");
  if (opts.label && opts.label !== hash) failures.push("label-mismatch");
  if (failures.length === 0 && opts.unchangedFrom === hash) {
    out(
      JSON.stringify({
        kind: "summary",
        state: "pass",
        reason: "engine-unchanged",
        engineHash: hash,
      })
    );
    return { state: "pass", hash, rows };
  }
  const backend = openBackend(opts.backend || env.CODEGRAPH_BASES_BACKEND || "gcs", env);
  const buckets = Object.entries(opts.buckets);
  let sources = loadConfig(env).sources;
  for (const [region, bucket] of buckets) {
    try {
      const role = await readJson(backend, bucket, ROLE_NAME);
      if (role?.value?.role !== opts.role) {
        emit({
          kind: "bucket",
          bucket,
          region,
          state: "fail",
          reason: `role ${role?.value?.role ?? "none"}`,
        });
        failures.push("bucket-role");
      }
      const listed = await readJson(backend, bucket, SOURCES_NAME);
      if (listed) sources = newestSources(sources, listed.value);
    } catch (error) {
      emit({
        kind: "bucket",
        bucket,
        region,
        state: "unknown",
        reason: `unreadable: ${error.message}`,
      });
      failures.push("bucket-unreadable");
    }
  }
  for (const source of sources.sources) {
    const { repo, repositoryId } = source;
    const name = indexName(repo, repositoryId, hash);
    const indexes = {};
    const withdrawn = new Set();
    for (const [, bucket] of buckets) {
      try {
        const got = await readJson(backend, bucket, name);
        indexes[bucket] = got ? got.value : null;
        for (const g of indexWithdrawals(got?.value)) withdrawn.add(g);
      } catch (error) {
        indexes[bucket] = { error: error.message };
      }
    }
    for (const [region, bucket] of buckets) {
      const base = { kind: "base", repo, repositoryId, bucket, region, engineHash: hash };
      const index = indexes[bucket];
      if (index?.error) {
        emit({ ...base, state: "unknown", reason: `index unreadable: ${index.error}` });
        failures.push("index-unreadable");
        continue;
      }
      let found;
      try {
        found = await usable(backend, bucket, repo, repositoryId, hash, index, withdrawn);
      } catch (error) {
        emit({ ...base, state: "unknown", reason: `object unreadable: ${error.message}` });
        failures.push("object-unreadable");
        continue;
      }
      if (found.entry)
        emit({
          ...base,
          state: "usable",
          generation: found.entry.generation,
          commit: found.entry.commit,
        });
      else {
        emit({ ...base, state: "missing", reason: found.reason });
        failures.push("base-missing");
      }
    }
  }
  if (sources.sources.length === 0) failures.push("no-listed-repository");
  const state = failures.length === 0 ? "pass" : "fail";
  out(
    JSON.stringify({ kind: "summary", state, engineHash: hash, failures: [...new Set(failures)] })
  );
  return { state, hash, rows, failures };
}

export function twoPhaseSteps(hash, image) {
  return [
    `CodeGraph engine gate: engine ${hash} has no usable base of every listed repository in both buckets, so no consumer may move to it (INFRA-6812 R12).`,
    "To let it through:",
    `  1. The candidate image ${image || "(this image, by digest)"} is already pushed under a tag that no consumer follows.`,
    `  2. In theorem-labs/agent-infra, add {"hash":"${hash}","image":"<that image's digest>"} to the CodeGraph bases trigger's engines and merge it.`,
    "  3. Wait until the trigger's builder Jobs list a base of each repository in both buckets (about one full build).",
    "  4. Re-run this job: the gate then passes and the consumer tag or pin goes out.",
  ].join("\n");
}

export async function main(args, env = process.env) {
  let opts;
  try {
    opts = parseGateArgs(args);
  } catch (error) {
    if (!(error instanceof Usage)) throw error;
    process.stderr.write(`codegraph-base gate: ${error.message}\n`);
    return 2;
  }
  const result = await runGate(opts, env);
  if (result.state === "pass") return 0;
  process.stderr.write(`${twoPhaseSteps(result.hash, opts.image)}\n`);
  return 1;
}

// engine [--env-file F] [--hash]: the engine this image runs under its environment (and the file's CODEGRAPH_*
// settings), with the coverage of the settings its source reads. --hash prints the hash alone (for an image label).
export async function engineMain(args, env = process.env) {
  let envFile = null;
  let hashOnly = false;
  for (let i = 0; i < args.length; i++) {
    if (args[i] === "--env-file" && i + 1 < args.length) envFile = args[++i];
    else if (args[i] === "--hash") hashOnly = true;
    else {
      process.stderr.write(`codegraph-base engine: unknown argument at position ${i + 1}\n`);
      return 2;
    }
  }
  const root = engineRoot(env);
  const settings = envFile ? envFileSettings(envFile) : {};
  const { engine, hash } = readEngine(root, { ...env, ...settings });
  const scan = coverage(root);
  if (hashOnly) process.stdout.write(`${hash}\n`);
  else
    process.stdout.write(
      `${JSON.stringify({ engineHash: hash, engine, engineSettingsRead: scan.engine, unclassified: scan.unclassified, stale: scan.stale })}\n`
    );
  return scan.ok ? 0 : 1;
}
