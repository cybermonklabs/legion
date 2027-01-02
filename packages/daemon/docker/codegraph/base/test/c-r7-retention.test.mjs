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
// The fence rows (review finding 6), against the file:// backend and the fake GCS: an index write that lands while a
// retention step runs never leaves the index listing an object that step deleted.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { describe, test } from "node:test";
import { indexName, objectNames, runReceiptName } from "../lib/model.mjs";
import { fakeGcs } from "./fake-gcs.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { HERE, tmpdir } from "./helpers.mjs";
import { mutant, REAL } from "./mutant.mjs";
import { pauseAt, reached, release } from "./pause.mjs";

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

// The arguments of publish for a new base of source, built now, with its compressed database in dir.
function publishArgs(dir, source, now) {
  const generation = crypto.randomUUID();
  const names = objectNames(source.repo, source.repositoryId, ENGINE, generation);
  const manifestBytes = Buffer.from(`{"generation":"${generation}"}\n`);
  const compressed = path.join(dir, `${generation}.zst`);
  const bytes = crypto.randomBytes(64);
  fs.writeFileSync(compressed, bytes);
  return {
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
  };
}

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
    const args = publishArgs(dir, source, now);
    const result = await publish({ backend, ...args });
    assert.equal(result.result, "published");
    return { generation: args.generation, names: args.names, at: now(), ...source };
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

// The fence rows' worlds: a backend, a clock the test moves, and the objects' creation times on that clock. The file://
// backend stamps an object with the wall clock, so its clock is the wall clock plus what the test moved it.
const WORLDS = {
  "file://": async (lib) => {
    const { createFileBackend } = await lib.import("lib/file-backend.mjs");
    let moved = 0;
    return {
      backend: createFileBackend(tmpdir("cgb-c-r7-fence.")),
      now: () => Date.now() + moved,
      advance: (ms) => {
        moved += ms;
      },
      close: async () => {},
    };
  },
  "fake GCS": async (lib) => {
    const { createGcsBackend } = await lib.import("lib/gcs.mjs");
    const gcs = fakeGcs();
    return {
      backend: createGcsBackend({
        endpoint: await gcs.listen(),
        token: async () => gcs.state.token,
      }),
      now: gcs.clock.now,
      advance: (ms) => gcs.clock.advance(ms),
      close: gcs.close,
    };
  },
};
const INDEX = indexName(BUSY.repo, BUSY.repositoryId, ENGINE);

// The objects the live index lists that the bucket no longer holds at the generations it names.
async function listedButGone(backend) {
  const missing = [];
  for (const entry of JSON.parse((await backend.read("west", INDEX)).data).entries)
    for (const part of [entry.manifest, entry.database])
      if (!(await backend.stat("west", part.object, { generation: part.objectGeneration })))
        missing.push(`${part.object}#${part.objectGeneration}`);
  return missing;
}

// The versions the bucket holds of the objects names lists.
async function versionsHeld(backend, names) {
  let held = 0;
  for (const name of [names.manifest, names.database])
    held += (await backend.list("west", name, { versions: true })).length;
  return held;
}

// A pod's object writes, with no index write after them: { generation, names, entry }, entry being the index entry the
// pod would write for them.
async function podObjects(backend, now) {
  const generation = crypto.randomUUID();
  const names = objectNames(BUSY.repo, BUSY.repositoryId, ENGINE, generation);
  const parts = {};
  for (const [part, bytes] of [
    ["manifest", Buffer.from(`{"generation":"${generation}"}\n`)],
    ["database", crypto.randomBytes(64)],
  ]) {
    const put = await backend.upload(
      "west",
      names[part],
      { data: bytes },
      { ifGenerationMatch: 0 }
    );
    parts[part] = {
      object: names[part],
      objectGeneration: put.generation,
      size: bytes.length,
      sha256: sha256(bytes),
    };
  }
  const entry = {
    repositoryId: BUSY.repositoryId,
    generation,
    parent: null,
    commit: hex(40),
    tree: hex(40),
    created: new Date(now()).toISOString(),
    publishedAt: null,
    run: "cgb-test",
    runSequence: now(),
    kind: "full",
    ...parts,
    raw: { size: 128, sha256: parts.database.sha256 },
    withdrawn: false,
  };
  return { generation, names, entry };
}

// Each fence row's failure starts "fence <n>: ".
//   fence 1  The interleaving of review finding 6: an index write lands after a retention step read the index and
//            listed the objects, and before it deletes. The write lists the objects of a pod that stalled 25 h between
//            its object writes and that index write, so they are older than the orphan grace. Beside them lie the
//            objects of a pod that stopped for good, as old, that no index lists.
async function indexWriteBeforeDeletes(lib, make) {
  const { publish, retain } = await lib.import("lib/build.mjs");
  const { updateJson } = await lib.import("lib/store.mjs");
  const { backend, now, advance, close } = await make(lib);
  const dir = tmpdir("cgb-c-r7-fence.");
  try {
    assert.equal((await publish({ backend, ...publishArgs(dir, BUSY, now) })).result, "published");
    const stalled = await podObjects(backend, now);
    const stopped = await podObjects(backend, now);
    advance(25 * HOUR);
    const pause = pauseAt("after-retention-list");
    const step = retain({ backend, bucket: "west", ...BUSY, hash: ENGINE, now, env: pause.env });
    await reached(pause.dir, "after-retention-list");
    await updateJson(backend, "west", INDEX, (current) => ({
      ...current,
      entries: [
        ...current.entries,
        { ...stalled.entry, publishedAt: new Date(now()).toISOString() },
      ],
    }));
    release(pause.dir, "after-retention-list");
    await step;
    assert.deepEqual(
      await listedButGone(backend),
      [],
      "fence 1: the retention step deleted objects that the index listed when it deleted them"
    );
    assert.equal(
      await versionsHeld(backend, stopped.names),
      0,
      "fence 1: CONTROL: the retention step deletes the 25 h old objects that no index lists"
    );
  } finally {
    await close();
  }
}

//   fence 2  A publisher that stalled 25 h after its first object write resumes after a retention step decided what to
//            delete and before it deletes. That first object is older than the orphan grace and the step deletes it, so
//            the publisher's index write must not list it.
async function publisherResumesBeforeDeletes(t, lib, make) {
  const { publish, retain } = await lib.import("lib/build.mjs");
  const { backend, now, advance, close } = await make(lib);
  const dir = tmpdir("cgb-c-r7-fence.");
  try {
    assert.equal((await publish({ backend, ...publishArgs(dir, BUSY, now) })).result, "published");
    // The stalled publisher's tip fetch comes after the published one's, so its place is above it.
    advance(STEP);
    const pod = pauseAt("after-first-object-write");
    const args = publishArgs(dir, BUSY, now);
    const stalled = publish({ backend, ...args, env: pod.env }).then(
      (result) => result.result,
      (error) => `failed: ${error.message}`
    );
    await reached(pod.dir, "after-first-object-write");
    advance(25 * HOUR);
    const pause = pauseAt("before-retention-delete");
    const step = retain({ backend, bucket: "west", ...BUSY, hash: ENGINE, now, env: pause.env });
    await reached(pause.dir, "before-retention-delete");
    release(pod.dir, "after-first-object-write");
    t.diagnostic(`the stalled publisher: ${await stalled}`);
    release(pause.dir, "before-retention-delete");
    await step;
    assert.deepEqual(
      await listedButGone(backend),
      [],
      "fence 2: the retention step deleted objects that the index listed when it deleted them"
    );
    assert.equal(
      (await backend.list("west", args.names.manifest, { versions: true })).length,
      0,
      "fence 2: CONTROL: the retention step deletes the stalled publisher's first object, 25 h old"
    );
  } finally {
    await close();
  }
}

//   fence 3  A publisher's index compare-and-swap reads the index and decides before a retention step begins, and its
//            write lands 25 h later, after the step's fence and before its deletes. Its objects are older than the
//            orphan grace by then and the step deletes them, so that write must not land as it was decided.
async function indexWriteAfterFence(t, lib, make) {
  const { publish, retain } = await lib.import("lib/build.mjs");
  const { backend, now, advance, close } = await make(lib);
  const dir = tmpdir("cgb-c-r7-fence.");
  try {
    assert.equal((await publish({ backend, ...publishArgs(dir, BUSY, now) })).result, "published");
    advance(STEP);
    // The publisher's index writes wait at a gate until the test opens it.
    const gate = Promise.withResolvers();
    const atGate = Promise.withResolvers();
    const gated = Object.create(backend);
    gated.upload = async (bucket, name, source, options) => {
      if (name === INDEX) {
        atGate.resolve();
        await gate.promise;
      }
      return backend.upload(bucket, name, source, options);
    };
    const args = publishArgs(dir, BUSY, now);
    const stalled = publish({ backend: gated, ...args }).then(
      (result) => result.result,
      (error) => `failed: ${error.message}`
    );
    await atGate.promise;
    advance(25 * HOUR);
    const pause = pauseAt("before-retention-delete");
    const step = retain({ backend, bucket: "west", ...BUSY, hash: ENGINE, now, env: pause.env });
    await reached(pause.dir, "before-retention-delete");
    gate.resolve();
    t.diagnostic(`the stalled publisher: ${await stalled}`);
    release(pause.dir, "before-retention-delete");
    await step;
    assert.deepEqual(
      await listedButGone(backend),
      [],
      "fence 3: the retention step deleted objects that the index listed when it deleted them"
    );
    assert.equal(
      await versionsHeld(backend, args.names),
      0,
      "fence 3: CONTROL: the retention step deletes the stalled publisher's objects, 25 h old"
    );
  } finally {
    await close();
  }
}

// The defects of the fence rows' negative controls.
const FENCE_DEFECTS = {
  // A retention step that decides against the index after the listing but writes no fence.
  noFenceWrite: () =>
    mutant({
      file: "lib/build.mjs",
      from: "return doomed.length > 0 ? index : undefined;",
      to: "return undefined;",
    }),
  // A publisher that lists its objects however long ago it wrote them.
  noAgeRefusal: () =>
    mutant({
      file: "lib/build.mjs",
      from: "if (at - writesFrom > ORPHAN_GRACE_MS / 2)",
      to: "if (false)",
    }),
};

async function fenceFails(t, row, pattern) {
  let failure = null;
  try {
    await row();
  } catch (error) {
    failure = error;
  }
  assert.ok(failure, "the fence row passed against the defect");
  t.diagnostic(`the fence row failed: ${String(failure.message).split("\n")[0]}`);
  assert.match(failure.message, pattern);
}

describe("c-r7-retention: index writes during a retention step", { concurrency: 4 }, () => {
  for (const [label, make] of Object.entries(WORLDS)) {
    test(`${label}: an index write after the step read the index and listed the objects, before it deletes, keeps every object it lists`, () =>
      indexWriteBeforeDeletes(REAL, make));
    test(`${label}: a publisher that stalled 25 h after its first object write and resumes before the step deletes lists no object the step deletes`, (t) =>
      publisherResumesBeforeDeletes(t, REAL, make));
    test(`${label}: an index write decided before the step began that lands after its fence lists no object the step deletes`, (t) =>
      indexWriteAfterFence(t, REAL, make));
    test(`${label}: negative control: a step that writes no fence deletes the objects of an index write decided before it`, (t) =>
      fenceFails(
        t,
        () => indexWriteAfterFence(t, FENCE_DEFECTS.noFenceWrite(), make),
        /^fence 3: the retention step deleted objects that the index listed/
      ));
    test(`${label}: negative control: a publisher that lists objects however old deletes its first object under the step`, (t) =>
      fenceFails(
        t,
        () => publisherResumesBeforeDeletes(t, FENCE_DEFECTS.noAgeRefusal(), make),
        /^fence 2: the retention step deleted objects that the index listed/
      ));
  }
});
