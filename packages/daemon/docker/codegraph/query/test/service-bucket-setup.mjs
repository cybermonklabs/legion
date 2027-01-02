// What the service-bucket*.test.mjs files share: a fake GCS with f1's bases of legion's c3, a fake metadata server
// whose token GCS accepts, and services that read those buckets (startService of service-setup.mjs).
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { readEngine } from "../src/buckets.mjs";
import { seal } from "../src/seal.mjs";
import {
  fakeGcs,
  fakeMetadata,
  GIT_ENV,
  git,
  publishBase,
  STOCK_ROOT,
  tmpdir,
  writeBaseIndex,
} from "./helpers.mjs";
import {
  assertCleanLogs,
  githubFixture,
  ID,
  LEGION,
  sleep,
  startService,
  stockCli,
} from "./service-setup.mjs";

// realBase: the base is the sealed full stock index of c3 (a clone, a stock init, seal), and reference holds the stock
// CLI's answers on a fresh index of c3; else the base is bytes that no service may install, and there is no reference.
export async function bucketFixture({ realBase = true } = {}) {
  const f = {
    services: [],
    gcs: await fakeGcs({ token: "gcs-token" }),
    metadata: await fakeMetadata("gcs-token"),
  };
  f.engine = readEngine(STOCK_ROOT);
  f.github = githubFixture();
  const { c3 } = f.github.up.commits;

  // A service that reads bases from the buckets, in their order.
  f.serviceOf = async (buckets, { prefetchMs = 0 } = {}) => {
    const s = await startService({
      github: f.github,
      settings: { buckets, gcsEndpoint: f.gcs.endpoint, metadataHost: f.metadata.host, prefetchMs },
    });
    f.services.push(s);
    return s;
  };

  // The tree ID of c3, which a base the service may install names.
  f.tree = git(f.github.up.bare, "rev-parse", `${c3}^{tree}`);

  // A base of c3 in the bucket, and an index that lists it alone; options as publishBase's (fault, generation, tree).
  f.publish = (bucket, options = {}) => {
    const entry = publishBase(f.gcs, f.engine, {
      bucket,
      repo: LEGION,
      repositoryId: ID,
      commit: c3,
      tree: f.tree,
      raw: f.raw,
      ...options,
    });
    writeBaseIndex(f.gcs, f.engine, { bucket, repo: LEGION, repositoryId: ID, entries: [entry] });
    return entry;
  };
  f.writeIndex = (bucket, entries) =>
    writeBaseIndex(f.gcs, f.engine, { bucket, repo: LEGION, repositoryId: ID, entries });

  // The GCS reads of one object (its name is URL-encoded in the request path).
  f.objectReads = (object) =>
    f.gcs.requests.filter((q) => q.includes(encodeURIComponent(object))).length;

  f.close = async () => {
    for (const s of f.services) await s.stop();
    await f.gcs.close();
    await f.metadata.close();
  };

  f.assertCleanLogs = () => {
    for (const s of f.services) assertCleanLogs(s, ["gcs-token", `v1/${LEGION}`]);
  };

  if (!realBase) {
    f.raw = Buffer.from("SQLite format 3\u0000 not a database any service may install");
    return f;
  }
  const tree = path.join(tmpdir("cgq-base-tree."), "legion");
  execFileSync("git", ["clone", "--quiet", f.github.up.bare, tree], { env: GIT_ENV });
  git(tree, "checkout", "--quiet", "--detach", c3);
  const s = await f.serviceOf([]);
  let init;
  [f.reference, init] = await Promise.all([
    s.reference(c3),
    stockCli(["init", "--yes", "--local-only", "."], tree),
  ]);
  assert.equal(init.exitCode, 0, init.stderr);
  const db = path.join(tree, ".codegraph", "codegraph.db");
  seal(db);
  f.raw = fs.readFileSync(db);
  return f;
}

// The service's log lines of one event, parsed.
export const events = (s, event) =>
  s.logs.map((l) => JSON.parse(l)).filter((l) => l.event === event);

// The refusals a service logged for bases of the buckets: [{ state, field }].
export const refusals = (s) => events(s, "bucket").map(({ state, field }) => ({ state, field }));

export async function waitFor(check, what, timeoutMs = 30_000) {
  const started = Date.now();
  while (!check()) {
    if (Date.now() - started > timeoutMs) throw new Error(`not in time: ${what}`);
    await sleep(50);
  }
}
