// Shared steps of the end-to-end rows: the fake engine, the file:// backend and the builder run as the Job runs it.

import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { readEngine } from "../lib/engine.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import { FAKE_ENGINE, git, run } from "./helpers.mjs";

export const REPO = "github.com/cybermonklabs/legion";
export const ID = 1146927990;
export const ENGINE = readEngine(FAKE_ENGINE, {}).hash;
export const HISTORY = [
  { "a.ts": "a1\n", "b.ts": "b1\n", "c.py": "c1\n", "e.ts": "e1\n" },
  { "a.ts": "a2\n", "d.go": "d1\n" },
  { "b.ts": "b3\n", "c.py": null },
  { "e.ts": "e4\n" },
];

export function bucketsOf(e) {
  return e.CODEGRAPH_BASES_BACKEND.slice("file://".length);
}

// The builder's Google account, which a test with a file:// backend names in CODEGRAPH_BASES_TEST_IDENTITY (c-r10).
export const BUILDER = "codegraph-base-builder@theorem-agent-infra.iam.gserviceaccount.com";

// Publishes a base of source's commit to the row's test buckets, as the builder Job does, as the builder's account.
export function publish(e, source, commit, extra = []) {
  git(source, "update-ref", "refs/heads/main", commit);
  const result = run(
    [
      "build",
      "--repo",
      REPO,
      "--repository-id",
      String(ID),
      "--branch",
      "main",
      "--test-buckets",
      "west,central",
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${source}`,
      "--job",
      "cgb-test",
      ...extra,
    ],
    { CODEGRAPH_BASES_TEST_IDENTITY: BUILDER, ...e }
  );
  return result;
}

export async function index(e, bucket = "west") {
  const backend = createFileBackend(bucketsOf(e));
  const got = await backend.read(
    bucket,
    objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index
  );
  return got ? { ...JSON.parse(got.data), objectGeneration: got.generation } : null;
}

// Rewrites the newest entry's manifest to claim commit, and points the entry at the new manifest's digest.
export async function claimCommit(e, bucket, commit) {
  const backend = createFileBackend(bucketsOf(e));
  const name = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
  const current = await backend.read(bucket, name);
  const idx = JSON.parse(current.data);
  const entry = idx.entries.at(-1);
  const manifest = JSON.parse(
    (
      await backend.read(bucket, entry.manifest.object, {
        generation: entry.manifest.objectGeneration,
      })
    ).data
  );
  manifest.commit = commit;
  const bytes = Buffer.from(JSON.stringify(manifest));
  const put = await backend.upload(
    bucket,
    entry.manifest.object,
    { data: bytes },
    { ifGenerationMatch: entry.manifest.objectGeneration }
  );
  entry.manifest = {
    ...entry.manifest,
    objectGeneration: put.generation,
    size: bytes.length,
    sha256: crypto.createHash("sha256").update(bytes).digest("hex"),
  };
  await backend.upload(
    bucket,
    name,
    { data: Buffer.from(JSON.stringify(idx)) },
    { ifGenerationMatch: current.generation }
  );
}

export function flipByte(e, bucket, object, generation) {
  const file = path.join(bucketsOf(e), bucket, "objects", object, String(generation));
  const bytes = fs.readFileSync(file);
  bytes[Math.floor(bytes.length / 2)] ^= 0x01;
  fs.chmodSync(file, 0o644);
  fs.writeFileSync(file, bytes);
}
