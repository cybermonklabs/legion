// A builder pod's publish, for the rows that run against the fake Cloud Storage server, where `codegraph-base build`
// cannot run (it fetches its source from github.com alone, and only a file:// backend takes a test's source): the
// tool's publish of one built base to each bucket of the pair at once, under the generation name build gives a pod
// (podGeneration), with the tip fetched when the pod starts. The tool is the one at spec.root: the tool itself, or a
// negative control's copy. When spec.branch names a file, the pod reads the branch again (publish's retip) from it:
// the commit the file holds, or a failed read when the file cannot be read. Prints { generation, state, buckets } as
// build does, and exits 1 when a bucket failed.
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";

const spec = JSON.parse(process.env.CGB_POD);
const lib = (file) => import(pathToFileURL(path.join(spec.root, "lib", file)).href);
const { podGeneration, publish } = await lib("build.mjs");
const { createGcsBackend } = await lib("gcs.mjs");
const { objectNames } = await lib("model.mjs");

const sha256 = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");
const observedAt = Date.now();
const backend = createGcsBackend({ endpoint: spec.endpoint, token: async () => spec.token });
const generation = podGeneration();
const manifestBytes = Buffer.from(`${JSON.stringify({ generation, commit: spec.commit })}\n`);
const database = crypto.randomBytes(256);
fs.mkdirSync(spec.workdir, { recursive: true });
const compressed = path.join(spec.workdir, "codegraph.db.zst");
fs.writeFileSync(compressed, database);
const names = objectNames(spec.repo, spec.repositoryId, spec.engine, generation);
const retip = spec.branch
  ? () => {
      const readAt = Date.now();
      try {
        return { commit: fs.readFileSync(spec.branch, "utf8").trim(), readAt };
      } catch {
        return null;
      }
    }
  : null;
const buckets = {};
await Promise.all(
  Object.entries(spec.buckets).map(async ([region, bucket]) => {
    try {
      buckets[region] = await publish({
        backend,
        bucket,
        names,
        manifestBytes,
        manifestDigest: { size: manifestBytes.length, sha256: sha256(manifestBytes) },
        compressed,
        packed: { size: database.length, sha256: sha256(database) },
        raw: { size: 512, sha256: sha256(Buffer.from(generation)) },
        tip: { commit: spec.commit, tree: spec.tree, observedAt },
        generation,
        created: new Date(observedAt).toISOString(),
        job: spec.job,
        opts: { repo: spec.repo, repositoryId: spec.repositoryId },
        engine: { cli: "1.6.4", settings: {} },
        hash: spec.engine,
        retip,
      });
    } catch (error) {
      buckets[region] = { result: "failed", reason: String(error.message || error) };
    }
  })
);
const results = Object.values(buckets).map((b) => b.result);
const state = results.includes("failed")
  ? "failed"
  : results.includes("published")
    ? "published"
    : results.every((r) => r === "skipped")
      ? "skipped"
      : "superseded";
process.stdout.write(`${JSON.stringify({ generation, state, buckets })}\n`);
process.exit(state === "failed" ? 1 : 0);
