// Withdrawal marks (INFRA-6812 R20, c-r20's hosted arm). The logic is copied from legion infra-6812/f3-lifecycle
// (7c39741b) packages/daemon/docker/codegraph/base/lib/marks.mjs, which the service image does not carry: a generation
// is withdrawn when any bucket's index of its chain lists it in `withdrawn` or marks its entry `withdrawn: true`; the
// union counts, because a person may mark one bucket before the other; a mark once read stays (no later read, of an
// index rewritten or read from a stale copy, takes it back); the newest read time is kept; a failed read keeps the marks
// and is retried after RETRY_MS. One process writes the file, so it needs no lock. The file, on the data root, keeps
//   { "<chain key>": { "buckets": { "<bucket>": { "readAt": <ms>, "withdrawn": [<generation>...], "failedAt": <ms>? } },
//                      "seen": { "<generation>": "<commit>" },
//                      "commits": { "<generation>": "<commit>" } } }
// where seen names the commit of each generation that an index entry of the chain, or a tree an earlier version
// installed, named, so a restart keeps it after the index drops the entry and the tree is removed; and commits names the
// commit of each withdrawn generation that an index entry, an installed tree or a prefetched copy named: the service
// builds those commits itself.
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";

export const READ_EVERY_MS = 30 * 60_000;
export const MAX_AGE_MS = 60 * 60_000;
export const RETRY_MS = 60_000;
export const WITHDRAWAL_FIELDS = ["withdrawn", "entries.withdrawn"];

const COMMIT = /^[0-9a-f]{40}$/;

// The generations an index withdraws, each with the field that withdraws it: "withdrawn" (the index's list) or
// "entries.withdrawn" (its entry's mark).
export function indexWithdrawals(index) {
  const out = new Map();
  for (const g of Array.isArray(index?.withdrawn) ? index.withdrawn : [])
    if (typeof g === "string" && !out.has(g)) out.set(g, "withdrawn");
  for (const entry of Array.isArray(index?.entries) ? index.entries : [])
    if (
      entry?.withdrawn === true &&
      typeof entry.generation === "string" &&
      !out.has(entry.generation)
    )
      out.set(entry.generation, "entries.withdrawn");
  return out;
}

function load(file) {
  try {
    const value = JSON.parse(fs.readFileSync(file, "utf8"));
    return value && typeof value === "object" && !Array.isArray(value) ? value : {};
  } catch {
    return {};
  }
}

export function createMarks({ file, now = Date.now }) {
  const state = load(file);

  function save() {
    fs.mkdirSync(path.dirname(file), { recursive: true });
    const tmp = `${file}.${process.pid}.${crypto.randomBytes(4).toString("hex")}.tmp`;
    fs.writeFileSync(tmp, JSON.stringify(state));
    fs.renameSync(tmp, file);
  }

  const chain = (key) => {
    state[key] ??= {};
    state[key].buckets ??= {};
    state[key].seen ??= {};
    state[key].commits ??= {};
    return state[key];
  };

  function withdrawn(key) {
    const out = new Set();
    for (const read of Object.values(state[key]?.buckets ?? {}))
      for (const g of read.withdrawn ?? []) out.add(g);
    return out;
  }

  // Records one read of bucket's index of the chain: index is the parsed index, null when there is none, undefined when
  // the read failed. Returns the withdrawals this bucket's reads had not shown before, as { generation, field }.
  function record(key, bucket, index) {
    const c = chain(key);
    const held = c.buckets[bucket];
    if (index === undefined) {
      if (held) held.failedAt = now();
      else c.buckets[bucket] = { failedAt: now(), withdrawn: [] };
      save();
      return [];
    }
    const found = indexWithdrawals(index);
    const before = new Set(held?.withdrawn ?? []);
    const news = [...found]
      .filter(([g]) => !before.has(g))
      .map(([generation, field]) => ({ generation, field }));
    c.buckets[bucket] = {
      readAt: Math.max(now(), held?.readAt ?? 0),
      withdrawn: [...new Set([...before, ...found.keys()])].sort(),
    };
    for (const entry of Array.isArray(index?.entries) ? index.entries : [])
      if (typeof entry?.generation === "string" && COMMIT.test(entry?.commit ?? ""))
        c.seen[entry.generation] = entry.commit;
    for (const g of withdrawn(key)) if (Object.hasOwn(c.seen, g)) c.commits[g] = c.seen[g];
    save();
    return news;
  }

  // A commit that a withdrawn generation named (an installed tree's, or a prefetched copy's): the service builds it
  // itself. Anything but a 40-hex commit ID is ignored.
  function noteCommit(key, generation, commit) {
    if (typeof generation !== "string" || !COMMIT.test(commit ?? "")) return;
    chain(key).commits[generation] = commit;
    save();
  }

  // A commit that a generation of the chain named outside an index (a tree an earlier version installed, which this
  // version removes): kept as if an index entry had named it, so a withdrawal read now or later makes the commit one the
  // service builds itself. Anything but a 40-hex commit ID is ignored.
  function noteSeen(key, generation, commit) {
    if (typeof generation !== "string" || !COMMIT.test(commit ?? "")) return;
    const c = chain(key);
    c.seen[generation] = commit;
    if (withdrawn(key).has(generation)) c.commits[generation] = commit;
    save();
  }

  // Whether the chain's marks are older than maxAgeMs in any bucket (or were never read), and no read of that bucket
  // failed in the last RETRY_MS.
  function stale(key, buckets, maxAgeMs = MAX_AGE_MS) {
    const t = now();
    const held = state[key]?.buckets ?? {};
    return buckets.some((bucket) => {
      const read = held[bucket];
      if (read?.readAt !== undefined && t - read.readAt <= maxAgeMs) return false;
      return !(read?.failedAt !== undefined && t - read.failedAt < RETRY_MS);
    });
  }

  const readAt = (key) =>
    Object.fromEntries(
      Object.entries(state[key]?.buckets ?? {})
        .filter(([, r]) => r.readAt !== undefined)
        .map(([b, r]) => [b, r.readAt])
    );

  return {
    record,
    noteCommit,
    noteSeen,
    stale,
    readAt,
    withdrawn,
    isWithdrawn: (key, generation) => withdrawn(key).has(generation),
    commits: (key) => new Set(Object.values(state[key]?.commits ?? {})),
  };
}
