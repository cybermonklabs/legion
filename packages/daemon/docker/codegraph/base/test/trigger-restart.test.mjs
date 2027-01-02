// c-r17: matched pass histories over a fake clock, the fake manager and a file:// bucket pair, with and without a
// trigger restart (before a Job create, after a create, and after a failed Job ages out). Both histories must create
// the same Jobs, by name and UID count, with the same outcomes. Three broken triggers, emulated at the Kubernetes
// client, must fail the comparison.
import assert from "node:assert/strict";
import { test } from "node:test";
import { readJson } from "../lib/store.mjs";
import {
  BUILDER_LABEL,
  builderJob,
  COMMIT_LABEL,
  createIndexReader,
  createKube,
  createTrigger,
  createWithdrawnReader,
  jobStem,
} from "../trigger.mjs";
import { tmpdir } from "./helpers.mjs";
import {
  BUCKETS,
  createFileBackend,
  fakeClock,
  fakeManager,
  INFRA,
  image,
  LEGION,
  newestListed,
  publishEntry,
} from "./trigger-world.mjs";

const ENGINE = { hash: "1".repeat(64), image: image("1") };
const TIPS = { [LEGION.repo]: "a".repeat(40), [INFRA.repo]: "b".repeat(40) };
const MIN = 60_000;
const HOUR = 60 * MIN;
// Passes every 15 minutes; each Job runs 5 minutes after the pass that made it. The first legion Job fails, the
// second publishes; a day later both have aged out, legion's base loses an object, and a pass rebuilds it.
const STEPS = [
  { at: 0, step: "pass" },
  { at: 5 * MIN, step: "run" },
  { at: 15 * MIN, step: "pass" },
  { at: 20 * MIN, step: "run" },
  { at: 30 * MIN, step: "pass" },
  { at: 30 * MIN + 25 * HOUR, step: "expire" },
  { at: 31 * MIN + 25 * HOUR, step: "lose" },
  { at: 45 * MIN + 25 * HOUR, step: "pass" },
  { at: 50 * MIN + 25 * HOUR, step: "run" },
  { at: 60 * MIN + 25 * HOUR, step: "pass" },
];
// A restart kills pass number `pass` at its first create (before it is sent, or after the manager made the Job);
// a new trigger process runs its pass a minute later.
const RESTARTS = [
  { pass: 0, point: "before", name: "before a Job create" },
  { pass: 0, point: "after", name: "after a create" },
  { pass: 3, point: "before", name: "after a failed Job ages out, before the next create" },
  { pass: 3, point: "after", name: "after a failed Job ages out, after the next create" },
];

// The Kubernetes client of a process that dies at its first create.
function killedAt(kube, point, killed) {
  return {
    list: (labels) => kube.list(labels),
    async create(job) {
      if (point === "after") await kube.create(job);
      killed();
      return new Promise(() => {});
    },
  };
}

// A client that runs hook when its process starts.
function atStart(kube, hook) {
  return { ...kube, start: hook };
}

// The broken triggers of the negative controls, as a change to the client each process uses.
const VARIANTS = {
  // Names Jobs by the time of the create, so a Job made before a restart is not the restarted pass's Job.
  byTime: ({ kube, clock }) => ({
    list: (labels) => kube.list(labels),
    create: (job) => {
      const id = job.metadata.labels["codegraph-bases.theorem.dev/repository-id"];
      job.metadata.name = `cgb-${id}-t${clock.now() / 1000}`;
      return kube.create(job);
    },
  }),
  // Deletes each active builder Job when it starts and creates it again under the same name.
  recreate: ({ kube, manager }) =>
    atStart(kube, async () => {
      for (const job of await kube.list({ [BUILDER_LABEL]: "true" })) {
        if (job.status?.conditions?.length) continue;
        manager.remove(job.metadata.name);
        const { uid, creationTimestamp, ...metadata } = job.metadata;
        await kube.create({ ...job, metadata, status: undefined });
      }
    }),
  // Creates a Job of every repository's tip when it starts.
  everyRepository: ({ kube }) =>
    atStart(kube, async () => {
      for (const source of [LEGION, INFRA]) {
        const commit = TIPS[source.repo];
        const stem = jobStem({ repositoryId: source.repositoryId, engine: ENGINE.hash, commit });
        const held = (await kube.list({ [BUILDER_LABEL]: "true" })).filter((job) =>
          job.metadata.name.startsWith(stem)
        );
        const attempt =
          Math.max(0, ...held.map((job) => Number(job.metadata.name.slice(stem.length)))) + 1;
        await kube.create(
          builderJob({
            source,
            branch: "main",
            commit,
            engine: ENGINE,
            attempt,
            productionBuckets: BUCKETS,
          })
        );
      }
    }),
};

// One history: [{ name, uid, outcome }] of every Job the manager made, in order.
async function history({ restart, variant } = {}) {
  const clock = fakeClock();
  const start = clock.now();
  const manager = await fakeManager({ clock });
  const backend = createFileBackend(tmpdir("cgb-restart."));
  try {
    for (const bucket of [BUCKETS.west, BUCKETS.central])
      await publishEntry(backend, bucket, INFRA, ENGINE.hash, TIPS[INFRA.repo], 1);
    const onePass = async (kill) => {
      let kube = createKube({ endpoint: manager.url, token: async () => "manager-token" });
      if (variant) kube = VARIANTS[variant]({ kube, manager, clock });
      let killed;
      const dead = new Promise((resolve) => {
        killed = resolve;
      });
      await kube.start?.();
      if (kill) kube = killedAt(kube, kill, killed);
      const trigger = createTrigger({
        sources: [LEGION, INFRA],
        engines: [ENGINE],
        productionBuckets: BUCKETS,
        readTip: async (source) => ({ branch: "main", commit: TIPS[source.repo] }),
        newestUsable: createIndexReader({ backend, readJson }),
        withdrawn: createWithdrawnReader({ backend }),
        kube,
        log: () => {},
      });
      await Promise.race([trigger.tick(), dead]);
    };
    const firstLegion = () =>
      manager.created.find((made) => made.job.metadata.labels[COMMIT_LABEL] === TIPS[LEGION.repo]);
    let passes = 0;
    for (const { at, step } of STEPS) {
      clock.set(start + at);
      if (step === "pass") {
        if (restart?.pass === passes) {
          await onePass(restart.point);
          clock.set(clock.now() + MIN);
        }
        await onePass();
        passes++;
      } else if (step === "run") {
        await manager.run(async (job) => {
          if (job.metadata.uid === firstLegion()?.uid) return "Failed";
          const source =
            job.metadata.labels["codegraph-bases.theorem.dev/repository-id"] ===
            String(LEGION.repositoryId)
              ? LEGION
              : INFRA;
          for (const bucket of [BUCKETS.west, BUCKETS.central])
            await publishEntry(
              backend,
              bucket,
              source,
              ENGINE.hash,
              job.metadata.labels[COMMIT_LABEL],
              clock.now()
            );
          return "Complete";
        });
      } else if (step === "expire") {
        manager.expire();
      } else if (step === "lose") {
        const entry = await newestListed(backend, BUCKETS.west, LEGION, ENGINE.hash);
        await backend.remove(BUCKETS.west, entry.database.object, {
          generation: entry.database.objectGeneration,
        });
      }
    }
    return manager.created.map((made) => ({
      name: made.name,
      uid: made.uid,
      outcome: manager.outcome(made.uid),
    }));
  } finally {
    await manager.close();
  }
}

// The differences between two histories: the Job count, the UIDs of each name, and each Job's name and outcome.
function differences(without, withRestart) {
  const found = [];
  if (without.length !== withRestart.length)
    found.push(`jobs: ${without.length} without the restart, ${withRestart.length} with it`);
  const uids = (h) =>
    h.reduce((map, job) => map.set(job.name, (map.get(job.name) ?? 0) + 1), new Map());
  const a = uids(without);
  const b = uids(withRestart);
  for (const name of new Set([...a.keys(), ...b.keys()]))
    if (a.get(name) !== b.get(name))
      found.push(`${name}: ${a.get(name) ?? 0} UIDs without, ${b.get(name) ?? 0} with`);
  const shape = (h) => h.map((job) => `${job.name}=${job.outcome}`).join(" ");
  if (shape(without) !== shape(withRestart)) found.push("names and outcomes differ");
  return found;
}

// The names whose UID count differs: { name, without, with }.
const counts = (found) =>
  found
    .map((d) => d.match(/^(.*): (\d+) UIDs without, (\d+) with$/))
    .filter(Boolean)
    .map(([, name, without, withRestart]) => ({
      name,
      without: Number(without),
      with: Number(withRestart),
    }));

async function check(variant) {
  const without = await history({ variant });
  assert.deepEqual(
    differences(without, await history({ variant })),
    [],
    "the history is deterministic"
  );
  const found = {};
  for (const restart of RESTARTS)
    found[restart.name] = differences(without, await history({ restart, variant }));
  return { without, found };
}

test("c-r17: a restart before a create, after a create, or after a failed Job ages out creates the same Jobs", async () => {
  const { without, found } = await check();
  for (const [name, list] of Object.entries(found)) assert.deepEqual(list, [], name);
  // The history covers what the restarts must not change: a failed Job, its retry, the age-out and a rebuild under
  // the failed Job's name.
  const legion = without.filter((job) => job.name.startsWith(`cgb-${LEGION.repositoryId}-`));
  assert.deepEqual(
    legion.map((job) => job.outcome),
    ["Failed", "Complete", "Complete"]
  );
  assert.equal(legion[2].name, legion[0].name, "the rebuild reuses the aged-out failed Job's name");
  assert.notEqual(legion[2].uid, legion[0].uid);
  assert.equal(without.length, 3, "agent-infra's published tip gets no Job");
});

test("c-r17 fails for a trigger that names Jobs by time: a second Job after the restart", async () => {
  const { found } = await check("byTime");
  assert.ok(
    counts(found["after a create"]).some((c) => c.without === 0 && c.with === 1),
    JSON.stringify(found)
  );
});

test("c-r17 fails for a trigger that deletes and creates a Job of the same name: one more UID", async () => {
  const { found } = await check("recreate");
  assert.ok(
    counts(found["after a create"]).some((c) => c.without >= 1 && c.with > c.without),
    JSON.stringify(found)
  );
});

test("c-r17 fails for a trigger that creates a Job of every repository when it starts: extra Jobs", async () => {
  const { found } = await check("everyRepository");
  for (const [name, list] of Object.entries(found))
    assert.ok(
      list.some((d) => /^jobs: \d+ without the restart, \d+ with it$/.test(d)),
      `${name}: ${JSON.stringify(list)}`
    );
});
