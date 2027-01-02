// Spec v45 R35's full build time is the longest full build the service ever recorded for the repository. builds.json
// keeps only the last 100 builds for display, so the longest is kept apart from it: it stays the bound's full build time
// after 100 shorter builds and across a restart, and a data root written before it was kept apart takes the longest of
// builds.json (review finding H10).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { tmpdir } from "./helpers.mjs";
import { ID, quickService, sharedGitHub } from "./quick-service.mjs";

// An initial build time unlike every recorded one, so a bound that fell back to it shows.
const SETTINGS = { initialBuildSeconds: 60 };
const bound = (q) => {
  const d = q.repoStatus().defaultBranch;
  return [d.longestFullBuildMs, d.longestFullBuildSource, d.boundMs];
};

let shared; // one upstream and fake GitHub for the file's services
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

test("a 900,000 ms build stays the full build time after 100 builds of 1,000 ms, and after a restart", async () => {
  const q = await quickService({ shared, settings: SETTINGS });
  let again = null;
  try {
    const { c2, c3 } = q.up.commits;
    q.setMain(c2);
    q.install(c2, "tree-c2");
    assert.equal((await q.ask("")).body.commit, c2, "c2 is seen as the default head");
    q.service.store.noteBuild(ID, { commit: c2, ms: 900_000 });
    for (let i = 0; i < 100; i++) q.service.store.noteBuild(ID, { commit: c3, ms: 1_000 });
    const listed = q.repoStatus().defaultBranch.fullBuilds;
    assert.equal(listed.length, 100, "the display list keeps the last 100 builds");
    assert.ok(
      listed.every((b) => b.ms === 1_000),
      "the 900,000 ms build has left the list"
    );
    assert.deepEqual(bound(q), [900_000, "recorded", 1_800_000]);

    // main moves to c3, which is not ready: c2, last seen as head 1,000 s ago, is within 2 x 900 s, not 2 x 1 s.
    q.setMain(c3);
    q.clock.offset += 1_000_000;
    const r = await q.ask("");
    assert.deepEqual(
      [r.status, r.body.commit, r.body.requestedCommit],
      [200, c2, c3],
      JSON.stringify(r.body)
    );
    await q.stop();

    again = await quickService({
      shared,
      settings: { ...SETTINGS, dataRoot: q.settings.dataRoot },
    });
    assert.deepEqual(bound(again), [900_000, "recorded", 1_800_000], "after a restart");
  } finally {
    await (again ?? q).stop().catch(() => {});
  }
});

test("a data root from before the longest build was kept apart takes the longest of builds.json, and keeps it", async () => {
  const dataRoot = tmpdir("cgq-data.");
  const file = path.join(dataRoot, "trees", String(ID), "builds.json");
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(
    file,
    `${JSON.stringify([
      { commit: "a".repeat(40), ms: 5_000, at: 1 },
      { commit: "b".repeat(40), ms: 900_000, at: 2 },
      { commit: "c".repeat(40), ms: 7_000, at: 3 },
    ])}\n`
  );
  const q = await quickService({ shared, settings: { ...SETTINGS, dataRoot } });
  let again = null;
  try {
    assert.deepEqual(bound(q), [900_000, "recorded", 1_800_000]);
    for (let i = 0; i < 100; i++)
      q.service.store.noteBuild(ID, { commit: "d".repeat(40), ms: 1_000 });
    assert.deepEqual(bound(q), [900_000, "recorded", 1_800_000], "after 100 builds of 1,000 ms");
    await q.stop();
    again = await quickService({ shared, settings: { ...SETTINGS, dataRoot } });
    assert.deepEqual(bound(again), [900_000, "recorded", 1_800_000], "after a restart");
  } finally {
    await (again ?? q).stop().catch(() => {});
  }
});
