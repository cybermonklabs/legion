// c-r7-retention (R7): the builder's retention step, which runs at each publish, against a fake bucket that applies
// the rendered lifecycle rules (test/fixtures/lifecycle-rules.json, the test pair's rule) as its fake clock moves.
//   arm 1  A repository with no push for 100 days keeps its newest base listed and present.
//   arm 2  After 25 publishes of another repository, its index lists the newest 20.
//   arm 3  The objects of the 5 older bases stay for 24 h after they leave the index, and the next retention step
//          after that deletes them; their retired records then go.
//   arm 4  The objects of a stopped pod that no index lists are deleted by the next retention step more than 24 h
//          after their creation.
// Each negative control runs the scenario with the defect the check names (a rendered rule, or a copy of the tool from
// test/mutant.mjs), and the scenario must fail at that arm.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { describe, test } from "node:test";
import { objectNames, runReceiptName } from "../lib/model.mjs";
import { fakeGcs } from "./fake-gcs.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { HERE, tmpdir } from "./helpers.mjs";
import { mutant, REAL } from "./mutant.mjs";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const STEP = 10 * MINUTE;
const RULES = JSON.parse(
  fs.readFileSync(path.join(HERE, "fixtures", "lifecycle-rules.json"), "utf8")
);
const QUIET = { repo: "github.com/theorem-labs/agent-infra", repositoryId: 1418087578 };
const BUSY = { repo: REPO, repositoryId: ID };
const hex = (n) => crypto.randomBytes(n / 2).toString("hex");
const sha256 = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");

// The defects of the negative controls.
const DEFECTS = {
  // A rendered rule that also deletes base objects by age.
  byAge: {
    rule: [
      ...RULES.test.rule,
      { action: { type: "Delete" }, condition: { age: 30, matchesPrefix: ["v1/"] } },
    ],
  },
  // A retention step that keeps every entry.
  keepAll: () =>
    mutant({
      file: "lib/model.mjs",
      from: "export const KEEP_ENTRIES = 20;",
      to: "export const KEEP_ENTRIES = Number.POSITIVE_INFINITY;",
    }),
  // A retention step that deletes the objects of an entry at once when it leaves the index.
  atOnce: () =>
    mutant({
      file: "lib/model.mjs",
      from: "now - Date.parse(record.leftAt) >= RETIRED_GRACE_MS",
      to: "true",
    }),
  // A retention step that deletes no orphan generation.
  noOrphans: () =>
    mutant({
      file: "lib/build.mjs",
      from: "at - object.timeCreated > ORPHAN_GRACE_MS",
      to: "false",
    }),
};

// The whole timeline of the check against lib and the bucket's rules. Each arm's failure starts "arm <n>: ".
async function scenario(lib, rules = RULES.test) {
  const { publish, retain } = await lib.import("lib/build.mjs");
  const { createGcsBackend } = await lib.import("lib/gcs.mjs");
  const gcs = fakeGcs();
  const backend = createGcsBackend({
    endpoint: await gcs.listen(),
    token: async () => gcs.state.token,
  });
  const now = gcs.clock.now;
  // The clock moves at most a day at a time, and the bucket applies its rules at each move.
  const advance = (ms) => {
    for (let left = ms; left > 0; left -= DAY) {
      gcs.clock.advance(Math.min(left, DAY));
      gcs.applyLifecycle(rules);
    }
  };
  const dir = tmpdir("cgb-c-r7.");
  // A base of source built and published now, as the builder publishes it.
  const publishBase = async (source) => {
    const generation = crypto.randomUUID();
    const names = objectNames(source.repo, source.repositoryId, ENGINE, generation);
    const manifestBytes = Buffer.from(`{"generation":"${generation}"}\n`);
    const compressed = path.join(dir, `${generation}.zst`);
    const bytes = crypto.randomBytes(64);
    fs.writeFileSync(compressed, bytes);
    const result = await publish({
      backend,
      bucket: "west",
      names,
      manifestBytes,
      manifestDigest: { size: manifestBytes.length, sha256: sha256(manifestBytes) },
      compressed,
      packed: { size: bytes.length, sha256: sha256(bytes) },
      raw: { size: 128, sha256: sha256(bytes) },
      tip: { commit: hex(40), tree: hex(40), observedAt: now() },
      generation,
      created: new Date(now()).toISOString(),
      job: "cgb-test",
      opts: source,
      engine: { cli: "1.6.4", settings: {} },
      hash: ENGINE,
      config: { sources: { revision: 1, sources: [] } },
      now,
    });
    assert.equal(result.result, "published");
    return { generation, names, at: now(), ...source };
  };
  const index = (source) => {
    const live = gcs.live(
      "west",
      objectNames(source.repo, source.repositoryId, ENGINE, crypto.randomUUID()).index
    );
    return live ? JSON.parse(live.data) : null;
  };
  // The versions of a base's objects the bucket holds.
  const held = (base) =>
    gcs.versions("west", base.names.manifest).length +
    gcs.versions("west", base.names.database).length;
  // Whether the objects an index entry names live at the generations it names.
  const present = (entry) =>
    [entry.manifest, entry.database].every((part) =>
      gcs.versions("west", part.object).some((v) => v.generation === part.objectGeneration)
    );
  const step = () => retain({ backend, bucket: "west", ...BUSY, hash: ENGINE, now });
  try {
    // arm 1: the quiet repository publishes once, with its run receipt, and then has no push for 100 days.
    const quiet = await publishBase(QUIET);
    const receipt = runReceiptName(
      QUIET.repo,
      QUIET.repositoryId,
      ENGINE,
      "cgb-quiet",
      crypto.randomUUID()
    );
    gcs.put("west", receipt, "{}\n");
    advance(100 * DAY);
    const quietListed = () => {
      const entry = index(QUIET)?.entries.at(-1);
      assert.equal(
        entry?.generation,
        quiet.generation,
        "arm 1: the quiet repository's newest base stays listed"
      );
      assert.ok(present(entry), "arm 1: the quiet repository's newest base stays present");
    };
    assert.equal(
      gcs.live("west", receipt),
      null,
      "arm 1: CONTROL: the bucket's rule deleted the run receipt"
    );
    quietListed();

    // arm 2: 25 publishes of another repository, 10 minutes apart.
    const busy = [];
    for (let n = 0; n < 25; n++) {
      advance(STEP);
      busy.push(await publishBase(BUSY));
    }
    const after25 = index(BUSY);
    assert.deepEqual(
      after25.entries.map((e) => e.generation),
      busy.slice(5).map((b) => b.generation),
      `arm 2: the index lists the newest 20; it lists ${after25.entries.length}`
    );
    for (const entry of after25.entries)
      assert.ok(present(entry), "arm 2: each listed base is present");

    // arm 3: the 5 older bases left the index at the 21st to 25th publish.
    const older = busy.slice(0, 5);
    for (const [n, base] of older.entries())
      assert.equal(
        held(base),
        2,
        `arm 3: the objects of older base ${n} stay for 24 h after they leave the index; the bucket holds ${held(base)} of its 2 right after it left`
      );
    const left = new Map(after25.retired.map((r) => [r.generation, Date.parse(r.leftAt)]));
    assert.deepEqual(
      older.map((b) => left.get(b.generation)),
      older.map((_, n) => busy[20 + n].at),
      "arm 3: each older base is retired at the publish that moved it out of the 20 newest"
    );

    // arm 4: a pod stopped after its object writes, 5 minutes after the last publish. No index lists its objects, nor
    // a second version of a listed entry's manifest name.
    advance(5 * MINUTE);
    const stopped = objectNames(BUSY.repo, BUSY.repositoryId, ENGINE, crypto.randomUUID());
    const createdAt = now();
    const orphans = [
      [stopped.manifest, gcs.put("west", stopped.manifest, "{}\n").generation],
      [stopped.database, gcs.put("west", stopped.database, "x").generation],
      [busy[24].names.manifest, gcs.put("west", busy[24].names.manifest, "{}\n").generation],
    ];
    const orphansHeld = () =>
      orphans.filter(([name, generation]) =>
        gcs.versions("west", name).some((v) => v.generation === generation)
      ).length;

    // Retention steps every 10 minutes, until after the last of them is due.
    const end = Math.max(createdAt, ...left.values()) + DAY + STEP;
    while (now() < end) {
      advance(STEP);
      await step();
      for (const [n, base] of older.entries()) {
        const since = now() - left.get(base.generation);
        if (since < DAY)
          assert.equal(
            held(base),
            2,
            `arm 3: the objects of older base ${n} stay for 24 h after they leave the index; gone ${since / MINUTE} min after`
          );
        else
          assert.equal(
            held(base),
            0,
            `arm 3: the first retention step 24 h after older base ${n} left deletes its objects; ${since / MINUTE} min after`
          );
      }
      const age = now() - createdAt;
      if (age <= DAY)
        assert.equal(
          orphansHeld(),
          3,
          `arm 4: a stopped pod's objects stay for 24 h; gone ${age / MINUTE} min after`
        );
      else
        assert.equal(
          orphansHeld(),
          0,
          `arm 4: the next retention step more than 24 h after their creation deletes a stopped pod's objects; ${age / MINUTE} min after`
        );
    }
    const last = index(BUSY);
    assert.deepEqual(
      last.retired.map((r) => r.generation).filter((g) => left.has(g)),
      [],
      "arm 3: the retired records of the deleted bases go"
    );
    assert.deepEqual(
      last.entries.map((e) => e.generation),
      busy.slice(5).map((b) => b.generation),
      "arm 2: the index still lists the newest 20"
    );
    for (const entry of last.entries)
      assert.ok(present(entry), "arm 2: each listed base stays present");
    quietListed();
  } finally {
    await gcs.close();
  }
}

async function fails(t, lib, rules, pattern) {
  let failure = null;
  try {
    await scenario(lib, rules);
  } catch (error) {
    failure = error;
  }
  assert.ok(failure, "the scenario passed against the defect");
  t.diagnostic(`the scenario failed: ${String(failure.message).split("\n")[0]}`);
  assert.match(failure.message, pattern);
}

describe("c-r7-retention", { concurrency: 5 }, () => {
  test("a quiet repository keeps its newest base; 25 publishes list the newest 20; the 5 older bases' objects stay 24 h after they leave, then go; a stopped pod's objects go after 24 h", () =>
    scenario(REAL));

  test("negative control: a rendered rule that deletes base objects by age deletes the quiet repository's newest base", (t) =>
    fails(t, REAL, DEFECTS.byAge, /^arm 1: the quiet repository's newest base stays listed/));

  test("negative control: a retention step that keeps every entry leaves 25", (t) =>
    fails(t, DEFECTS.keepAll(), RULES.test, /^arm 2: the index lists the newest 20/));

  test("negative control: a step that deletes objects at once when they leave the index fails the 24-hour arm", (t) =>
    fails(
      t,
      DEFECTS.atOnce(),
      RULES.test,
      /^arm 3: the objects of older base 0 stay for 24 h after they leave the index/
    ));

  test("negative control: a step that deletes no orphan generation leaves a stopped pod's objects", (t) =>
    fails(
      t,
      DEFECTS.noOrphans(),
      RULES.test,
      /^arm 4: the next retention step more than 24 h after their creation/
    ));
});
