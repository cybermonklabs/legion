// Shared steps of c-r20's withdrawal rows: four bases of one repository in the file:// test pair, the withdraw tool run
// as the builder's test identity, worktrees made ready on a base, queries through codegraph-base read, and marks aged.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { MARKS_FILE } from "../lib/marks.mjs";
import { TEST_ACCOUNT } from "../lib/withdraw.mjs";
import { ENGINE, ID, index, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run } from "./helpers.mjs";

export const HISTORY = [
  { "a.ts": "a0\n", "b.py": "b0\n" },
  { "a.ts": "a1\n" },
  { "b.py": "b2\n" },
  { "c.go": "c3\n" },
];

export const PAIR = ["--test-buckets", "west,central"];

export const AS_TEST = { CODEGRAPH_BASES_TEST_IDENTITY: TEST_ACCOUNT };

export function withdraw(e, target, extra = {}) {
  const selector = target.length === 40 ? ["--commit", target] : ["--generation", target];
  return run(
    [
      "withdraw",
      "--repo",
      REPO,
      "--repository-id",
      String(ID),
      "--engine",
      ENGINE,
      ...selector,
      "--reason",
      "c-r20 test",
      "--requested-by",
      "tester",
      ...PAIR,
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
    ],
    { ...e, ...AS_TEST, ...extra }
  );
}

// A read action through codegraph-base read, as the launcher runs it.
export function query(e, checkout) {
  return run(["read", checkout, "--", "files", checkout], e);
}

export function receipt(checkout) {
  return JSON.parse(
    fs.readFileSync(path.join(checkout, ".codegraph", "base-receipt.json"), "utf8")
  );
}

export function marksFile(e) {
  return path.join(e.CODEGRAPH_BASES_STORE, MARKS_FILE);
}

// Moves every read of marks.json back by minutes, as if that much time had passed since the pod last read them.
export function age(e, minutes) {
  const marks = JSON.parse(fs.readFileSync(marksFile(e), "utf8"));
  for (const buckets of Object.values(marks))
    for (const read of Object.values(buckets)) if (read.readAt) read.readAt -= minutes * 60_000;
  fs.writeFileSync(marksFile(e), JSON.stringify(marks));
}

export function lastLine(text) {
  return text.trim().split("\n").at(-1) ?? "";
}

// Bases of commits 0..3 in both buckets, oldest first; gens[i] is the generation of commit i.
export async function fourBases() {
  const e = env();
  const source = repo(HISTORY);
  const gens = [];
  for (const commit of source.commits) {
    assert.equal(publish(e, source.dir, commit).code, 0);
    gens.push((await index(e, "west")).entries.at(-1).generation);
  }
  return { e, source, gens };
}

export function ready(e, source, commit) {
  const checkout = checkoutAt(source.dir, commit);
  const r = run(["prepare", checkout], e);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  return checkout;
}
