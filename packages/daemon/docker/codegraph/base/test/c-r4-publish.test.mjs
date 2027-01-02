// c-r4-publish (R4): the builder's publish, with the file:// backend and with a fake Cloud Storage server.
//   race        Two publishes create the first index of one repository and engine at the same time: one creation and
//               one HTTP 412 refusal, and the first index stays.
//   preemption  A builder pod stopped after its first object write and before its index write, then a second pod of
//               the same Job, as after a preemption: the second pod uses a new generation name, and the index lists one
//               entry for the commit.
//   order       An older commit's Job that ends after a newer commit's Job puts no entry above it.
//   inverse     The other way round (review finding 2): a Job that took its time before an older tip's Job, and fetched
//               the later tip after that Job published, lists the later tip as the newest entry, whether the order
//               meets it at the check before its build or at its index compare-and-swap. In the file:// world alone,
//               since the fake server's pod fetches no source.
//   stale tip   The completion order of the third review (review 3-2): a Job whose fetch began first fetched the later
//               tip and published it; a Job whose fetch began after that fetched the old tip, and reaches its index
//               compare-and-swap last. By the runSequence it is the later Job, but the branch, read again there, names
//               the later tip: the old tip gets no entry. In both worlds: the fake server's pod reads the branch from a
//               file the test moves (test/publish-pod.mjs).
// Each negative control runs its arm against a copy of the tool with the defect the check names (test/mutant.mjs),
// and the arm must fail there. In the file:// world a pod is `codegraph-base build` as its Job runs it; against the
// fake server it is test/publish-pod.mjs, the builder's publish, since a build there cannot fetch its source.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { describe, test } from "node:test";
import { objectNames } from "../lib/model.mjs";
import { fakeGcs } from "./fake-gcs.mjs";
import { BUILDER, ENGINE, HISTORY, ID, REPO } from "./flow-helpers.mjs";
import { env, git, HERE, repo, tmpdir } from "./helpers.mjs";
import { mutant, REAL } from "./mutant.mjs";
import { pauseAt, reached, release } from "./pause.mjs";

const INDEX = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
const GENERATIONS = INDEX.replace(/index\.json$/, "generations/");
const BUCKETS = { "us-west1": "west", "us-central1": "central" };
const PAUSE = "after-first-object-write";
const FETCH_PAUSE = "before-tip-fetch";
const POD = path.join(HERE, "publish-pod.mjs");
const hex = (n) => crypto.randomBytes(n / 2).toString("hex");
const sha256 = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");

// The defects of the negative controls.
const DEFECTS = {
  // The first index create goes with no ifGenerationMatch=0.
  race: () =>
    mutant({
      file: "lib/store.mjs",
      from: "{ ifGenerationMatch: current ? current.generation : 0 }",
      to: "current ? { ifGenerationMatch: current.generation } : {}",
    }),
  // Every pod uses one generation name, so a second pod of a Job reuses the first pod's.
  preemption: () =>
    mutant({
      file: "lib/build.mjs",
      from: "return crypto.randomUUID();",
      to: 'return "0000000a-0000-4000-8000-00000000000a";',
    }),
  // The builder appends without its order check: no runSequence comparison and no second read of the branch, so each
  // build whose commit the newest usable entry does not name appends.
  order: () =>
    mutant({
      file: "lib/build.mjs",
      from: "async function place(index, tip, gone, retip) {",
      to: 'async function place(index, tip, gone, retip) {\n  if (ordering(index, tip.commit, tip.observedAt, gone)?.result !== "skipped") return { decided: null, runSequence: tip.observedAt };',
    }),
  // The check before the build decides against the index alone: no second read of the branch.
  inverse: () =>
    mutant({
      file: "lib/build.mjs",
      from: "const { decided } = await place(current?.value, tip, gone, retip);",
      to: "const { decided } = await place(current?.value, tip, gone, null);",
    }),
  // The index compare-and-swap decides against the index alone: no second read of the branch.
  inverseAtPublish: () =>
    mutant({
      file: "lib/build.mjs",
      from: "({ decided, runSequence } = await place(index, tip, gone, retip));",
      to: "({ decided, runSequence } = await place(index, tip, gone, null));",
    }),
  // The branch is read again only when the index already says superseded (the parent implementation): an append by
  // runSequence above an entry of another commit reads nothing.
  staleTip: () =>
    mutant({
      file: "lib/build.mjs",
      from: 'if (!retip || usable.length === 0 || decided?.result === "skipped")',
      to: 'if (!retip || decided?.result !== "superseded")',
    }),
};

// A world of one backend kind ("file" or "gcs"), whose backend comes from lib (the tool or a control's copy).
async function world(kind, lib) {
  const e = env({ CODEGRAPH_BASES_TEST_IDENTITY: BUILDER });
  const w = { kind, lib, e, close: async () => {} };
  if (kind === "file") {
    const { createFileBackend } = await lib.import("lib/file-backend.mjs");
    const dir = e.CODEGRAPH_BASES_BACKEND.slice("file://".length);
    fs.mkdirSync(dir, { recursive: true });
    w.backend = createFileBackend(dir);
  } else {
    const { createGcsBackend } = await lib.import("lib/gcs.mjs");
    // The fake clock starts now, so the objects' creation times and the pods' clocks agree.
    w.gcs = fakeGcs({ start: Date.now() });
    w.endpoint = await w.gcs.listen();
    w.backend = createGcsBackend({ endpoint: w.endpoint, token: async () => w.gcs.state.token });
    w.close = () => w.gcs.close();
  }
  return w;
}

async function inWorld(kind, lib, arm, seen = {}) {
  const w = await world(kind, lib);
  try {
    await arm(w, seen);
  } finally {
    await w.close();
  }
}

async function readIndex(w, bucket) {
  const got = await w.backend.read(bucket, INDEX);
  return got ? { ...JSON.parse(got.data), objectGeneration: got.generation } : null;
}

// The generation names that have objects in bucket.
async function generationNames(w, bucket) {
  const objects = await w.backend.list(bucket, GENERATIONS, { versions: true });
  return [...new Set(objects.map((o) => o.name.slice(GENERATIONS.length).split("/")[0]))];
}

// One builder pod of job: { child, done }, done resolving to { code, signal, json, stderr }. In the file:// world the
// commit is the one source's main names when the pod fetches it. Against the fake server, branch names a file that
// holds the commit the branch names now, which the pod reads when it reads the branch again (none: no second read).
function pod(w, { job, commit, source, pause, branch }) {
  let args;
  let extra = {};
  if (w.kind === "file") {
    args = [
      w.lib.tool,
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
      w.e.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${source}`,
      "--job",
      job,
      "--pod-uid",
      crypto.randomUUID(),
      "--workdir",
      tmpdir("cgb-pod."),
    ];
  } else {
    args = [POD];
    extra = {
      CGB_POD: JSON.stringify({
        root: w.lib.root,
        endpoint: w.endpoint,
        token: w.gcs.state.token,
        buckets: BUCKETS,
        repo: REPO,
        repositoryId: ID,
        engine: ENGINE,
        commit,
        tree: hex(40),
        job,
        workdir: tmpdir("cgb-pod."),
        branch,
      }),
    };
  }
  const child = spawn(process.execPath, ["--disable-warning=ExperimentalWarning", ...args], {
    env: { ...w.e, ...extra, ...(pause?.env ?? {}) },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stdout = "";
  let stderr = "";
  child.stdout.on("data", (c) => {
    stdout += c;
  });
  child.stderr.on("data", (c) => {
    stderr += c;
  });
  const done = new Promise((resolve) =>
    child.on("close", (code, signal) => {
      let json = null;
      try {
        json = JSON.parse(stdout.trim().split("\n").at(-1));
      } catch {}
      resolve({ code, signal, json, stderr });
    })
  );
  return { child, done };
}

// A built base of commit in dir, as publish takes it, whose tip fetch began at observedAt.
function built(dir, backend, commit, observedAt) {
  const generation = crypto.randomUUID();
  const compressed = path.join(dir, `${generation}.zst`);
  const bytes = crypto.randomBytes(64);
  fs.writeFileSync(compressed, bytes);
  const manifestBytes = Buffer.from(`{"generation":"${generation}"}\n`);
  return {
    backend,
    bucket: "west",
    names: objectNames(REPO, ID, ENGINE, generation),
    manifestBytes,
    manifestDigest: { size: manifestBytes.length, sha256: sha256(manifestBytes) },
    compressed,
    packed: { size: bytes.length, sha256: sha256(bytes) },
    raw: { size: 128, sha256: sha256(bytes) },
    tip: { commit, tree: hex(40), observedAt },
    generation,
    created: new Date(observedAt).toISOString(),
    job: "cgb-race",
    opts: { repo: REPO, repositoryId: ID },
    engine: { cli: "1.6.4", settings: {} },
    hash: ENGINE,
  };
}

// backend with every upload of the index recorded as { ifGenerationMatch, status, generation }; in the file:// world
// the first `hold` of them wait until all have arrived, so both racers read no index before either writes. The fake
// server holds them itself (its barrier).
function watched(backend, uploads, hold) {
  const gate = [];
  const wrapped = Object.create(backend);
  wrapped.upload = async (bucket, name, source, options = {}) => {
    if (name !== INDEX) return backend.upload(bucket, name, source, options);
    if (gate.length < hold) {
      const arrived = Promise.withResolvers();
      gate.push(arrived);
      if (gate.length === hold) for (const g of gate) g.resolve();
      await arrived.promise;
    }
    const row = { ifGenerationMatch: options.ifGenerationMatch ?? null };
    try {
      const put = await backend.upload(bucket, name, source, options);
      uploads.push({ ...row, status: 200, generation: put.generation });
      return put;
    } catch (error) {
      uploads.push({ ...row, status: error.status ?? String(error.message) });
      throw error;
    }
  };
  return wrapped;
}

async function race(w) {
  const { publish } = await w.lib.import("lib/build.mjs");
  const uploads = [];
  const backend = watched(w.backend, uploads, w.kind === "file" ? 2 : 0);
  if (w.gcs) w.gcs.barrier((_bucket, name) => name === INDEX, 2);
  // Two pods of one commit publish at once; neither finds an index.
  const commit = hex(40);
  const dir = tmpdir("cgb-race.");
  const now = Date.now();
  const bases = [built(dir, backend, commit, now), built(dir, backend, commit, now + 1)];
  const results = await Promise.all(bases.map((base) => publish(base)));
  assert.deepEqual(
    uploads
      .slice(0, 2)
      .map((u) => u.status)
      .sort(),
    [200, 412],
    `race: one creation and one HTTP 412 refusal; the index writes were ${JSON.stringify(uploads)}`
  );
  const created = uploads.find((u) => u.status === 200);
  const winner = bases[results.findIndex((r) => r.result === "published")];
  assert.ok(winner, `race: one publish lists its entry: ${JSON.stringify(results)}`);
  const index = await readIndex(w, "west");
  assert.deepEqual(
    [index?.objectGeneration, index?.entries.map((e) => e.generation)],
    [created.generation, [winner.generation]],
    "race: the first index stays"
  );
  assert.deepEqual(
    results.map((r) => r.result).sort(),
    ["published", "skipped"],
    "race: the refused publish finds the commit listed and publishes nothing"
  );
}

async function preemption(w, seen) {
  const source = w.kind === "file" ? repo(HISTORY) : null;
  const commit = source ? source.commits[1] : hex(40);
  if (source) git(source.dir, "update-ref", "refs/heads/main", commit);
  const pause = pauseAt(PAUSE);
  const first = pod(w, { job: "cgb-preempted", commit, source: source?.dir, pause });
  const pid = await reached(pause.dir, PAUSE, 30_000);
  assert.equal(pid, first.child.pid, "preemption: the first pod itself stopped at its pause point");
  first.child.kill("SIGKILL");
  seen.first = await first.done;
  assert.equal(seen.first.signal, "SIGKILL");
  const left = await generationNames(w, "west");
  assert.equal(
    left.length,
    1,
    `preemption: the first pod wrote objects of one generation: ${left}`
  );
  assert.equal(await readIndex(w, "west"), null, "preemption: the first pod wrote no index");
  // The Job starts a second pod.
  seen.second = await pod(w, { job: "cgb-preempted", commit, source: source?.dir }).done;
  const generation = seen.second.json?.generation;
  assert.notEqual(generation, left[0], "preemption: the second pod uses a new generation name");
  assert.equal(seen.second.code, 0, `preemption: the second pod publishes: ${seen.second.stderr}`);
  for (const bucket of Object.values(BUCKETS)) {
    const index = await readIndex(w, bucket);
    assert.deepEqual(
      (index?.entries ?? []).filter((e) => e.commit === commit).map((e) => e.generation),
      [generation],
      `preemption: ${bucket}'s index lists one entry for the commit`
    );
  }
}

async function order(w, seen) {
  const source = w.kind === "file" ? repo(HISTORY) : null;
  const older = source ? source.commits[1] : hex(40);
  const newer = source ? source.commits[2] : hex(40);
  if (source) git(source.dir, "update-ref", "refs/heads/main", older);
  // The older commit's Job fetches its tip first, then stops after its first object write.
  const pause = pauseAt(PAUSE);
  const late = pod(w, { job: "cgb-older", commit: older, source: source?.dir, pause });
  await reached(pause.dir, PAUSE, 30_000);
  if (source) git(source.dir, "update-ref", "refs/heads/main", newer);
  seen.newer = await pod(w, { job: "cgb-newer", commit: newer, source: source?.dir }).done;
  assert.equal(seen.newer.code, 0, `order: the newer commit's Job publishes: ${seen.newer.stderr}`);
  release(pause.dir, PAUSE);
  seen.older = await late.done;
  assert.equal(seen.older.code, 0, `order: the older commit's Job ends: ${seen.older.stderr}`);
  for (const bucket of Object.values(BUCKETS)) {
    const commits = ((await readIndex(w, bucket))?.entries ?? []).map((e) => e.commit);
    assert.equal(
      commits.at(-1),
      newer,
      `order: the older commit's Job puts no entry above the newer one in ${bucket}: ${JSON.stringify(commits)}`
    );
  }
  assert.equal(
    seen.older.json?.state,
    "superseded",
    "order: the older commit's Job publishes nothing"
  );
}

// What both inverse arms require once the first Job ends: it fetched the later tip, the index's newest entry in each
// bucket names that tip, its entry orders last by runSequence too (pods take the highest runSequence first), and the
// Job published.
async function laterTipListed(w, seen, arm, newer) {
  assert.equal(seen.late.code, 0, `${arm}: the first Job ends: ${seen.late.stderr}`);
  assert.equal(
    seen.late.json?.commit,
    newer,
    `${arm}: CONTROL: the first Job fetched the later tip`
  );
  for (const bucket of Object.values(BUCKETS)) {
    const entries = (await readIndex(w, bucket))?.entries ?? [];
    const commits = entries.map((e) => e.commit);
    assert.equal(
      commits.at(-1),
      newer,
      `${arm}: the index's newest entry in ${bucket} is the later tip the first Job fetched: ${JSON.stringify(commits)}`
    );
    const last = entries.at(-1).runSequence;
    assert.ok(
      entries.slice(0, -1).every((e) => e.runSequence < last),
      `${arm}: the later tip's entry orders last by runSequence in ${bucket}: ${JSON.stringify(entries.map((e) => e.runSequence))}`
    );
  }
  assert.equal(seen.late.json?.state, "published", `${arm}: the first Job publishes the later tip`);
}

// The reviewer's order (review finding 2): the first Job takes its time and stops before its fetch; a second Job
// fetches and publishes the old tip; the branch moves on; the first Job goes on and fetches the later tip. An entry of a
// later tip fetch names another commit at the first Job's check before its build.
async function inverse(w, seen) {
  const source = repo(HISTORY);
  const [older, newer] = [source.commits[1], source.commits[2]];
  git(source.dir, "update-ref", "refs/heads/main", older);
  const first = pauseAt(FETCH_PAUSE);
  const late = pod(w, { job: "cgb-later-tip", source: source.dir, pause: first });
  await reached(first.dir, FETCH_PAUSE, 30_000);
  seen.early = await pod(w, { job: "cgb-old-tip", source: source.dir }).done;
  assert.equal(
    seen.early.json?.state,
    "published",
    `inverse: CONTROL: the second Job publishes the old tip: ${seen.early.stderr}`
  );
  git(source.dir, "update-ref", "refs/heads/main", newer);
  release(first.dir, FETCH_PAUSE);
  seen.late = await late.done;
  await laterTipListed(w, seen, "inverse", newer);
}

// The same order met at the first Job's index compare-and-swap: the first Job takes its time and stops before its
// fetch; the second fetches the old tip and stops after its first object write; the branch moves on; the first fetches
// the later tip, finds no index, builds, and stops after its first object write; the second lists the old tip; then the
// first goes on.
async function inverseAtPublish(w, seen) {
  const source = repo(HISTORY);
  const [older, newer] = [source.commits[1], source.commits[2]];
  git(source.dir, "update-ref", "refs/heads/main", older);
  const first = pauseAt(FETCH_PAUSE, PAUSE);
  const late = pod(w, { job: "cgb-later-tip", source: source.dir, pause: first });
  await reached(first.dir, FETCH_PAUSE, 30_000);
  const second = pauseAt(PAUSE);
  const early = pod(w, { job: "cgb-old-tip", source: source.dir, pause: second });
  await reached(second.dir, PAUSE, 30_000);
  git(source.dir, "update-ref", "refs/heads/main", newer);
  release(first.dir, FETCH_PAUSE);
  await reached(first.dir, PAUSE, 30_000);
  release(second.dir, PAUSE);
  seen.early = await early.done;
  assert.equal(
    seen.early.json?.state,
    "published",
    `inverse at publish: CONTROL: the second Job publishes the old tip: ${seen.early.stderr}`
  );
  release(first.dir, PAUSE);
  seen.late = await late.done;
  await laterTipListed(w, seen, "inverse at publish", newer);
}

// The completion order of the third review (review 3-2). The first Job takes its time, so its fetch begins first, and
// stops (file:// world: before its fetch; fake server: after its first object write). The second Job takes its time
// after that, fetches the old tip, and stops after its first object write. The branch moves on. The first Job goes on,
// fetches the later tip, and lists it. Then the second Job goes on to its index compare-and-swap.
async function staleTip(w, seen) {
  const source = w.kind === "file" ? repo(HISTORY) : null;
  const older = source ? source.commits[1] : hex(40);
  const newer = source ? source.commits[2] : hex(40);
  const branch = source ? null : path.join(tmpdir("cgb-branch."), "main");
  const moveTo = (commit) =>
    source
      ? git(source.dir, "update-ref", "refs/heads/main", commit)
      : fs.writeFileSync(branch, `${commit}\n`);
  moveTo(older);
  const firstPoint = source ? FETCH_PAUSE : PAUSE;
  const first = pauseAt(firstPoint);
  const early = pod(w, {
    job: "cgb-later-tip",
    commit: newer,
    source: source?.dir,
    pause: first,
    branch,
  });
  await reached(first.dir, firstPoint, 30_000);
  const second = pauseAt(PAUSE);
  const late = pod(w, {
    job: "cgb-old-tip",
    commit: older,
    source: source?.dir,
    pause: second,
    branch,
  });
  await reached(second.dir, PAUSE, 30_000);
  moveTo(newer);
  release(first.dir, firstPoint);
  seen.early = await early.done;
  assert.equal(
    seen.early.json?.state,
    "published",
    `stale tip: CONTROL: the Job whose fetch began first publishes: ${seen.early.stderr}`
  );
  if (source)
    assert.equal(
      seen.early.json?.commit,
      newer,
      "stale tip: CONTROL: the Job whose fetch began first fetched the later tip"
    );
  release(second.dir, PAUSE);
  seen.late = await late.done;
  assert.equal(seen.late.code, 0, `stale tip: the old tip's Job ends: ${seen.late.stderr}`);
  for (const bucket of Object.values(BUCKETS)) {
    const commits = ((await readIndex(w, bucket))?.entries ?? []).map((e) => e.commit);
    assert.equal(
      commits.at(-1),
      newer,
      `stale tip: the index's newest entry in ${bucket} is the later tip, not the old tip a Job fetched after it: ${JSON.stringify(commits)}`
    );
  }
  assert.equal(
    seen.late.json?.state,
    "superseded",
    "stale tip: the Job that fetched the old tip publishes nothing"
  );
}

// Runs arm against lib in a new world, requires it to fail, records its failure, and returns it.
async function fails(t, kind, lib, arm, pattern) {
  const seen = {};
  let failure = null;
  try {
    await inWorld(kind, lib, arm, seen);
  } catch (error) {
    failure = error;
  }
  assert.ok(failure, "the arm passed against the defect");
  t.diagnostic(`the arm failed: ${String(failure.message).split("\n")[0]}`);
  assert.match(failure.message, pattern);
  return seen;
}

for (const kind of ["file", "gcs"]) {
  describe(`c-r4-publish, ${kind === "file" ? "file:// backend" : "fake Cloud Storage server"}`, {
    concurrency: 6,
  }, () => {
    test("race: two first-index creates at once give one creation and one HTTP 412, and the first index stays", () =>
      inWorld(kind, REAL, race));

    test("negative control: a first index create without ifGenerationMatch=0 fails the race arm", (t) =>
      fails(t, kind, DEFECTS.race(), race, /^race: one creation and one HTTP 412 refusal/));

    test("preemption: a second pod after a pod killed between its first object and its index uses a new generation name, and the index lists one entry for the commit", () =>
      inWorld(kind, REAL, preemption));

    test("negative control: a second pod that reuses the first pod's generation name fails on the existing object", async (t) => {
      const seen = await fails(
        t,
        kind,
        DEFECTS.preemption(),
        preemption,
        /^preemption: the second pod uses a new generation name/
      );
      const said = `${JSON.stringify(seen.second?.json)} ${seen.second?.stderr}`;
      const failed = said.match(
        /precondition failed: gs:\/\/(west|central)\/\S+\/manifest\.json is not at generation 0/
      );
      assert.ok(failed, `the second pod failed on the first pod's manifest object: ${said}`);
      t.diagnostic(`the second pod (exit ${seen.second.code}): ${failed[0]}`);
      assert.notEqual(seen.second.code, 0);
    });

    test("order: an older commit's Job that ends after a newer commit's Job puts no entry above it", () =>
      inWorld(kind, REAL, order));

    test("negative control: a builder that appends without its order check puts the older commit above the newer one", (t) =>
      fails(
        t,
        kind,
        DEFECTS.order(),
        order,
        /^order: the older commit's Job puts no entry above the newer one/
      ));

    test("stale tip: a Job whose fetch began after a later tip's Job, and that fetched the old tip, lists nothing above the later tip (review 3-2)", () =>
      inWorld(kind, REAL, staleTip));

    test("negative control: a branch read only when the index says superseded lets the old tip append above the later tip", (t) =>
      fails(
        t,
        kind,
        DEFECTS.staleTip(),
        staleTip,
        /^stale tip: the index's newest entry in \S+ is the later tip/
      ));

    if (kind === "file") {
      test("inverse: a Job that took its time before an older tip's Job and fetched the later tip after it lists that tip newest (review finding 2)", () =>
        inWorld(kind, REAL, inverse));

      test("negative control: a check before the build with no second read of the branch leaves the old tip newest", (t) =>
        fails(
          t,
          kind,
          DEFECTS.inverse(),
          inverse,
          /^inverse: the index's newest entry in \S+ is the later tip/
        ));

      test("inverse at publish: the same order met at the index compare-and-swap lists the later tip newest (review finding 2)", () =>
        inWorld(kind, REAL, inverseAtPublish));

      test("negative control: an index compare-and-swap with no second read of the branch leaves the old tip newest", (t) =>
        fails(
          t,
          kind,
          DEFECTS.inverseAtPublish(),
          inverseAtPublish,
          /^inverse at publish: the index's newest entry in \S+ is the later tip/
        ));
    }
  });
}
