// gc of the pod store (R5): its rules on stored bases, the store setting, and the loop's pass.
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";
import { loopPass } from "../lib/gc.mjs";
import { collectRepository, storeRoot } from "../lib/podstore.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { env, run, tmpdir } from "./helpers.mjs";
import { ENGINE2, fakeBase, gen, generationsIn, holdBase, lockStore } from "./store-helpers.mjs";

test("gc keeps the newest base of each engine and each held base, and deletes the others; a withdrawn base is never the newest", async () => {
  const store = path.join(tmpdir("cgb-rules."), "store");
  for (const [n, engine] of [[1], [2], [3], [4], [5, ENGINE2], [6, ENGINE2]])
    fakeBase(store, gen(n), n, 4096, engine);
  const read = await holdBase(store, gen(2));
  try {
    const first = await collectRepository(store, REPO, ID);
    assert.deepEqual(
      generationsIn(store),
      [gen(2), gen(4)],
      "the newest (4) and the held (2) stay"
    );
    assert.deepEqual(
      generationsIn(store, ENGINE2),
      [gen(6)],
      "the second engine keeps its own newest"
    );
    assert.deepEqual(first.deleted.map((d) => d.generation).sort(), [gen(1), gen(3), gen(5)]);
    // 4 is withdrawn: the newest base that is not withdrawn is the held 2, and the withdrawn 4 goes.
    const withdrawn = (_root, _repo, _id, _engine, generation) => generation === gen(4);
    await collectRepository(store, REPO, ID, { isWithdrawn: withdrawn });
    assert.deepEqual(generationsIn(store), [gen(2)]);
  } finally {
    read.child.kill("SIGTERM");
    await read.ended;
  }
  await collectRepository(store, REPO, ID, { isWithdrawn: () => true });
  assert.deepEqual(generationsIn(store), [], "an unheld withdrawn base goes, the newest too");
  assert.deepEqual(generationsIn(store, ENGINE2), []);
});

test("CODEGRAPH_BASES_STORE names the store over the default roots", () => {
  const chosen = tmpdir("cgb-chosen.");
  const defaults = [
    "/legion/scratch/data/codegraph-shared",
    "/work/.codegraph-shared",
    path.join(os.homedir(), ".cache", "codegraph-shared"),
  ];
  const fallback = storeRoot({ HOME: os.homedir() });
  assert.ok(
    defaults.includes(fallback),
    `CONTROL: without the setting the root is a default (${fallback})`
  );
  assert.equal(storeRoot({ HOME: os.homedir(), CODEGRAPH_BASES_STORE: chosen }), chosen);
  const e = env({ CODEGRAPH_BASES_STORE: chosen, CODEGRAPH_BASES_GC_LOOP: "off" });
  fakeBase(chosen, gen(1), 1);
  const newest = fakeBase(chosen, gen(2), 2);
  const result = run(["gc"], e);
  assert.equal(result.code, 0, result.stderr);
  assert.deepEqual(generationsIn(chosen), [newest], "gc works in the store the setting names");
  // The log rule: gc, the loop's status and --ensure name no path, the store's root included.
  for (const [name, out] of [
    ["gc", result.stdout],
    ["gc-loop", run(["gc-loop"], e).stdout],
    ["gc-loop --ensure", run(["gc-loop", "--ensure"], e).stdout],
  ])
    assert.ok(!out.includes(chosen), `${name} names no path: ${out}`);
  const usage = run(["no-such-command"], e);
  assert.match(usage.stderr, /CODEGRAPH_BASES_STORE/, "the usage text names the setting");
});

test("a loop pass runs each hook before gc, and a failing hook stops neither the next one nor gc; a hook's failure is its code, never its message", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  const older = fakeBase(store, gen(1), 1);
  const newer = fakeBase(store, gen(2), 2);
  const seen = [];
  const result = await loopPass({
    root: store,
    env: e,
    hooks: [
      async () => {
        seen.push(generationsIn(store));
        throw Object.assign(new Error(`EACCES: permission denied, open '${store}/marks/x'`), {
          code: "EACCES",
        });
      },
      async () => {
        throw new TypeError(`cannot read ${store}/marks/y`);
      },
      async () => {
        seen.push(generationsIn(store));
        return { marks: 0 };
      },
    ],
  });
  assert.deepEqual(
    seen,
    [[newer, older].sort(), [newer, older].sort()],
    "both hooks ran before gc"
  );
  assert.deepEqual(result.hooks, [
    { ok: false, error: "EACCES" },
    { ok: false, error: "TypeError" },
    { ok: true, result: { marks: 0 } },
  ]);
  assert.equal(result.deleted, 1);
  assert.deepEqual(generationsIn(store), [newer], "gc ran after the hooks");
});

test("a repository whose gc pass fails is reported, and the pass goes on to the repositories after it", async () => {
  const e = env({ CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS: "1" });
  const store = e.CODEGRAPH_BASES_STORE;
  // FIRST comes ahead of REPO in the pass; a process holds FIRST's store lock, so its pass cannot take it.
  const FIRST = "github.com/aaaa/first";
  const firstBases = path.join(store, ENGINE, ...FIRST.split("/"), "7", "bases", gen(9));
  fs.mkdirSync(firstBases, { recursive: true });
  fs.writeFileSync(path.join(firstBases, "codegraph.db"), "");
  fs.writeFileSync(
    path.join(firstBases, "entry.json"),
    JSON.stringify({ entry: { generation: gen(9) } })
  );
  const unused = fakeBase(store, gen(1), 1);
  const newer = fakeBase(store, gen(2), 2);
  const locker = await lockStore(store, FIRST, 7);
  try {
    const result = run(["gc"], e);
    assert.equal(
      result.code,
      1,
      `gc reports the failed repository: ${result.stdout}${result.stderr}`
    );
    assert.equal(result.json?.state, "partial", result.stdout);
    assert.deepEqual(
      result.json.failed.map((f) => [f.repo, f.repositoryId]),
      [[FIRST, 7]]
    );
    assert.deepEqual(
      result.json.failed.map((f) => f.error),
      ["lock-timeout"],
      "a repository it could not lock is reported by a stable reason"
    );
    assert.ok(
      !result.stdout.includes(store),
      `the output names no path, the store's root included (the log rule): ${result.stdout}`
    );
    assert.deepEqual(
      generationsIn(store),
      [newer],
      `REPO's pass ran after FIRST's failed: ${unused} is gone`
    );
  } finally {
    locker.child.kill("SIGTERM");
    await locker.ended;
  }
});
