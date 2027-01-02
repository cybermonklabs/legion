// Every removal of a whole tree goes through trash/ and the emptier's rm child process (store.discard), so none holds
// back the service's own work: a failed or dropped build's checkout, a checkout that a bucket base did not use, the
// kept checkout of a build a start did not take back, an install's leftovers, and an evicted tree. rmSync held the
// whole process (about 2 s for one legion tree, 64,773 files) and fs.rm filled libuv's thread pool, which also runs
// every DNS lookup (F12). Eviction still frees the space before it picks the next tree: it awaits each removal, and
// reads again, before each one, which trees a query reads, was used or is the default branch's head.
import assert from "node:assert/strict";
import dns from "node:dns";
import fs from "node:fs";
import path from "node:path";
import { monitorEventLoopDelay } from "node:perf_hooks";
import { after, before, test } from "node:test";
import { createStore, EVICT_GRACE_MS } from "../src/store.mjs";
import { tmpdir } from "./helpers.mjs";
import { askStarted, end } from "./pump-setup.mjs";
import { ID, quickService, sharedGitHub, sleep, waitFor } from "./quick-service.mjs";
import { BOUND_MS, fillTree, sampleWhile, summary, timed } from "./trash-setup.mjs";

const sha = (c) => c.repeat(40);
const lookup = () => dns.promises.lookup("localhost");

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(async () => {
  await shared?.close();
});

// A staged checkout of commit with a database to install.
function stage(store, commit) {
  const staging = store.newStaging(ID, commit);
  fs.mkdirSync(path.join(staging, "legion"), { recursive: true });
  const dbFile = path.join(staging, "upload.db");
  fs.writeFileSync(dbFile, `db-${commit}`);
  return { staging, dbFile };
}

const install = (store, commit, staged = stage(store, commit)) =>
  store.install({ repositoryId: ID, commit, name: "legion", ...staged, source: "build" });

// A store with one ready tree per letter, least recently used first, all past the grace time; the first tree holds
// big = { dirs, files } more files. freeRatio(store) is the free share of the volume as the store reads it.
function storeOf(letters, { big, freeRatio = () => 0 }) {
  let clock = 1_000_000;
  const store = createStore({
    dataRoot: tmpdir("cgq-data."),
    now: () => clock,
    freeRatio: () => freeRatio(store),
  });
  for (const c of letters) {
    install(store, sha(c));
    clock += 10;
  }
  if (big) fillTree(path.join(store.treeBase(ID, sha(letters[0])), "big"), big);
  clock += 2 * EVICT_GRACE_MS;
  return store;
}

// Whether commit's tree is anywhere on the volume: in trees/, or in trash/ until the emptier removed it.
const holds = (store, commit) =>
  fs.existsSync(store.treeBase(ID, commit)) ||
  fs.readdirSync(store.dirs.trash).some((n) => n.startsWith(`${commit}.`));

test("an eviction of a large tree holds neither the event loop nor a DNS lookup 200 ms, and its space is free when the eviction returns", async (t) => {
  const [a, b] = [sha("a"), sha("b")];
  // The volume is short of space while tree a is on it.
  const store = storeOf(["a", "b"], {
    big: { dirs: 60, files: 1000 },
    freeRatio: (s) => (holds(s, a) ? 0 : 1),
  });
  const delay = monitorEventLoopDelay({ resolution: 10 });
  // The monitor records a delay only from its second tick on: it is on, and has ticked, before the eviction starts.
  delay.enable();
  let evicted = null;
  const sampled = sampleWhile(() => evicted === null, { lookup });
  await sleep(120); // lookups are under way before the eviction starts
  evicted = await store.evict({});
  await sleep(50); // the delay monitor's timer runs once after a block, to record it
  delay.disable();
  const samples = await sampled;
  const report = `event loop delay max ${(delay.max / 1e6).toFixed(1)} ms; lookups ${summary(samples.lookup)}`;
  t.diagnostic(report);
  assert.deepEqual(
    {
      evicted: evicted.map((e) => e.commit),
      freeWhenReturned: !holds(store, a),
      slowLoop: delay.max / 1e6 >= BOUND_MS,
      slowLookups: samples.lookup.filter((s) => s.ms >= BOUND_MS || !s.ok).length,
    },
    { evicted: [a], freeWhenReturned: true, slowLoop: false, slowLookups: 0 },
    report
  );
  assert.ok(store.readReady(ID, b), "tree b stays: a's removal freed the space");
});

test("two evictions at once remove only the tree whose removal frees the space", async () => {
  const [a, b] = [sha("a"), sha("b")];
  const store = storeOf(["a", "b"], {
    big: { dirs: 10, files: 1000 },
    freeRatio: (s) => (holds(s, a) ? 0 : 1),
  });
  const both = await Promise.all([store.evict({}), store.evict({})]);
  assert.deepEqual(
    both.map((list) => list.map((e) => e.commit)),
    [[a], []]
  );
  assert.ok(store.readReady(ID, b));
});

test("while an eviction removes a tree, a tree a query starts to read, one used, and one seen as the default branch's head stay", async () => {
  const [a, b, c, d] = ["a", "b", "c", "d"].map(sha);
  const store = storeOf(["a", "b", "c", "d"], { big: { dirs: 4, files: 1000 } }); // a volume that never frees
  const inUse = new Set();
  const evicting = store.evict({ inUse });
  assert.ok(!fs.existsSync(store.treeBase(ID, a)), "tree a left trees/ at once");
  inUse.add(`${ID}/${b}`);
  store.markUsed(ID, c);
  store.noteDefaultHead(ID, d);
  assert.deepEqual(
    (await evicting).map((e) => e.commit),
    [a]
  );
  assert.deepEqual(
    store
      .listReady(ID)
      .map((r) => r.commit)
      .sort(),
    [b, c, d]
  );
});

// An rm that fails on the trash entries of commit until allow() is called, and removes every other entry.
function failingRm(store, commit) {
  const dir = tmpdir("cgq-rm.");
  const allowed = path.join(dir, "allowed");
  const real = ["/usr/bin/rm", "/bin/rm"].find((p) => fs.existsSync(p));
  fs.writeFileSync(
    path.join(dir, "rm"),
    `#!/bin/sh\ncase "$3" in '${store.dirs.trash}/${commit}.'*) [ -e '${allowed}' ] || exit 75 ;; esac\nexec ${real} "$@"\n`,
    { mode: 0o755 }
  );
  return { bin: dir, allow: () => fs.writeFileSync(allowed, "") };
}

test("a tree whose removal fails ends the eviction, and the next eviction removes it again before another tree", async (t) => {
  const [a, b, c] = ["a", "b", "c"].map(sha);
  // The volume is short of space while tree a is on it, in trees/ or in trash/.
  const store = storeOf(["a", "b", "c"], { freeRatio: (s) => (holds(s, a) ? 0 : 1) });
  const rm = failingRm(store, a);
  const pathBefore = process.env.PATH;
  process.env.PATH = `${rm.bin}:${pathBefore}`;
  t.after(() => {
    process.env.PATH = pathBefore;
  });
  const ready = () =>
    store
      .listReady(ID)
      .map((r) => r.commit)
      .sort();
  const first = await store.evict({});
  assert.deepEqual(
    ready(),
    [b, c],
    "b and c stay: a's space is not free yet, and their removal would not free it"
  );
  assert.deepEqual(first, [{ repositoryId: ID, commit: a, removed: false }]);
  assert.ok(holds(store, a), "a stays in trash/ after its rm failed");
  const kept = [];
  const again = await store.evict({ onTrashKept: (n) => kept.push(n) });
  assert.deepEqual(
    ready(),
    [b, c],
    "a's rm failed again: no ready tree goes while a stays in trash/"
  );
  assert.deepEqual({ again, kept }, { again: [], kept: [1] });
  rm.allow();
  assert.deepEqual(await store.evict({}), [], "a's removal from trash/ frees the space");
  assert.ok(!holds(store, a));
  assert.deepEqual(ready(), [b, c]);
});

test("a checkout moved into trash/ while an eviction retries a failed removal is removed before another tree", async (t) => {
  const [a, b, c] = ["a", "b", "c"].map(sha);
  const gate = tmpdir("cgq-rm.");
  const [allowed, retrying, release] = ["allowed", "retrying", "release"].map((n) =>
    path.join(gate, n)
  );
  const checkout = { path: "" };
  const holdsCheckout = (s) =>
    Boolean(checkout.path) &&
    (fs.existsSync(checkout.path) ||
      fs.readdirSync(s.dirs.trash).some((n) => n.startsWith(`${path.basename(checkout.path)}.`)));
  // The volume is short of space while tree a or the checkout is on it; with both gone, b and c fit.
  const store = storeOf(["a", "b", "c"], {
    freeRatio: (s) => (holds(s, a) || holdsCheckout(s) ? 0 : 1),
  });
  // rm fails on a's trash entry until allowed; then it holds a's removal until release exists.
  const real = ["/usr/bin/rm", "/bin/rm"].find((p) => fs.existsSync(p));
  fs.writeFileSync(
    path.join(gate, "rm"),
    `#!/bin/sh\ncase "$3" in '${store.dirs.trash}/${a}.'*) [ -e '${allowed}' ] || exit 75; : > '${retrying}'; while [ ! -e '${release}' ]; do sleep 0.05; done ;; esac\nexec ${real} "$@"\n`,
    { mode: 0o755 }
  );
  const pathBefore = process.env.PATH;
  process.env.PATH = `${gate}:${pathBefore}`;
  t.after(() => {
    process.env.PATH = pathBefore;
  });
  const ready = () =>
    store
      .listReady(ID)
      .map((r) => r.commit)
      .sort();
  assert.deepEqual(await store.evict({}), [{ repositoryId: ID, commit: a, removed: false }]);
  fs.writeFileSync(allowed, "");
  checkout.path = store.newStaging(ID, sha("d"));
  const evicting = store.evict({});
  await waitFor("the eviction's second removal of a", () => fs.existsSync(retrying));
  // A failed build's checkout goes while a's removal runs: after the pass that removes a listed trash/.
  const discarded = store.discard(checkout.path);
  assert.ok(holdsCheckout(store) && !fs.existsSync(checkout.path), "the checkout is in trash/");
  fs.writeFileSync(release, "");
  const [evicted, removal] = await Promise.all([evicting, discarded]);
  assert.equal(removal, "gone");
  assert.ok(!holds(store, a) && !holdsCheckout(store), "a and the checkout are removed");
  assert.deepEqual(
    { ready: ready(), evicted },
    { ready: [b, c], evicted: [] },
    "with a and the checkout gone the space is free: b and c stay"
  );
});

test("an install removes a tree left at its commit, and its own checkout at a ready commit, without holding the event loop", async (t) => {
  const store = storeOf([], {});
  const c = sha("c");
  // A tree moved into place before a crash, never made ready.
  fillTree(store.treeBase(ID, c), { dirs: 40, files: 1000 });
  const first = await timed(() => install(store, c));
  const again = stage(store, c);
  fillTree(again.staging, { dirs: 40, files: 1000 });
  const second = await timed(() => install(store, c, again));
  const report = `install ${first.toFixed(1)} ms over a left tree, ${second.toFixed(1)} ms at a ready commit`;
  t.diagnostic(report);
  assert.deepEqual(
    { first: first < BOUND_MS, second: second < BOUND_MS },
    { first: true, second: true },
    report
  );
  assert.ok(store.readReady(ID, c));
  assert.ok(fs.existsSync(store.checkoutPath(ID, c, "legion")));
  assert.ok(!fs.existsSync(again.staging));
  await waitFor("the trash to be emptied", () => fs.readdirSync(store.dirs.trash).length === 0);
});

test("a failed build's large checkout goes without holding a DNS lookup 200 ms", async (t) => {
  const q = await quickService({ shared, settings: { maxBuilds: 1 } });
  t.after(() => q.stop());
  const { c1 } = q.up.commits;
  await askStarted(q, c1, c1);
  const { staging, trash } = q.service.store.dirs;
  const [dir] = fs.readdirSync(staging);
  assert.ok(dir?.startsWith(`${ID}-${c1}.`), String(dir));
  fillTree(path.join(staging, dir, "legion", "big"), { dirs: 2, files: 20_000 });
  const mark = q.lines().length;
  end(q, c1);
  const until = Date.now() + 30_000;
  const held = () => fs.readdirSync(staging).length + fs.readdirSync(trash).length > 0;
  const samples = await sampleWhile(() => held() && Date.now() < until, { lookup });
  const report = `lookups ${summary(samples.lookup)}`;
  t.diagnostic(report);
  assert.ok(
    q
      .lines()
      .slice(mark)
      .some((l) => l.event === "build" && l.commit === c1 && l.reason === "job-failed"),
    "c1's build failed"
  );
  assert.deepEqual(
    samples.lookup.filter((s) => s.ms >= BOUND_MS || !s.ok).length,
    0,
    `every lookup within ${BOUND_MS} ms: ${report}`
  );
  assert.ok(samples.lookup.length >= 5, `measured during the removal: ${report}`);
  assert.ok(!held(), "the checkout is gone");
});
