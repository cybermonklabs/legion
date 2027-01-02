// Rows of `codegraph-base trigger`: one pass's decisions, the builder Job it renders, its arguments, the tip read,
// the usable-entry read, the manager's API and the command end to end. GitHub, the buckets, the metadata server and
// the Kubernetes API are fakes here.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import http from "node:http";
import { after, before, describe, test } from "node:test";
import { createGcsBackend } from "../lib/gcs.mjs";
import { indexName, SOURCES_NAME, usableEntries } from "../lib/model.mjs";
import { openBackend, readJson } from "../lib/store.mjs";
import { withdrawnCommitName } from "../lib/withdraw.mjs";
import {
  ATTEMPT_LABEL,
  BUILDER_LABEL,
  builderJob,
  COMMIT_LABEL,
  createIndexReader,
  createKube,
  createTrigger,
  createWithdrawnReader,
  ENGINE_ANNOTATION,
  ENGINE_LABEL,
  jobName,
  MAX_ACTIVE,
  managerEndpoint,
  parseArgs,
  parseHead,
  READ_REASON,
  REPOSITORY_LABEL,
  readHead,
  WITHDRAWAL_LABEL,
  withdrawalJob,
  withdrawalName,
} from "../trigger.mjs";
import { TOOL, tmpdir, env as toolEnv } from "./helpers.mjs";
import { stalledStorage } from "./stalled-storage.mjs";
import {
  argsAsRun,
  ENGINE_A,
  fakeGitHub,
  INFRA,
  image,
  kubeExpand,
  LEGION,
  origin,
  publishEntry,
  withdrawalMade,
} from "./trigger-world.mjs";

const A = "a".repeat(40);
const B = "b".repeat(40);
const C = "c".repeat(40);
const E1 = { hash: "1".repeat(64), image: image("1") };
const E2 = { hash: "2".repeat(64), image: image("2") };
const PAIR = { west: "theorem-codegraph-bases", central: "theorem-codegraph-bases-us-central1" };
const WITHDRAW_IMAGE = image("9");
const G1 = "0b5c6a52-5d1e-4c1a-9f7e-2d4b8c1e0f31";
const onG1 = (attempt) => ({ engine: E1.hash, generation: G1, attempt });
const REASON = "PRIVATE reason: a key in docs/x";
const WHO = "PRIVATE-person@example.com";
const genItem = (extra = {}) => ({
  repositoryId: String(LEGION.repositoryId),
  engine: E1.hash,
  generation: G1,
  reason: REASON,
  requestedBy: WHO,
  ...extra,
});
const commitItem = (extra = {}) => ({
  repositoryId: String(INFRA.repositoryId),
  engine: E2.hash,
  commit: C,
  reason: REASON,
  requestedBy: WHO,
  ...extra,
});

// A withdrawal Job as the manager lists it.
function withdrawing(item, { attempt = 1, finished = null } = {}) {
  const source = [LEGION, INFRA].find((s) => String(s.repositoryId) === item.repositoryId);
  const job = withdrawalJob({
    source,
    item,
    attempt,
    productionBuckets: PAIR,
    image: WITHDRAW_IMAGE,
  });
  job.metadata.uid = crypto.randomUUID();
  job.status = finished ? { conditions: [{ type: finished, status: "True" }] } : {};
  return job;
}

// A builder Job as the manager lists it: the trigger's own render, with a UID and a status.
function listed(source, commit, { engine = E1, attempt = 1, finished = null } = {}) {
  const job = builderJob({
    source,
    branch: "main",
    commit,
    engine,
    attempt,
    productionBuckets: PAIR,
  });
  job.metadata.uid = crypto.randomUUID();
  job.status = finished ? { conditions: [{ type: finished, status: "True" }] } : {};
  return job;
}

// A Jobs API that answers list by label equality and records each create; conflict makes every create a 409.
function fakeKube({ jobs = [], conflict = false, listError = null } = {}) {
  const state = { jobs: [...jobs], created: [], selectors: [] };
  return {
    state,
    async list(labels) {
      state.selectors.push(labels);
      if (listError) throw listError;
      return state.jobs.filter((job) =>
        Object.entries(labels).every(([key, value]) => job.metadata.labels[key] === value)
      );
    },
    async create(job) {
      if (conflict) return "exists";
      state.created.push(job);
      state.jobs.push(job);
      return "created";
    },
  };
}

// A storage read that never answers.
const HANGS = new Promise(() => {});

// newest[bucket][repo][engine] is the commit of the newest usable entry, an Error the read throws, or HANGS. signals,
// when given, gets the signal each newest-usable read is given.
// marks[bucket][repo] lists the commits marked withdrawn there, or is an Error every mark read throws, or HANGS.
// records[bucket][repo] lists the generation withdrawal records there as "<engine>:<generation>", or is an Error every
// record read throws, or HANGS.
// indexes[bucket][repo][engine] is that index ({ entries, withdrawn?, withdrawnCommits? }), absent when not given, or
// an Error its read throws, or HANGS. reads, when given, gets [bucket, repo, commit] of each commit mark read.
// withdrawnSignals, when given, gets [read, bucket, signal] of each mark, record and index read.
function trigger({
  tips,
  newest = {},
  kube,
  log = () => {},
  engines = [E1],
  sourceBrokers,
  marks = {},
  records = {},
  indexes = {},
  withdrawals = [],
  reads,
  readDeadlineMs,
  signals,
  withdrawnSignals,
}) {
  const read = (value) => {
    if (value instanceof Error) throw value;
    return value;
  };
  return createTrigger({
    sources: [LEGION, INFRA],
    engines,
    productionBuckets: PAIR,
    withdrawn: {
      commit: async (bucket, source, commit, { signal } = {}) => {
        withdrawnSignals?.push(["mark", bucket, signal]);
        reads?.push([bucket, source.repo, commit]);
        const held = read(marks[bucket]?.[source.repo]);
        return held === HANGS ? HANGS : (held ?? []).includes(commit);
      },
      generation: async (bucket, source, engine, generation, { signal } = {}) => {
        withdrawnSignals?.push(["record", bucket, signal]);
        const held = read(records[bucket]?.[source.repo]);
        return held === HANGS ? HANGS : (held ?? []).includes(`${engine}:${generation}`);
      },
      index: async (bucket, source, engine, { signal } = {}) => {
        withdrawnSignals?.push(["index", bucket, signal]);
        return read(indexes[bucket]?.[source.repo]?.[engine]) ?? null;
      },
    },
    readDeadlineMs,
    withdrawals,
    withdrawImage: WITHDRAW_IMAGE,
    readTip: async (source) => {
      const tip = tips[source.repo];
      if (tip instanceof Error) throw tip;
      return typeof tip === "string" ? { branch: "main", commit: tip } : tip;
    },
    newestUsable: async (bucket, source, engine, { signal } = {}) => {
      signals?.push(signal);
      const commit = newest[bucket]?.[source.repo]?.[engine];
      if (commit === HANGS) return HANGS;
      if (commit instanceof Error) throw commit;
      return commit ? { commit } : null;
    },
    kube,
    log,
    sourceBrokers,
  });
}

// tick() of the trigger, or "hung" when it has not answered within ms.
const within = (ms, pass) => {
  let timer;
  return Promise.race([
    pass.tick(),
    new Promise((resolve) => {
      timer = setTimeout(resolve, ms, "hung");
    }),
  ]).finally(() => clearTimeout(timer));
};

// Both buckets list legion at legion and agent-infra at infra, for each engine named.
function published(legion, infra, engines = [E1]) {
  const one = (commit) => Object.fromEntries(engines.map((e) => [e.hash, commit]));
  const bucket = () => ({ [LEGION.repo]: one(legion), [INFRA.repo]: one(infra) });
  return { [PAIR.west]: bucket(), [PAIR.central]: bucket() };
}

// west's index of legion and E1 lists G1 usable: genItem() is not done there.
const G1_USABLE = {
  [PAIR.west]: { [LEGION.repo]: { [E1.hash]: { entries: [{ commit: A, generation: G1 }] } } },
};

describe("one pass", () => {
  test("creates one Job of each engine for a tip no bucket has, named for repository, engine, commit and attempt", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B, [E1, E2]),
      kube,
      log: (r) => records.push(r),
      engines: [E1, E2],
    }).tick();
    assert.deepEqual(result, { created: 2, errors: 0 });
    const names = kube.state.created.map((job) => job.metadata.name);
    assert.deepEqual(names, [
      jobName({ repositoryId: LEGION.repositoryId, engine: E1.hash, commit: A, attempt: 1 }),
      jobName({ repositoryId: LEGION.repositoryId, engine: E2.hash, commit: A, attempt: 1 }),
    ]);
    assert.notEqual(names[0], names[1]);
    assert.deepEqual(
      kube.state.created.map((job) => job.spec.template.spec.containers[0].image),
      [E1.image, E2.image]
    );
    assert.deepEqual(
      records.map((r) => [r.event, r.repo, r.engine, r.job ?? null]),
      [
        ["created", LEGION.repo, E1.hash.slice(0, 32), names[0]],
        ["created", LEGION.repo, E2.hash.slice(0, 32), names[1]],
        ["published", INFRA.repo, E1.hash.slice(0, 32), null],
        ["published", INFRA.repo, E2.hash.slice(0, 32), null],
      ]
    );
    assert.deepEqual(kube.state.selectors[0], {
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: String(LEGION.repositoryId),
      [ENGINE_LABEL]: E1.hash.slice(0, 32),
    });
  });

  test("creates nothing when the tip is the newest usable entry in both buckets", async () => {
    const kube = fakeKube();
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      kube,
    }).tick();
    assert.deepEqual(result, { created: 0, errors: 0 });
    assert.deepEqual(kube.state.selectors, [], "no Job list when both buckets hold the tip");
  });

  test("creates the Job when only one bucket's newest usable entry is the tip", async () => {
    const kube = fakeKube();
    const newest = published(A, B);
    newest[PAIR.central][LEGION.repo][E1.hash] = C;
    await trigger({ tips: { [LEGION.repo]: A, [INFRA.repo]: B }, newest, kube }).tick();
    assert.equal(kube.state.created.length, 1);
    assert.equal(kube.state.created[0].metadata.labels[COMMIT_LABEL], A);
  });

  test("creates nothing while a Job of the commit is active, and the next attempt once its Jobs have finished", async () => {
    const records = [];
    const active = fakeKube({
      jobs: [listed(LEGION, A, { finished: "Failed" }), listed(LEGION, A, { attempt: 2 })],
    });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube: active,
      log: (r) => records.push(r),
    }).tick();
    assert.equal(active.state.created.length, 0);
    assert.equal(records[0].event, "building");
    assert.equal(records[0].job, listed(LEGION, A, { attempt: 2 }).metadata.name);
    for (const finished of ["Complete", "Failed"]) {
      const kube = fakeKube({
        jobs: [
          listed(LEGION, A, { finished: "Failed" }),
          listed(LEGION, A, { attempt: 3, finished }),
        ],
      });
      await trigger({
        tips: { [LEGION.repo]: A, [INFRA.repo]: B },
        newest: published(null, B),
        kube,
      }).tick();
      assert.deepEqual(
        kube.state.created.map((job) => [job.metadata.name, job.metadata.labels[ATTEMPT_LABEL]]),
        [
          [
            jobName({ repositoryId: LEGION.repositoryId, engine: E1.hash, commit: A, attempt: 4 }),
            "4",
          ],
        ]
      );
    }
  });

  test("takes AlreadyExists (409) as the Job made", async () => {
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube: fakeKube({ conflict: true }),
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 0, errors: 0 });
    assert.equal(records[0].event, "exists");
  });

  test(`keeps at most ${MAX_ACTIVE} active builder Jobs of a repository and engine`, async () => {
    const records = [];
    const full = fakeKube({ jobs: [listed(LEGION, B), listed(LEGION, C)] });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube: full,
      log: (r) => records.push(r),
    }).tick();
    assert.equal(full.state.created.length, 0);
    assert.deepEqual([records[0].event, records[0].active], ["at-capacity", 2]);
    const otherEngine = fakeKube({
      jobs: [listed(LEGION, B, { engine: E2 }), listed(LEGION, C, { engine: E2 })],
    });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube: otherEngine,
    }).tick();
    assert.equal(otherEngine.state.created.length, 1, "another engine's Jobs do not count");
  });

  test("counts only the scheduler's builder Jobs of the engine: its name form, account and engine hash", async () => {
    const foreignName = listed(LEGION, A, { attempt: 2 });
    foreignName.metadata.name = "codegraph-base-acceptance-x";
    const foreignAccount = listed(LEGION, A, { attempt: 3 });
    foreignAccount.spec.template.spec.serviceAccountName = "default";
    // The same 32-hex engine label with another full hash in the annotation.
    const foreignEngine = listed(LEGION, A, { attempt: 4 });
    foreignEngine.metadata.annotations[ENGINE_ANNOTATION] =
      `${E1.hash.slice(0, 32)}${"f".repeat(32)}`;
    const kube = fakeKube({ jobs: [foreignName, foreignAccount, foreignEngine] });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube,
    }).tick();
    assert.deepEqual(
      kube.state.created.map((job) => job.metadata.labels[ATTEMPT_LABEL]),
      ["1"]
    );
  });

  test("an unreadable bucket counts an error and reads as lacking the tip", async () => {
    const kube = fakeKube();
    const records = [];
    const newest = published(A, B);
    newest[PAIR.central][LEGION.repo][E1.hash] = Object.assign(new Error("HTTP 503"), {
      status: 503,
    });
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest,
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 1, errors: 1 });
    assert.deepEqual(
      [records[0].event, records[0].bucket, records[0].status],
      ["bucket-unreadable", PAIR.central, 503]
    );
  });

  test("an unreadable tip or Job list creates nothing for its repository and says so; the others go on", async () => {
    const records = [];
    const kube = fakeKube();
    const tips = {
      [LEGION.repo]: Object.assign(new Error("exit"), { exit: 128 }),
      [INFRA.repo]: B,
    };
    const result = await trigger({
      tips,
      newest: published(null, null),
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 1, errors: 1 });
    assert.deepEqual(
      [records[0].event, records[0].repo, records[0].exit],
      ["tip-unreadable", LEGION.repo, 128]
    );
    const broken = fakeKube({ listError: Object.assign(new Error("HTTP 403"), { status: 403 }) });
    const lines = [];
    const again = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube: broken,
      log: (r) => lines.push(r),
    }).tick();
    assert.deepEqual(again, { created: 0, errors: 1 });
    assert.deepEqual([lines[0].event, lines[0].status], ["jobs-unreadable", 403]);
  });

  test("logs name only the repository, commit, engine, Job, bucket, counts, statuses and exit codes", async () => {
    const records = [];
    const newest = published(null, null);
    newest[PAIR.west][LEGION.repo][E1.hash] = new Error("PRIVATE-PATH internal/secret.go");
    const tips = { [LEGION.repo]: A, [INFRA.repo]: new Error("PRIVATE server text") };
    await trigger({ tips, newest, kube: fakeKube(), log: (r) => records.push(r) }).tick();
    const allowed = new Set([
      "event",
      "repo",
      "commit",
      "engine",
      "job",
      "bucket",
      "attempt",
      "active",
      "status",
      "exit",
    ]);
    for (const record of records) {
      for (const key of Object.keys(record)) assert.ok(allowed.has(key), `log field ${key}`);
      assert.doesNotMatch(JSON.stringify(record), /PRIVATE/);
    }
    assert.ok(records.length >= 3);
  });
});

describe("withdrawals", () => {
  const E1_SHORT = E1.hash.slice(0, 32);

  test("creates no builder Job for a tip whose commit either bucket marks withdrawn, and names that bucket", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, null),
      marks: { [PAIR.central]: { [LEGION.repo]: [A] } },
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 1, errors: 0 });
    assert.deepEqual(
      kube.state.created.map((job) => job.metadata.labels[COMMIT_LABEL]),
      [B],
      "agent-infra's tip builds; legion's withdrawn tip does not"
    );
    assert.deepEqual(
      [records[0].event, records[0].repo, records[0].commit, records[0].bucket],
      ["commit-withdrawn", LEGION.repo, A, PAIR.central]
    );
  });

  test("an unreadable commit mark counts an error and creates nothing for that tip", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      marks: {
        [PAIR.west]: { [LEGION.repo]: Object.assign(new Error("HTTP 503"), { status: 503 }) },
      },
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 0, errors: 1 });
    assert.deepEqual(
      [records[0].event, records[0].bucket, records[0].status],
      ["withdrawn-unreadable", PAIR.west, 503]
    );
  });

  test("reads the commit mark in both buckets: a mark in one does not hide an unreadable other", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      marks: {
        [PAIR.west]: { [LEGION.repo]: [A] },
        [PAIR.central]: { [LEGION.repo]: Object.assign(new Error("HTTP 503"), { status: 503 }) },
      },
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 0, errors: 1 });
    assert.deepEqual(
      records.map((r) => [r.event, r.repo, r.bucket ?? null, r.status ?? null]),
      [
        ["commit-withdrawn", LEGION.repo, PAIR.west, null],
        ["withdrawn-unreadable", LEGION.repo, PAIR.central, 503],
        ["published", INFRA.repo, null, null],
      ]
    );
  });

  test("reads each bucket's commit mark of a tip once a pass, for every engine", async () => {
    for (const [marks, errors] of [
      [{ [PAIR.central]: { [LEGION.repo]: [A] } }, 0],
      [
        { [PAIR.west]: { [LEGION.repo]: Object.assign(new Error("HTTP 503"), { status: 503 }) } },
        1,
      ],
      [{}, 0],
    ]) {
      const kube = fakeKube();
      const reads = [];
      const result = await trigger({
        tips: { [LEGION.repo]: A, [INFRA.repo]: B },
        newest: published(null, B, [E1, E2]),
        engines: [E1, E2],
        marks,
        reads,
        kube,
      }).tick();
      assert.deepEqual(
        reads,
        [
          [PAIR.west, LEGION.repo, A],
          [PAIR.central, LEGION.repo, A],
        ],
        JSON.stringify(marks)
      );
      const builds = Object.keys(marks).length ? 0 : 2;
      assert.deepEqual(result, { created: builds, errors }, JSON.stringify(marks));
    }
  });

  test("a published tip needs no mark read", async () => {
    const records = [];
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      marks: { [PAIR.west]: { [LEGION.repo]: new Error("unread") } },
      kube: fakeKube(),
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(
      records.map((r) => r.event),
      ["published", "published"]
    );
  });

  test("creates one withdrawal Job for each item not done in both buckets, on the trigger's image, as the builder", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem(), commitItem()],
      indexes: G1_USABLE,
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 2, errors: 0 });
    const names = kube.state.created.map((job) => job.metadata.name);
    assert.deepEqual(names, [
      "cgw-1146927990-4f073d61fc4a8552-1",
      "cgw-1418087578-c9f580e48b1d4634-1",
    ]);
    for (const job of kube.state.created) {
      assert.equal(job.spec.template.spec.containers[0].image, WITHDRAW_IMAGE);
      assert.equal(job.spec.template.spec.serviceAccountName, "codegraph-base-builder");
    }
    assert.deepEqual(
      records.slice(0, 2).map((r) => [r.event, r.repo, r.engine, r.generation ?? r.commit, r.job]),
      [
        ["withdrawal-created", LEGION.repo, E1_SHORT, G1, names[0]],
        ["withdrawal-created", INFRA.repo, E2.hash.slice(0, 32), C, names[1]],
      ]
    );
  });

  test("creates nothing for an item done in both buckets or while its Job is active; the next attempt after a failed Job; 409 as made", async () => {
    const records = [];
    const done = fakeKube();
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem()],
      // Both buckets hold G1's withdrawal record and an index with G1's tombstone; another generation stays usable in
      // west.
      records: {
        [PAIR.west]: { [LEGION.repo]: [`${E1.hash}:${G1}`] },
        [PAIR.central]: { [LEGION.repo]: [`${E1.hash}:${G1}`] },
      },
      indexes: {
        [PAIR.west]: {
          [LEGION.repo]: {
            [E1.hash]: {
              entries: [{ commit: B, generation: crypto.randomUUID() }],
              withdrawn: [G1],
            },
          },
        },
        [PAIR.central]: { [LEGION.repo]: { [E1.hash]: { entries: [], withdrawn: [G1] } } },
      },
      kube: done,
      log: (r) => records.push(r),
    }).tick();
    assert.equal(done.state.created.length, 0);
    assert.deepEqual([records[0].event, records[0].generation], ["withdrawn", G1]);
    assert.deepEqual(done.state.selectors, [], "no Job list once the item is done in both buckets");

    const active = fakeKube({
      jobs: [
        withdrawing(genItem(), { finished: "Failed" }),
        withdrawing(genItem(), { attempt: 2 }),
      ],
    });
    const lines = [];
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem()],
      indexes: G1_USABLE,
      kube: active,
      log: (r) => lines.push(r),
    }).tick();
    assert.equal(active.state.created.length, 0);
    assert.deepEqual(
      [lines[0].event, lines[0].job],
      ["withdrawing", active.state.jobs[1].metadata.name],
      "the active attempt, not the failed one"
    );

    const failed = fakeKube({ jobs: [withdrawing(genItem(), { attempt: 2, finished: "Failed" })] });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem()],
      indexes: G1_USABLE,
      kube: failed,
    }).tick();
    assert.deepEqual(failed.state.created.map(withdrawalMade), [onG1(3)]);

    const conflict = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem()],
      indexes: G1_USABLE,
      kube: fakeKube({ conflict: true }),
      log: (r) => conflict.push(r),
    }).tick();
    assert.deepEqual(result, { created: 0, errors: 0 });
    assert.equal(conflict[0].event, "withdrawal-exists");
  });

  test("an item is done in a bucket only where the bucket holds its mark and an index with its tombstone and no usable entry of it", async () => {
    const other = "11111111-2222-4333-8444-555555555555";
    const generation = {
      "CONTROL: the record and G1's tombstone": [true, { entries: [], withdrawn: [G1] }, 0],
      "the record and no index": [true, undefined, 1],
      "the record and an index without G1's tombstone": [true, { entries: [], withdrawn: [] }, 1],
      "the record and G1's entry withdrawn, with no tombstone": [
        true,
        { entries: [{ commit: A, generation: G1, withdrawn: true }] },
        1,
      ],
      "G1's tombstone and no record": [false, { entries: [], withdrawn: [G1] }, 1],
    };
    const commit = {
      "CONTROL: the mark and C's tombstone": [true, { entries: [], withdrawnCommits: [C] }, 0],
      "the mark and no index": [true, undefined, 1],
      "the mark and an index without C's tombstone": [true, { entries: [] }, 1],
      "the mark and C's entries withdrawn, with no tombstone": [
        true,
        { entries: [{ commit: C, generation: other, withdrawn: true }], withdrawn: [other] },
        1,
      ],
      "the mark and C's tombstone, with a usable entry of C": [
        true,
        { entries: [{ commit: C, generation: other }], withdrawnCommits: [C] },
        1,
      ],
      "C's tombstone and no mark": [false, { entries: [], withdrawnCommits: [C] }, 1],
    };
    const got = {};
    const want = {};
    for (const [item, repo, engine, cases] of [
      [genItem(), LEGION.repo, E1.hash, generation],
      [commitItem(), INFRA.repo, E2.hash, commit],
    ])
      for (const [label, [marked, index, created]] of Object.entries(cases)) {
        const mark = item.generation ? `${engine}:${G1}` : C;
        const tombstone = item.generation
          ? { entries: [], withdrawn: [G1] }
          : { entries: [], withdrawnCommits: [C] };
        const held = {
          [PAIR.west]: { [repo]: marked ? [mark] : [] },
          [PAIR.central]: { [repo]: [mark] },
        };
        const result = await trigger({
          tips: { [LEGION.repo]: A, [INFRA.repo]: B },
          newest: published(A, B, [E1, E2]),
          engines: [E1, E2],
          withdrawals: [item],
          [item.generation ? "records" : "marks"]: held,
          indexes: {
            [PAIR.central]: { [repo]: { [engine]: tombstone } },
            ...(index ? { [PAIR.west]: { [repo]: { [engine]: index } } } : {}),
          },
          kube: fakeKube(),
        }).tick();
        got[label] = result.created;
        want[label] = created;
      }
    assert.deepEqual(got, want);
  });

  test("counts only the scheduler's withdrawal Jobs of the item: not a builder Job, nor another name, account or engine", async () => {
    const builder = listed(LEGION, A);
    const foreignAccount = withdrawing(genItem(), { attempt: 4 });
    foreignAccount.spec.template.spec.serviceAccountName = "default";
    const foreignEngine = withdrawing(genItem(), { attempt: 5 });
    foreignEngine.metadata.annotations[ENGINE_ANNOTATION] =
      `${E1.hash.slice(0, 32)}${"f".repeat(32)}`;
    const kube = fakeKube({ jobs: [builder, foreignAccount, foreignEngine] });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem()],
      indexes: G1_USABLE,
      kube,
    }).tick();
    assert.deepEqual(kube.state.created.map(withdrawalMade), [onG1(1)]);
  });

  test("an unreadable index leaves the item not done there: the idempotent Job is made and an error counted", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem()],
      indexes: {
        [PAIR.west]: {
          [LEGION.repo]: { [E1.hash]: Object.assign(new Error("HTTP 500"), { status: 500 }) },
        },
      },
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 1, errors: 1 });
    assert.deepEqual(
      records.slice(0, 2).map((r) => [r.event, r.bucket ?? null, r.status ?? null]),
      [
        ["withdrawn-unreadable", PAIR.west, 500],
        ["withdrawal-created", null, null],
      ]
    );
  });

  test("an item of a repository that is not listed counts an error and creates nothing", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem({ repositoryId: "7" })],
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 0, errors: 1 });
    assert.deepEqual([records[0].event, records[0].generation], ["withdrawal-unlisted", G1]);
  });

  test("a withdrawal goes on when the repository's tip is unreadable", async () => {
    const kube = fakeKube();
    const result = await trigger({
      tips: { [LEGION.repo]: new Error("exit"), [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem()],
      indexes: G1_USABLE,
      kube,
    }).tick();
    assert.deepEqual(result, { created: 1, errors: 1 });
    assert.deepEqual(kube.state.created.map(withdrawalMade), [onG1(1)]);
  });

  test("a configured commit item of a repository's tip stops that tip's builds for every engine, though no bucket holds a mark", async () => {
    const item = commitItem({
      repositoryId: String(LEGION.repositoryId),
      engine: E1.hash,
      commit: A,
    });
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B, [E1, E2]),
      engines: [E1, E2],
      withdrawals: [item],
      kube,
      log: (r) => records.push(r),
    }).tick();
    assert.deepEqual(result, { created: 1, errors: 0 });
    assert.deepEqual(
      kube.state.created.map(withdrawalMade),
      [{ engine: E1.hash, commit: A, attempt: 1 }],
      "the withdrawal Job alone: no builder Job of the tip"
    );
    assert.deepEqual(
      records
        .filter((r) => r.repo === LEGION.repo && r.event !== "withdrawal-created")
        .map((r) => [r.event, r.commit, r.engine]),
      [
        ["withdrawal-configured", A, E1_SHORT],
        ["withdrawal-configured", A, E2.hash.slice(0, 32)],
      ]
    );
    // An item of the same commit in another repository, or of another commit, leaves the tip's builds alone.
    for (const other of [
      commitItem({ engine: E1.hash, commit: A }),
      commitItem({ repositoryId: String(LEGION.repositoryId), engine: E1.hash, commit: C }),
    ]) {
      const builds = fakeKube();
      await trigger({
        tips: { [LEGION.repo]: A, [INFRA.repo]: B },
        newest: published(null, B, [E1, E2]),
        engines: [E1, E2],
        withdrawals: [other],
        kube: builds,
      }).tick();
      assert.deepEqual(
        builds.state.created.map((job) => job.metadata.labels[COMMIT_LABEL] ?? "withdrawal"),
        ["withdrawal", A, A],
        JSON.stringify(other)
      );
    }
  });

  test("a mark, record or index read past its deadline is a read error: no builder Job, and the item not done", async () => {
    const lines = [];
    const withdrawnSignals = [];
    const kube = fakeKube();
    const result = await within(
      2000,
      trigger({
        tips: { [LEGION.repo]: A, [INFRA.repo]: B },
        newest: published(null, B),
        marks: { [PAIR.west]: { [LEGION.repo]: HANGS }, [PAIR.central]: { [LEGION.repo]: HANGS } },
        indexes: { [PAIR.west]: { [LEGION.repo]: { [E1.hash]: HANGS } } },
        records: { [PAIR.central]: { [LEGION.repo]: HANGS } },
        withdrawals: [genItem()],
        readDeadlineMs: 20,
        kube,
        log: (r) => lines.push(r),
        withdrawnSignals,
      })
    );
    assert.deepEqual(result, { created: 1, errors: 4 });
    assert.deepEqual(kube.state.created.map(withdrawalMade), [onG1(1)]);
    assert.deepEqual(
      lines
        .filter((r) => r.event === "withdrawn-unreadable")
        .map((r) => [r.repo, r.bucket, r.generation ?? r.commit]),
      [
        [LEGION.repo, PAIR.west, G1],
        [LEGION.repo, PAIR.central, G1],
        [LEGION.repo, PAIR.west, A],
        [LEGION.repo, PAIR.central, A],
      ]
    );
    assert.deepEqual(
      Object.fromEntries(
        withdrawnSignals.map(([read, bucket, signal]) => [`${read} ${bucket}`, signal?.aborted])
      ),
      {
        [`index ${PAIR.west}`]: true,
        [`record ${PAIR.west}`]: false,
        [`index ${PAIR.central}`]: false,
        [`record ${PAIR.central}`]: true,
        [`mark ${PAIR.west}`]: true,
        [`mark ${PAIR.central}`]: true,
      },
      "the signal of each read past its deadline was aborted, and of each read that answered was not"
    );
    assert.equal(withdrawnSignals.length, 6);
  });

  test("each mark and index read has a deadline of 60 seconds", async (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    let answer = null;
    const pass = trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [genItem()],
      indexes: { [PAIR.west]: { [LEGION.repo]: { [E1.hash]: HANGS } } },
      kube: fakeKube(),
    })
      .tick()
      .then((result) => {
        answer = result;
      });
    const settle = async () => {
      for (let i = 0; i < 20; i++) await new Promise(setImmediate);
    };
    await settle();
    t.mock.timers.tick(59_999);
    await settle();
    assert.equal(answer, null, "the read still has time at 59.999 s");
    t.mock.timers.tick(1);
    await settle();
    assert.deepEqual(answer, { created: 1, errors: 1 }, "at 60 s the read is an error");
    await pass;
  });

  test("the withdrawn reader over Cloud Storage ends each stalled mark, record and index read at the deadline and closes its request", async () => {
    const storage = await stalledStorage();
    try {
      const backend = createGcsBackend({ endpoint: storage.endpoint, token: async () => "t" });
      const records = [];
      const kube = fakeKube();
      const result = await within(
        10_000,
        createTrigger({
          sources: [LEGION],
          engines: [E1],
          productionBuckets: PAIR,
          readTip: async () => ({ branch: "main", commit: A }),
          newestUsable: async () => null,
          withdrawn: createWithdrawnReader({ backend }),
          withdrawals: [genItem()],
          withdrawImage: WITHDRAW_IMAGE,
          kube,
          log: (r) => records.push(r),
          readDeadlineMs: 200,
        })
      );
      assert.notEqual(
        result,
        "hung",
        "the pass still waited on the reads 10 s after their 200 ms deadline"
      );
      assert.deepEqual(result, { created: 1, errors: 4 });
      assert.deepEqual(kube.state.created.map(withdrawalMade), [onG1(1)]);
      const objects = storage.requests.map((r) =>
        decodeURIComponent(r.split("/o/")[1].split("?")[0]).replace(/^.*\/repositories\/\d+\//, "")
      );
      assert.deepEqual(
        objects.sort(),
        [
          `engines/${E1.hash}/index.json`,
          `engines/${E1.hash}/index.json`,
          `engines/${E1.hash}/withdrawals/${G1}.json`,
          `engines/${E1.hash}/withdrawals/${G1}.json`,
          `withdrawn-commits/${A}.json`,
          `withdrawn-commits/${A}.json`,
        ],
        "an index and a record read of the item, and a mark read of the tip, in each bucket"
      );
      for (const [i, request] of storage.requests.entries())
        assert.notEqual(
          await storage.closed(i, 10_000),
          "open",
          `${request} stayed open 10 s after its deadline`
        );
    } finally {
      await storage.close();
    }
  });

  test("a second engine never stops the first engine's builds (c-r32)", async () => {
    const first = fakeKube();
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube: first,
    }).tick();
    const both = fakeKube({
      jobs: first.state.jobs.map((job) => ({
        ...job,
        status: { conditions: [{ type: "Complete", status: "True" }] },
      })),
    });
    await trigger({
      tips: { [LEGION.repo]: C, [INFRA.repo]: B },
      newest: published(A, B, [E1, E2]),
      engines: [E1, E2],
      kube: both,
    }).tick();
    assert.deepEqual(
      both.state.created.map((job) => [
        job.metadata.labels[ENGINE_LABEL],
        job.metadata.labels[COMMIT_LABEL],
      ]),
      [
        [E1_SHORT, C],
        [E2.hash.slice(0, 32), C],
      ]
    );
  });

  test("logs carry no reason, requester or server text", async () => {
    const records = [];
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, null),
      withdrawals: [genItem(), commitItem(), genItem({ repositoryId: "7" })],
      marks: { [PAIR.west]: { [INFRA.repo]: new Error("PRIVATE server text") } },
      kube: fakeKube(),
      log: (r) => records.push(r),
    }).tick();
    const allowed = new Set([
      "event",
      "repo",
      "commit",
      "generation",
      "engine",
      "job",
      "bucket",
      "attempt",
      "status",
      "exit",
    ]);
    for (const record of records) {
      for (const key of Object.keys(record)) assert.ok(allowed.has(key), `log field ${key}`);
      assert.doesNotMatch(JSON.stringify(record), /PRIVATE/);
    }
    assert.ok(records.length >= 4);
  });
});

describe("the withdrawal Job", () => {
  const job = withdrawalJob({
    source: LEGION,
    item: genItem(),
    attempt: 2,
    productionBuckets: PAIR,
    image: WITHDRAW_IMAGE,
  });
  const pod = job.spec.template.spec;
  const [container] = pod.containers;

  test("is named cgw-<repository ID>-<16 hex of sha256(engine:generation or commit)>-<attempt>, labelled as the builder's", () => {
    const key = crypto.createHash("sha256").update(`${E1.hash}:${G1}`).digest("hex").slice(0, 16);
    assert.equal(job.metadata.name, `cgw-1146927990-${key}-2`);
    assert.ok(job.metadata.name.length <= 63);
    assert.equal(job.metadata.namespace, "builds");
    assert.deepEqual(job.metadata.labels, {
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: "1146927990",
      [ENGINE_LABEL]: E1.hash.slice(0, 32),
      [WITHDRAWAL_LABEL]: G1,
      [ATTEMPT_LABEL]: "2",
      "kueue.x-k8s.io/queue-name": "build-on-demand",
    });
    assert.deepEqual(job.metadata.annotations, { [ENGINE_ANNOTATION]: E1.hash });
    assert.deepEqual(job.spec.template.metadata.labels, {
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: "1146927990",
    });
    assert.equal(pod.serviceAccountName, "codegraph-base-builder");
    assert.equal(pod.automountServiceAccountToken, false);
    assert.throws(() => withdrawalName({ item: genItem(), attempt: 0 }), /attempt/);
  });

  test("runs codegraph-base withdraw for the item on both production buckets, with the reason and the requester", () => {
    assert.equal(container.image, WITHDRAW_IMAGE);
    assert.deepEqual(container.command, ["/opt/codegraph/bin/codegraph-base"]);
    assert.deepEqual(container.args, [
      "withdraw",
      "--repo",
      LEGION.repo,
      "--repository-id",
      "1146927990",
      "--engine",
      E1.hash,
      "--generation",
      G1,
      "--reason",
      REASON,
      "--requested-by",
      WHO,
      "--production-buckets",
      `${PAIR.west},${PAIR.central}`,
    ]);
    const byCommit = withdrawalJob({
      source: INFRA,
      item: commitItem(),
      attempt: 1,
      productionBuckets: PAIR,
      image: WITHDRAW_IMAGE,
    });
    const args = byCommit.spec.template.spec.containers[0].args;
    assert.deepEqual(args.slice(args.indexOf("--engine"), args.indexOf("--reason")), [
      "--engine",
      E2.hash,
      "--commit",
      C,
    ]);
    assert.equal(byCommit.metadata.labels[WITHDRAWAL_LABEL], C);
  });

  test("is small, bounded and fails on the first non-zero exit", () => {
    assert.equal(job.spec.activeDeadlineSeconds, 1800);
    assert.equal(pod.activeDeadlineSeconds, 1800);
    assert.equal(job.spec.ttlSecondsAfterFinished, 86400);
    assert.equal(pod.restartPolicy, "Never");
    assert.deepEqual(pod.nodeSelector, { "cloud.google.com/compute-class": "build-nosandbox" });
    const amounts = { cpu: "500m", memory: "1Gi", "ephemeral-storage": "1Gi" };
    assert.deepEqual(container.resources, { requests: amounts, limits: amounts });
    assert.deepEqual(job.spec.podFailurePolicy.rules[1], {
      action: "FailJob",
      onExitCodes: { containerName: "withdraw", operator: "NotIn", values: [0] },
    });
    assert.doesNotMatch(JSON.stringify(job), /secret|projected|hostPath|--backend|TEST_ACCOUNT/i);
  });

  test("the pod receives the exact reason and requester through Kubernetes' $(NAME) and $$ expansion", async () => {
    const reason = `--reason $ $$ $(POD_UID) $$(POD_UID) "double" 'single'\nsecond line $`;
    const requestedBy = "--requested-by $(POD_NAMESPACE)$$(x)$";
    // The fake expands what Kubernetes expands: the text as written would reach the pod changed.
    assert.notEqual(kubeExpand(reason, { POD_UID: "uid" }), reason);
    assert.notEqual(kubeExpand(requestedBy, { POD_NAMESPACE: "builds" }), requestedBy);
    const item = genItem({ reason, requestedBy });
    const kube = fakeKube();
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      withdrawals: [item],
      indexes: G1_USABLE,
      kube,
    }).tick();
    const [made] = kube.state.created;
    made.metadata.uid = crypto.randomUUID();
    assert.deepEqual(argsAsRun(made), [
      "withdraw",
      "--repo",
      LEGION.repo,
      "--repository-id",
      "1146927990",
      "--engine",
      E1.hash,
      "--generation",
      G1,
      "--reason",
      reason,
      "--requested-by",
      requestedBy,
      "--production-buckets",
      `${PAIR.west},${PAIR.central}`,
    ]);
  });
});

describe("the index read's deadline", () => {
  test("a newest-usable read past its deadline counts one error and reads as lacking the tip, and its signal ends", async () => {
    const records = [];
    const signals = [];
    const kube = fakeKube();
    const newest = published(A, B);
    newest[PAIR.west][LEGION.repo][E1.hash] = HANGS;
    const result = await within(
      10_000,
      trigger({
        tips: { [LEGION.repo]: A, [INFRA.repo]: B },
        newest,
        kube,
        log: (r) => records.push(r),
        readDeadlineMs: 200,
        signals,
      })
    );
    assert.notEqual(
      result,
      "hung",
      "the pass still waited on the index read 10 s after its 200 ms deadline"
    );
    assert.deepEqual(result, { created: 1, errors: 1 });
    assert.deepEqual(
      kube.state.created.map((job) => job.metadata.name),
      [jobName({ repositoryId: LEGION.repositoryId, engine: E1.hash, commit: A, attempt: 1 })]
    );
    assert.deepEqual(
      records.filter((r) => r.event === "bucket-unreadable"),
      [
        {
          event: "bucket-unreadable",
          repo: LEGION.repo,
          commit: A,
          engine: E1.hash.slice(0, 32),
          bucket: PAIR.west,
        },
      ],
      "the log names the bucket, and nothing of the timeout's text"
    );
    assert.equal(signals.length, 4, "one read of each bucket for each repository");
    assert.equal(signals[0]?.aborted, true, "the stalled index read's signal was not aborted");
    assert.deepEqual(
      signals.slice(1).map((signal) => signal?.aborted),
      [false, false, false],
      "the signal of an index read that answered in time was aborted"
    );
  });

  test("each newest-usable read has a deadline of 60 seconds", async (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    const newest = published(A, B);
    newest[PAIR.west][LEGION.repo][E1.hash] = HANGS;
    let answer = null;
    const pass = trigger({ tips: { [LEGION.repo]: A, [INFRA.repo]: B }, newest, kube: fakeKube() })
      .tick()
      .then((result) => {
        answer = result;
      });
    const settle = async () => {
      for (let i = 0; i < 20; i++) await new Promise(setImmediate);
    };
    await settle();
    t.mock.timers.tick(59_999);
    await settle();
    assert.equal(answer, null, "the index read still has time at 59.999 s");
    t.mock.timers.tick(1);
    await settle();
    assert.deepEqual(answer, { created: 1, errors: 1 }, "at 60 s the index read is an error");
    await pass;
  });

  test("the pass's index reader over Cloud Storage ends a stalled read at the deadline and closes its request", async () => {
    const storage = await stalledStorage();
    try {
      const backend = createGcsBackend({ endpoint: storage.endpoint, token: async () => "t" });
      const records = [];
      const kube = fakeKube();
      const result = await within(
        10_000,
        createTrigger({
          sources: [LEGION],
          engines: [E1],
          productionBuckets: PAIR,
          readTip: async () => ({ branch: "main", commit: A }),
          newestUsable: createIndexReader({ backend, readJson }),
          withdrawn: {
            commit: async () => false,
            generation: async () => false,
            index: async () => null,
          },
          kube,
          log: (r) => records.push(r),
          readDeadlineMs: 200,
        })
      );
      assert.notEqual(
        result,
        "hung",
        "the pass still waited on the index reads 10 s after their 200 ms deadline"
      );
      assert.deepEqual(result, { created: 1, errors: 2 });
      assert.deepEqual(
        records.filter((r) => r.event === "bucket-unreadable").map((r) => r.bucket),
        [PAIR.west, PAIR.central]
      );
      assert.deepEqual(
        storage.requests.map((r) => r.split("/o/")[0]),
        [`GET /storage/v1/b/${PAIR.west}`, `GET /storage/v1/b/${PAIR.central}`],
        "one index read of each bucket"
      );
      for (const [i, bucket] of [PAIR.west, PAIR.central].entries())
        assert.notEqual(
          await storage.closed(i, 10_000),
          "open",
          `the index read of ${bucket} left its storage request open 10 s after its deadline`
        );
    } finally {
      await storage.close();
    }
  });
});

describe("the builder Job", () => {
  const job = builderJob({
    source: LEGION,
    branch: "trunk",
    commit: A,
    engine: E1,
    attempt: 2,
    productionBuckets: PAIR,
  });
  const pod = job.spec.template.spec;
  const [container] = pod.containers;

  test("is named cgb-<repository ID>-<16 hex of sha256(engine:commit)>-<attempt>, with the labels and the engine hash", () => {
    const key = crypto.createHash("sha256").update(`${E1.hash}:${A}`).digest("hex").slice(0, 16);
    assert.equal(job.metadata.name, `cgb-1146927990-${key}-2`);
    assert.ok(job.metadata.name.length <= 63);
    assert.equal(job.metadata.namespace, "builds");
    assert.deepEqual(job.metadata.labels, {
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: "1146927990",
      [COMMIT_LABEL]: A,
      [ENGINE_LABEL]: E1.hash.slice(0, 32),
      [ATTEMPT_LABEL]: "2",
      "kueue.x-k8s.io/queue-name": "build-on-demand",
    });
    assert.deepEqual(job.metadata.annotations, { [ENGINE_ANNOTATION]: E1.hash });
    assert.deepEqual(pod.serviceAccountName, "codegraph-base-builder");
    assert.deepEqual(job.spec.template.metadata.labels, {
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: "1146927990",
    });
    assert.throws(
      () => jobName({ repositoryId: 1, engine: E1.hash, commit: A, attempt: 0 }),
      /attempt/
    );
    assert.throws(() => jobName({ repositoryId: 1, engine: "x", commit: A, attempt: 1 }), /engine/);
    assert.throws(
      () => jobName({ repositoryId: 1, engine: E1.hash, commit: "HEAD", attempt: 1 }),
      /commit/
    );
  });

  test("runs one builder pod of the engine's image on demand, with the limits and the policy of s4's render", () => {
    assert.equal(container.image, E1.image);
    assert.equal(job.spec.activeDeadlineSeconds, 14400);
    assert.equal(pod.activeDeadlineSeconds, 14400);
    assert.equal(job.spec.backoffLimit, 1);
    assert.equal(job.spec.podReplacementPolicy, "Failed");
    assert.equal(job.spec.ttlSecondsAfterFinished, 86400);
    assert.equal(pod.restartPolicy, "Never");
    assert.deepEqual(pod.nodeSelector, { "cloud.google.com/compute-class": "build-nosandbox" });
    assert.equal(pod.securityContext.runAsUser, 65532);
    const amounts = { cpu: "4", memory: "16Gi", "ephemeral-storage": "60Gi" };
    assert.deepEqual(container.resources, { requests: amounts, limits: amounts });
    assert.deepEqual(container.volumeMounts, [{ name: "scratch", mountPath: "/scratch" }]);
  });

  test("builds the tip's default branch into the production pair; a broker only where the deployment names one", () => {
    assert.deepEqual(container.command, ["/opt/codegraph/bin/codegraph-base"]);
    assert.deepEqual(container.args, [
      "build",
      "--repo",
      LEGION.repo,
      "--repository-id",
      "1146927990",
      "--branch",
      "trunk",
      "--production-buckets",
      `${PAIR.west},${PAIR.central}`,
      "--workdir",
      "/scratch",
    ]);
    const brokered = builderJob({
      source: INFRA,
      branch: "main",
      commit: A,
      engine: E1,
      attempt: 1,
      productionBuckets: PAIR,
      sourceBroker: "http://broker.example:8080",
    });
    assert.deepEqual(brokered.spec.template.spec.containers[0].args.slice(-2), [
      "--source-broker",
      "http://broker.example:8080",
    ]);
    assert.throws(
      () =>
        builderJob({
          source: LEGION,
          branch: "-x",
          commit: A,
          engine: E1,
          attempt: 1,
          productionBuckets: PAIR,
        }),
      /branch/
    );
  });

  test("tells the builder its Job and pod, and mounts no credential", () => {
    const field = (name) =>
      container.env.find((variable) => variable.name === name)?.valueFrom?.fieldRef?.fieldPath;
    assert.equal(field("POD_JOB_NAME"), "metadata.labels['batch.kubernetes.io/job-name']");
    assert.equal(field("POD_UID"), "metadata.uid");
    assert.equal(pod.automountServiceAccountToken, false);
    assert.doesNotMatch(
      JSON.stringify(job),
      /secret|projected|hostPath|CODEGRAPH_BASES_METADATA|GCE_METADATA_HOST|TEST_IDENTITY|--source-url|--backend/i
    );
  });
});

describe("arguments", () => {
  // The deployment names its own cluster: this public code holds no project of ours.
  const CLUSTER = "projects/p/locations/l/clusters/manager";
  const base = ["--once", "--production-buckets", "w,c", "--manager-cluster", CLUSTER];

  test("takes the pair, the engines, the manager, read profiles, brokers, one pass and the dry-run switch", () => {
    assert.deepEqual(
      parseArgs([
        ...base,
        "--engine",
        `${E1.hash}=${E1.image}`,
        `--engine=${E2.hash}=${E2.image}`,
        "--read-profile",
        `${INFRA.repo}=GITHUB_CODEGRAPH_SCHEDULER_READ`,
        "--source-broker",
        `${INFRA.repo}=http://broker.example:8080`,
        "--dry-run",
      ]),
      {
        productionBuckets: { west: "w", central: "c" },
        engines: [E1, E2],
        managerCluster: CLUSTER,
        readProfiles: { [INFRA.repo]: "GITHUB_CODEGRAPH_SCHEDULER_READ" },
        sourceBrokers: { [INFRA.repo]: "http://broker.example:8080" },
        withdrawals: [],
        withdrawImage: null,
        dryRun: true,
      }
    );
  });

  // The JSON of genItem() and commitItem() as a deployment writes it: the repository ID a JSON number.
  const genJson = (extra = {}) => ({ ...genItem(), repositoryId: LEGION.repositoryId, ...extra });
  const commitJson = (extra = {}) => ({
    ...commitItem(),
    repositoryId: INFRA.repositoryId,
    ...extra,
  });

  test("takes withdrawal items as JSON, one per --withdrawal, with the image their Jobs run", () => {
    const parsed = parseArgs([
      ...base,
      "--engine",
      `${E1.hash}=${E1.image}`,
      "--withdraw-image",
      WITHDRAW_IMAGE,
      "--withdrawal",
      JSON.stringify(genJson()),
      `--withdrawal=${JSON.stringify(commitJson())}`,
    ]);
    assert.deepEqual(parsed.withdrawals, [genItem(), commitItem()]);
    assert.equal(parsed.withdrawImage, WITHDRAW_IMAGE);
    assert.deepEqual(
      parseArgs([...base, "--engine", `${E1.hash}=${E1.image}`, "--withdraw-image", WITHDRAW_IMAGE])
        .withdrawals,
      []
    );
  });

  test("takes an item at the bounds: a 1024-byte reason, any other text, one target under two engines", () => {
    const reason = "é".repeat(512);
    const requestedBy = `--who $ $$ $(POD_UID) "q" 'q'\n${"é".repeat(400)}`;
    const parsed = parseArgs([
      ...base,
      "--engine",
      `${E1.hash}=${E1.image}`,
      "--withdraw-image",
      WITHDRAW_IMAGE,
      "--withdrawal",
      JSON.stringify(genJson({ reason })),
      "--withdrawal",
      JSON.stringify(genJson({ engine: E2.hash, requestedBy })),
    ]);
    assert.deepEqual(parsed.withdrawals, [
      genItem({ reason }),
      genItem({ engine: E2.hash, requestedBy }),
    ]);
  });

  test("refuses a withdrawal that is not one whole, single item, or has no image to run on", () => {
    const engine = ["--engine", `${E1.hash}=${E1.image}`, "--withdraw-image", WITHDRAW_IMAGE];
    const item = (value) => [...base, ...engine, "--withdrawal", JSON.stringify(value)];
    const { generation, ...noTarget } = genJson();
    const refused = [
      [
        [...base, engine[0], engine[1], "--withdrawal", JSON.stringify(genJson())],
        /--withdraw-image/,
      ],
      [
        [...base, ...engine.slice(0, 2), "--withdraw-image", "ghcr.io/x:latest"],
        /--withdraw-image/,
      ],
      [[...base, ...engine, "--withdrawal", "{not json"], /--withdrawal/],
      [item([genJson()]), /--withdrawal/],
      [item(noTarget), /--withdrawal/],
      [item(genJson({ commit: C })), /--withdrawal/],
      [item(genJson({ generation: "G1" })), /--withdrawal/],
      [item(commitJson({ commit: "HEAD" })), /--withdrawal/],
      [item(genJson({ engine: "abc" })), /--withdrawal/],
      [item(genJson({ repositoryId: 0 })), /--withdrawal/],
      [item(genJson({ reason: " " })), /--withdrawal/],
      [item(genJson({ requestedBy: "" })), /--withdrawal/],
      [item(genJson({ extra: 1 })), /--withdrawal/],
      [
        [...item(genJson()), "--withdrawal", JSON.stringify(genJson({ reason: "again" }))],
        /--withdrawal/,
      ],
      [
        [...item(commitJson()), "--withdrawal", JSON.stringify(commitJson({ requestedBy: "x" }))],
        /--withdrawal/,
      ],
    ];
    for (const [args, message] of refused)
      assert.throws(() => parseArgs(args), message, args.join(" "));
  });

  test("refuses an item whose fields are not their exact JSON types and forms, and a pair that names one bucket twice", () => {
    const engine = ["--engine", `${E1.hash}=${E1.image}`, "--withdraw-image", WITHDRAW_IMAGE];
    const json = (value) => JSON.stringify(value);
    const id = LEGION.repositoryId;
    // genJson()'s text with the repository ID written as idText.
    const withId = (idText) =>
      json(genJson()).replace(`"repositoryId":${id}`, `"repositoryId":${idText}`);
    const { requestedBy, ...noRequester } = genJson();
    const cases = {
      "a quoted repositoryId": json(genJson({ repositoryId: String(id) })),
      "a repositoryId in an array": json(genJson({ repositoryId: [id] })),
      "a repositoryId whose fraction JSON rounds away": withId(`${id}.0000000000000001`),
      "a repositoryId written as a decimal": withId(`${id}.0`),
      "a repositoryId written with an exponent": withId("1.146927990e9"),
      "a repositoryId past the safe integers": withId("9007199254740993"),
      "a negative repositoryId": json(genJson({ repositoryId: -id })),
      "an engine in an array": json(genJson({ engine: [E1.hash] })),
      "a generation in an array": json(genJson({ generation: [G1] })),
      "a commit in an array": json(commitJson({ commit: [C] })),
      "no requestedBy": json(noRequester),
      "a __proto__ key": json(genJson()).replace("{", '{"__proto__":{},'),
      "a reason that is a number": json(genJson({ reason: 5 })),
      "a reason that holds NUL": json(genJson({ reason: "a\u0000b" })),
      "a reason of 1025 UTF-8 bytes": json(genJson({ reason: `${"é".repeat(512)}a` })),
      "a reason that is not UTF-8 text": json(genJson({ reason: "a\ud800b" })),
      "a requester that holds NUL": json(genJson({ requestedBy: "a\u0000" })),
      "a requester of 1025 UTF-8 bytes": json(genJson({ requestedBy: "x".repeat(1025) })),
      "a reason of spaces, tabs and newlines": json(genJson({ reason: " \t\r\n " })),
      "a reason of U+0085 alone": json(genJson({ reason: "\u0085" })),
      "a reason of U+FEFF alone": json(genJson({ reason: "\ufeff" })),
      "a reason of U+0085, U+FEFF and U+3000": json(genJson({ reason: "\u0085\ufeff\u3000" })),
      "a requester of U+0085 alone": json(genJson({ requestedBy: "\u0085" })),
      "a requester of U+FEFF alone": json(genJson({ requestedBy: "\ufeff" })),
    };
    const accepted = [];
    for (const [label, text] of Object.entries(cases)) {
      try {
        parseArgs([...base, ...engine, "--withdrawal", text]);
        accepted.push(label);
      } catch (error) {
        assert.match(error.message, /--withdrawal/, label);
      }
    }
    assert.deepEqual(accepted, []);
    const around = json(genJson({ reason: "\u0085a\ufeff", requestedBy: "\ufeffb\u0085" }));
    assert.deepEqual(
      parseArgs([...base, ...engine, "--withdrawal", around]).withdrawals.map((item) => [
        item.reason,
        item.requestedBy,
      ]),
      [["\u0085a\ufeff", "\ufeffb\u0085"]],
      "CONTROL: text with those characters around it is not blank"
    );
    assert.throws(
      () =>
        parseArgs([
          "--once",
          "--production-buckets",
          "w,w",
          "--manager-cluster",
          CLUSTER,
          ...engine,
        ]),
      /--production-buckets/
    );
  });

  test("refuses a bad pair, engine, image, manager, profile or broker, a repeated key, a loop and an unknown flag", () => {
    const engine = ["--engine", `${E1.hash}=${E1.image}`];
    const refused = [
      [
        ["--production-buckets", "w", "--manager-cluster", CLUSTER, "--once", ...engine],
        /production-buckets/,
      ],
      [base, /at least one --engine/],
      [[...base, "--engine", `${E1.hash}=ghcr.io/x/y:latest`], /--engine/],
      [[...base, "--engine", `abc=${E1.image}`], /--engine/],
      [[...base, ...engine, ...engine], /--engine/],
      [[...base.slice(0, 3), "--manager-cluster", "manager", ...engine], /manager-cluster/],
      [[...base, ...engine, "--read-profile", `${INFRA.repo}=lower`], /--read-profile/],
      [[...base, ...engine, "--read-profile", "agent-infra=GITHUB_X"], /--read-profile/],
      [[...base, ...engine, "--source-broker", `${INFRA.repo}=ftp://x`], /--source-broker/],
      [[...base.slice(1), ...engine], /--once/],
      [
        [...base, ...engine, "--image", E1.image],
        { message: "trigger: unknown argument at position 8" },
      ],
      [
        [...base, ...engine, "--app-key-secret", "projects/p/secrets/s"],
        { message: "trigger: unknown argument at position 8" },
      ],
    ];
    for (const [args, message] of refused)
      assert.throws(() => parseArgs(args), message, args.join(" "));
  });

  test("refuses a flag with no value, or an unknown argument, by the flag's name or the argument's position alone", () => {
    const engine = ["--engine", `${E1.hash}=${E1.image}`];
    const item = JSON.stringify(genJson({ reason: "PRIVATE=reason", requestedBy: "PRIVATE-who" }));
    const refused = [
      [
        [...base, ...engine, "--withdraw-image", "--withdrawal", item],
        "--withdraw-image needs a value",
      ],
      [[...base, ...engine, "--withdraw-image"], "--withdraw-image needs a value"],
      [[...base, ...engine, "--withdrawal"], "--withdrawal needs a value"],
      [[...base, ...engine, "--withdrawal", "--dry-run"], "--withdrawal needs a value"],
      [[...base, "--engine", "--once"], "--engine needs a value"],
      [
        ["--once", "--production-buckets", "--manager-cluster", CLUSTER],
        "--production-buckets needs a value",
      ],
      [[...base, ...engine, "--manager-cluster"], "--manager-cluster needs a value"],
      [[...base, ...engine, "--read-profile"], "--read-profile needs a value"],
      [[...base, ...engine, "--source-broker"], "--source-broker needs a value"],
      [[...base, ...engine, item], "unknown argument at position 8"],
      [[...base, ...engine, "PRIVATE=/local/REDFOX"], "unknown argument at position 8"],
      [["--PRIVATE-flag=REDFOX", ...base, ...engine], "unknown argument at position 1"],
    ];
    for (const [args, expected] of refused) {
      let message = null;
      try {
        parseArgs(args);
      } catch (error) {
        message = error.message;
      }
      assert.equal(message, `trigger: ${expected}`, args.join(" "));
    }
  });
});

describe("tips", () => {
  test("parses the default branch and its tip from ls-remote --symref", () => {
    assert.deepEqual(parseHead(`ref: refs/heads/trunk\tHEAD\n${A}\tHEAD\n`), {
      branch: "trunk",
      commit: A,
    });
    assert.throws(() => parseHead(`${A}\tHEAD\n`), /default branch/);
    assert.throws(() => parseHead("ref: refs/heads/main\tHEAD\n"), /tip/);
    assert.throws(() => parseHead(`ref: refs/heads/-x\tHEAD\n${A}\tHEAD\n`), /default branch/);
  });

  test("reads HEAD's branch and tip with one ls-remote, anonymously or inside agent-secrets with the repository's profile", async () => {
    const legion = origin();
    legion.commit({ a: "1" });
    const tip = legion.commit({ a: "2" }, "trunk");
    legion.setDefault("trunk");
    const github = fakeGitHub({ [LEGION.repo]: legion.dir, [INFRA.repo]: legion.dir });
    const env = { ...github.env, AGENT_SECRETS_URL: "http://broker.example" };
    assert.deepEqual(await readHead({ repo: LEGION.repo, env }), { branch: "trunk", commit: tip });
    assert.deepEqual(github.asks(), [
      ["ls-remote", "--symref", "https://github.com/cybermonklabs/legion.git", "HEAD"],
    ]);
    const profile = "GITHUB_CODEGRAPH_SCHEDULER_READ";
    assert.deepEqual(await readHead({ repo: INFRA.repo, profile, env }), {
      branch: "trunk",
      commit: tip,
    });
    const url = "https://github.com/theorem-labs/agent-infra.git";
    assert.deepEqual(github.asks(), [
      [
        "agent-secrets",
        "http://broker.example",
        profile,
        "--target",
        "theorem-labs/agent-infra",
        "--reason",
        READ_REASON,
        "--wait",
        "0s",
        "--",
        "git",
        "ls-remote",
        "--symref",
        url,
        "HEAD",
      ],
      ["ls-remote", "--symref", url, "HEAD"],
    ]);
    await assert.rejects(
      readHead({ repo: INFRA.repo, profile, env: { ...env, FAKE_SECRETS_EXIT: "77" } }),
      (error) => error.exit === 77
    );
    assert.equal(
      github.asks().filter((ask) => ask[0] === "ls-remote").length,
      0,
      "a denied grant reads nothing"
    );
  });
});

describe("the withdrawn reader", () => {
  test("reads no index as null, and a stored index that is not an index as a read error", async () => {
    const backend = openBackend(`file://${tmpdir("cgb-buckets.")}`, {});
    const reader = createWithdrawnReader({ backend });
    assert.equal(await reader.index("west", LEGION, E1.hash), null, "no index reads as null");
    await publishEntry(backend, "central", LEGION, E1.hash, A, 1, G1);
    assert.deepEqual(
      usableEntries(await reader.index("central", LEGION, E1.hash)).map(
        (entry) => entry.generation
      ),
      [G1],
      "CONTROL: a real index reads whole"
    );
    const shapes = [
      '{"unexpected":true}',
      "null",
      "[]",
      '{"entries":{}}',
      '{"entries":[null]}',
      `{"entries":[{"commit":"${A}"}]}`,
      `{"entries":[{"generation":"${G1}"}]}`,
      '{"entries":[],"withdrawn":"x"}',
      `{"entries":[],"withdrawnCommits":"${A}"}`,
      '{"entries":[],"withdrawnCommits":["HEAD"]}',
      `{"entries":[],"withdrawnCommits":["${A.toUpperCase()}"]}`,
      `{"entries":[],"withdrawnCommits":[null]}`,
    ];
    const name = indexName(LEGION.repo, LEGION.repositoryId, E1.hash);
    const read = [];
    for (const [i, text] of shapes.entries()) {
      await backend.upload(
        `shape${i}`,
        name,
        { data: Buffer.from(text) },
        { ifGenerationMatch: 0 }
      );
      try {
        await reader.index(`shape${i}`, LEGION, E1.hash);
        read.push(text);
      } catch {}
    }
    assert.deepEqual(read, [], "each shape that is not an index is a read error");
  });

  test("gives its signal to each storage read it makes; a read whose signal has ended is an error", async () => {
    const backend = openBackend(`file://${tmpdir("cgb-buckets.")}`, {});
    await publishEntry(backend, "west", LEGION, E1.hash, A, 1, G1);
    const seen = [];
    const spy = {
      ...backend,
      read: (bucket, name, options) => {
        seen.push(["read", options?.signal]);
        return backend.read(bucket, name, options);
      },
      stat: (bucket, name, options) => {
        seen.push(["stat", options?.signal]);
        return backend.stat(bucket, name, options);
      },
    };
    const reader = createWithdrawnReader({ backend: spy });
    const reads = {
      mark: (options) => reader.commit("west", LEGION, A, options),
      record: (options) => reader.generation("west", LEGION, E1.hash, G1, options),
      index: (options) => reader.index("west", LEGION, E1.hash, options),
    };
    const { signal } = new AbortController();
    const answers = {};
    for (const [name, read] of Object.entries(reads)) answers[name] = await read({ signal });
    assert.deepEqual(
      { ...answers, index: answers.index?.entries.map((entry) => entry.generation) },
      { mark: false, record: false, index: [G1] },
      "CONTROL: each read with a live signal answers"
    );
    assert.deepEqual(
      seen.map(([op]) => op),
      ["stat", "stat", "read"],
      "the mark, the record and the index"
    );
    assert.deepEqual(
      seen.filter(([, given]) => given !== signal).map(([op]) => op),
      [],
      "storage reads without the read's signal"
    );
    const answered = [];
    for (const [name, read] of Object.entries(reads))
      await read({ signal: AbortSignal.abort() }).then(
        () => answered.push(name),
        (error) => assert.equal(error.name, "AbortError", name)
      );
    assert.deepEqual(answered, [], "reads whose signal had ended answered");
  });

  test("a pass reads an index entry as usable or withdrawn only when its fields have their forms; any other entry is a read error", async () => {
    const backend = openBackend(`file://${tmpdir("cgb-buckets.")}`, {});
    // Both buckets hold G1's withdrawal record; central holds G1's tombstone, west the case's index.
    const withdrawn = { ...createWithdrawnReader({ backend }), generation: async () => true };
    const entry = (extra = {}) => ({ commit: A, generation: G1, withdrawn: false, ...extra });
    const cases = {
      "CONTROL: withdrawn false": [{ entries: [entry()] }, { created: 1, errors: 0 }],
      "CONTROL: no withdrawn field": [
        { entries: [{ commit: A, generation: G1 }] },
        { created: 1, errors: 0 },
      ],
      "CONTROL: withdrawn true, G1 in the withdrawn list": [
        { entries: [entry({ withdrawn: true })], withdrawn: [G1] },
        { created: 0, errors: 0 },
      ],
      "CONTROL: G1 in the withdrawn list": [
        { entries: [entry()], withdrawn: [G1] },
        { created: 0, errors: 0 },
      ],
      'withdrawn "false"': [
        { entries: [entry({ withdrawn: "false" })] },
        { created: 1, errors: 1 },
      ],
      "withdrawn 1": [{ entries: [entry({ withdrawn: 1 })] }, { created: 1, errors: 1 }],
      "withdrawn null": [{ entries: [entry({ withdrawn: null })] }, { created: 1, errors: 1 }],
      "a generation that is not a UUID": [
        { entries: [entry({ generation: "invalid" })] },
        { created: 1, errors: 1 },
      ],
      "an upper-case generation": [
        { entries: [entry({ generation: G1.toUpperCase() })] },
        { created: 1, errors: 1 },
      ],
      "a commit that is not 40 hex": [
        { entries: [entry({ commit: "HEAD" })] },
        { created: 1, errors: 1 },
      ],
      "an upper-case commit": [
        { entries: [entry({ commit: A.toUpperCase() })] },
        { created: 1, errors: 1 },
      ],
      "a withdrawn list item that is not a UUID": [
        { entries: [entry()], withdrawn: ["x"] },
        { created: 1, errors: 1 },
      ],
      "an upper-case withdrawn list item": [
        { entries: [], withdrawn: [G1.toUpperCase()] },
        { created: 1, errors: 1 },
      ],
    };
    const name = indexName(LEGION.repo, LEGION.repositoryId, E1.hash);
    const got = {};
    const want = {};
    for (const [i, [label, [index, expected]]] of Object.entries(cases).entries()) {
      const pair = { west: `w${i}`, central: `c${i}` };
      for (const [bucket, value] of [
        [pair.west, index],
        [pair.central, { entries: [], withdrawn: [G1] }],
      ])
        await backend.upload(
          bucket,
          name,
          { data: Buffer.from(JSON.stringify(value)) },
          { ifGenerationMatch: 0 }
        );
      got[label] = await createTrigger({
        sources: [LEGION],
        engines: [],
        productionBuckets: pair,
        withdrawn,
        withdrawals: [genItem()],
        withdrawImage: WITHDRAW_IMAGE,
        readTip: async () => ({ branch: "main", commit: A }),
        newestUsable: async () => null,
        kube: fakeKube(),
        log: () => {},
      }).tick();
      want[label] = expected;
    }
    assert.deepEqual(got, want);
  });
});

describe("usable entries", () => {
  test("the newest entry whose manifest and database are live at the generations it names", async () => {
    const backend = openBackend(`file://${tmpdir("cgb-buckets.")}`, {});
    const read = createIndexReader({ backend, readJson });
    assert.equal(await read("west", LEGION, E1.hash), null);
    await publishEntry(backend, "west", LEGION, E1.hash, A, 1);
    const newest = await publishEntry(backend, "west", LEGION, E1.hash, B, 2);
    assert.equal((await read("west", LEGION, E1.hash)).commit, B);
    const index = (
      await readJson(
        backend,
        "west",
        `v1/${LEGION.repo}/repositories/${LEGION.repositoryId}/engines/${E1.hash}/index.json`
      )
    ).value;
    const entry = index.entries.find((e) => e.generation === newest);
    await backend.remove("west", entry.database.object, {
      generation: entry.database.objectGeneration,
    });
    assert.equal(
      (await read("west", LEGION, E1.hash)).commit,
      A,
      "an entry without its database is not usable"
    );
    // An object written again under the entry's name is another generation: not the one the entry names.
    await backend.upload(
      "west",
      entry.database.object,
      { data: Buffer.from("x") },
      { ifGenerationMatch: 0 }
    );
    assert.equal((await read("west", LEGION, E1.hash)).commit, A);
  });

  test("gives its signal to each storage read it makes; a read whose signal has ended is an error", async () => {
    const backend = openBackend(`file://${tmpdir("cgb-buckets.")}`, {});
    await publishEntry(backend, "west", LEGION, E1.hash, A, 1);
    const seen = [];
    const spy = {
      ...backend,
      read: (bucket, name, options) => {
        seen.push(["read", options?.signal]);
        return backend.read(bucket, name, options);
      },
      stat: (bucket, name, options) => {
        seen.push(["stat", options?.signal]);
        return backend.stat(bucket, name, options);
      },
    };
    const read = createIndexReader({ backend: spy, readJson });
    const { signal } = new AbortController();
    assert.equal(
      (await read("west", LEGION, E1.hash, { signal }))?.commit,
      A,
      "CONTROL: an index read with a live signal finds the entry"
    );
    assert.deepEqual(
      seen.map(([op]) => op),
      ["read", "stat", "stat"],
      "the index, the manifest and the database"
    );
    assert.deepEqual(
      seen.filter(([, given]) => given !== signal).map(([op]) => op),
      [],
      "storage reads without the index read's signal"
    );
    await assert.rejects(
      read("west", LEGION, E1.hash, { signal: AbortSignal.abort() }),
      { name: "AbortError" },
      "an index read whose signal had ended answered"
    );
  });
});

// One HTTP server per row: handler(req, body) -> [status, json]; requests land in seen.
async function fakeServer(handler) {
  const seen = [];
  const server = http.createServer(async (req, res) => {
    let body = "";
    for await (const chunk of req) body += chunk;
    seen.push({ method: req.method, url: req.url, body, headers: req.headers });
    const [status, json] = await handler(req, body);
    res.writeHead(status, { "content-type": "application/json" });
    res.end(JSON.stringify(json));
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    seen,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

describe("the manager's API", () => {
  let api;
  const jobs = new Map();
  before(async () => {
    api = await fakeServer(async (req, body) => {
      const url = new URL(req.url, "http://x");
      if (req.headers.authorization !== "Bearer meta-token") return [401, {}];
      if (url.pathname === "/apis/batch/v1/namespaces/builds/jobs" && req.method === "GET") {
        // One Job per page: the client must follow continue.
        const all = [...jobs.values()];
        const from = Number(url.searchParams.get("continue") || 0);
        const next = from + 1 < all.length ? { continue: String(from + 1) } : {};
        return [200, { items: all.slice(from, from + 1), metadata: next }];
      }
      if (url.pathname === "/apis/batch/v1/namespaces/builds/jobs" && req.method === "POST") {
        const job = JSON.parse(body);
        if (job.metadata.name === "forbidden") return [403, { message: "PRIVATE policy text" }];
        if (jobs.has(job.metadata.name)) return [409, { reason: "AlreadyExists" }];
        if (url.searchParams.get("dryRun") !== "All") jobs.set(job.metadata.name, job);
        return [201, job];
      }
      if (url.pathname === "/v1/projects/p/locations/l/clusters/manager")
        return [
          200,
          {
            controlPlaneEndpointsConfig: {
              dnsEndpointConfig: { endpoint: "gke-0123.us-central1.gke.goog" },
            },
          },
        ];
      return [404, {}];
    });
  });
  after(() => api.close());

  test("lists builder Jobs by label over every page, creates one and answers exists for a second", async () => {
    const kube = createKube({ endpoint: api.url, token: async () => "meta-token" });
    const first = listed(LEGION, A);
    assert.equal(await kube.create(first), "created");
    assert.equal(await kube.create(first), "exists");
    assert.equal(await kube.create(listed(LEGION, B)), "created");
    const selector = { [BUILDER_LABEL]: "true", [REPOSITORY_LABEL]: "1146927990" };
    assert.equal((await kube.list(selector)).length, 2);
    const lists = api.seen.filter((r) => r.method === "GET");
    assert.equal(lists.length, 2, "two pages");
    assert.equal(
      new URL(lists[0].url, "http://x").searchParams.get("labelSelector"),
      `${BUILDER_LABEL}=true,${REPOSITORY_LABEL}=1146927990`
    );
  });

  test("a dry run asks the server to admit and stores nothing", async () => {
    const kube = createKube({ endpoint: api.url, token: async () => "meta-token", dryRun: true });
    const job = listed(LEGION, C);
    assert.equal(await kube.create(job), "created");
    assert.equal(new URL(api.seen.at(-1).url, "http://x").searchParams.get("dryRun"), "All");
    assert.ok(!jobs.has(job.metadata.name));
  });

  test("a refused create is an error with the status and without the server's text", async () => {
    const kube = createKube({ endpoint: api.url, token: async () => "meta-token" });
    const job = listed(LEGION, C);
    job.metadata.name = "forbidden";
    await assert.rejects(
      kube.create(job),
      (error) => error.status === 403 && !/PRIVATE/.test(error.message)
    );
  });

  test("finds the manager's DNS endpoint from the cluster's record", async () => {
    const endpoint = await managerEndpoint({
      cluster: "projects/p/locations/l/clusters/manager",
      token: async () => "meta-token",
      api: api.url,
    });
    assert.equal(endpoint, "https://gke-0123.us-central1.gke.goog");
  });
});

// The command as the CronJob runs it: codegraph-base's entry point, the file:// buckets, a local repository behind
// git's insteadOf in place of GitHub, and one HTTP server for the metadata server and the manager.
describe("codegraph-base trigger", () => {
  const jobs = new Map();
  let api;
  before(async () => {
    api = await fakeServer(async (req, body) => {
      const url = new URL(req.url, "http://x");
      if (url.pathname === "/computeMetadata/v1/instance/service-accounts/default/token")
        return [200, { access_token: "meta-token", expires_in: 3600 }];
      if (req.headers.authorization !== "Bearer meta-token") return [401, {}];
      if (url.pathname !== "/apis/batch/v1/namespaces/builds/jobs") return [404, {}];
      if (req.method === "GET") return [200, { items: [...jobs.values()] }];
      const job = JSON.parse(body);
      if (jobs.has(job.metadata.name)) return [409, {}];
      if (url.searchParams.get("dryRun") !== "All") jobs.set(job.metadata.name, job);
      return [201, job];
    });
  });
  after(() => api.close());

  function runTool(args, environment) {
    return new Promise((resolve) => {
      const child = spawn(process.execPath, [TOOL, "trigger", ...args], { env: environment });
      let stdout = "";
      let stderr = "";
      child.stdout.on("data", (chunk) => {
        stdout += chunk;
      });
      child.stderr.on("data", (chunk) => {
        stderr += chunk;
      });
      child.on("close", (code) => {
        const lines = stdout
          .trim()
          .split("\n")
          .filter(Boolean)
          .map((line) => JSON.parse(line));
        resolve({ code, lines, stderr });
      });
    });
  }

  const ARGS = [
    "--once",
    "--production-buckets",
    "west,central",
    "--engine",
    `${ENGINE_A.hash}=${ENGINE_A.image}`,
    "--manager-cluster",
    "projects/p/locations/l/clusters/manager",
  ];

  // Legion at two commits, whose older one is the newest usable base in both buckets; the buckets' list is newer
  // than the baked one and lists legion alone, so no row reads the real GitHub.
  async function world(extra) {
    const legion = origin();
    const old = legion.commit({ a: "1" });
    const tip = legion.commit({ a: "2" });
    const github = fakeGitHub({ [LEGION.repo]: legion.dir });
    const e = toolEnv({ ...github.env, CODEGRAPH_BASES_MANAGER_URL: api.url, ...extra });
    const backend = openBackend(e.CODEGRAPH_BASES_BACKEND, e);
    await backend.upload(
      "west",
      SOURCES_NAME,
      { data: Buffer.from(JSON.stringify({ revision: 2, sources: [LEGION] })) },
      { ifGenerationMatch: 0 }
    );
    for (const bucket of ["west", "central"])
      await publishEntry(backend, bucket, LEGION, ENGINE_A.hash, old, 1);
    return { e, tip, github, backend };
  }

  test("reads the buckets' newer list, the tip and both indexes, creates the tip's Job, and creates nothing on a rerun", async () => {
    const { e, tip, github } = await world({
      CODEGRAPH_BASES_METADATA: "",
      CODEGRAPH_BASES_METADATA_HOSTS: api.url.replace("http://", ""),
    });
    const first = await runTool(ARGS, e);
    assert.equal(first.code, 0, JSON.stringify(first.lines));
    const name = jobName({
      repositoryId: LEGION.repositoryId,
      engine: ENGINE_A.hash,
      commit: tip,
      attempt: 1,
    });
    const fields = ["event", "repo", "job", "repositories", "created", "errors"];
    assert.deepEqual(
      first.lines.map((line) =>
        Object.fromEntries(fields.filter((f) => f in line).map((f) => [f, line[f]]))
      ),
      [
        { event: "created", repo: LEGION.repo, job: name },
        { event: "pass", repositories: 1, created: 1, errors: 0 },
      ]
    );
    const built = jobs.get(name).spec.template.spec.containers[0];
    assert.equal(built.image, ENGINE_A.image);
    assert.deepEqual(built.args.slice(0, 7), [
      "build",
      "--repo",
      LEGION.repo,
      "--repository-id",
      "1146927990",
      "--branch",
      "main",
    ]);
    assert.equal(built.args[built.args.indexOf("--production-buckets") + 1], "west,central");

    const second = await runTool(ARGS, e);
    assert.equal(second.code, 0);
    assert.deepEqual(
      second.lines.map((line) => line.event),
      ["building", "pass"]
    );
    assert.equal(jobs.size, 1);
    assert.deepEqual(github.asks(), [
      ["ls-remote", "--symref", "https://github.com/cybermonklabs/legion.git", "HEAD"],
      ["ls-remote", "--symref", "https://github.com/cybermonklabs/legion.git", "HEAD"],
    ]);
  });

  test("creates no Job for a tip that one bucket marks withdrawn, where withdraw writes the mark, and runs the withdrawal Job of an item", async () => {
    const { e, tip, backend } = await world({
      CODEGRAPH_BASES_METADATA: "",
      CODEGRAPH_BASES_METADATA_HOSTS: api.url.replace("http://", ""),
    });
    await backend.upload(
      "central",
      withdrawnCommitName(LEGION.repo, LEGION.repositoryId, tip),
      { data: Buffer.from("{}\n") },
      { ifGenerationMatch: 0 }
    );
    const held = jobs.size;
    const marked = await runTool(ARGS, e);
    assert.equal(marked.code, 0, JSON.stringify(marked.lines));
    assert.deepEqual(
      marked.lines.map((line) => [line.event, line.bucket ?? line.job ?? null]),
      [
        ["commit-withdrawn", "central"],
        ["pass", null],
      ]
    );
    assert.equal(jobs.size, held, "no builder Job of the marked tip");
    const item = {
      repositoryId: LEGION.repositoryId,
      engine: ENGINE_A.hash,
      commit: tip,
      reason: "PRIVATE reason",
      requestedBy: "PRIVATE-person@example.com",
    };
    const before = new Set(jobs.keys());
    const run = await runTool(
      [...ARGS, "--withdraw-image", image("9"), "--withdrawal", JSON.stringify(item)],
      e
    );
    assert.equal(run.code, 0, JSON.stringify(run.lines));
    const made = [...jobs.values()].filter((job) => !before.has(job.metadata.name));
    assert.deepEqual(
      made.map(withdrawalMade),
      [{ engine: ENGINE_A.hash, commit: tip, attempt: 1 }],
      "one Job reached the manager: the item's withdrawal, at attempt 1"
    );
    assert.deepEqual(
      run.lines.map((line) => [line.event, line.bucket ?? line.job ?? null]),
      [
        ["withdrawal-created", made[0].metadata.name],
        ["withdrawal-configured", null],
        ["pass", null],
      ]
    );
    assert.doesNotMatch(JSON.stringify(run.lines), /PRIVATE/);
  });

  test("with no token for the manager it creates nothing, logs the Job list unreadable and exits 1", async () => {
    // git alone on PATH beside the fake's: no gcloud to fall back on.
    const gitDir = execFileSync("git", ["--exec-path"], { encoding: "utf8" }).trim();
    const held = jobs.size;
    const probe = await world({ CODEGRAPH_BASES_METADATA: "off" });
    const bin = probe.e.PATH.split(":")[0];
    const { code, lines } = await runTool(ARGS, { ...probe.e, PATH: `${bin}:${gitDir}` });
    assert.equal(code, 1);
    assert.deepEqual(
      lines.map((line) => line.event),
      ["jobs-unreadable", "pass"]
    );
    assert.equal(jobs.size, held);
  });

  test("refuses bad arguments with exit 2 and creates nothing", async () => {
    const { code } = await runTool(["--once"], toolEnv());
    assert.equal(code, 2);
  });

  test("refuses a flag with no value and an unknown argument on stderr without their text, with exit 2", async () => {
    const item = JSON.stringify({
      repositoryId: LEGION.repositoryId,
      engine: ENGINE_A.hash,
      commit: "c".repeat(40),
      reason: "PRIVATE reason",
      requestedBy: "PRIVATE-person@example.com",
    });
    const held = jobs.size;
    const runs = [
      [
        [...ARGS, "--withdraw-image", "--withdrawal", item],
        "trigger: --withdraw-image needs a value\n",
      ],
      [[...ARGS, "/local/PRIVATE"], `trigger: unknown argument at position ${ARGS.length + 1}\n`],
    ];
    for (const [args, expected] of runs) {
      const { code, lines, stderr } = await runTool(args, toolEnv());
      assert.deepEqual({ code, lines, stderr }, { code: 2, lines: [], stderr: expected });
    }
    assert.equal(jobs.size, held);
  });
});
