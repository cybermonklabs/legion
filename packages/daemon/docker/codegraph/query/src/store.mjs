// The store on the data root (one PersistentVolume at /data):
//   mirrors/<repo ID>.git          commits only (--filter=tree:0), for ancestry
//   objects/<repo ID>.git          shallow object store: every fetched commit's tree at depth 1
//   trees/<repo ID>/<commit>/<name>/  a detached checkout of the commit with .codegraph/codegraph.db (sealed, 0444)
//   trees/<repo ID>/<commit>/ready.json  written last, by rename: the tree is ready only once it exists
//   trees/<repo ID>/heads.json      commits seen as the default branch's head: first and last sight (R35's bound, eviction)
//   trees/<repo ID>/builds.json     the repository's full builds (build Jobs) with their durations (R35's bound)
//   staging/, bases/, tmp/, trash/  work in progress, bucket downloads, private homes, trees being removed
//   running-builds.json            the build Jobs that run, with each one's staged checkout: a restart takes them back
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { freshIndexDir } from "./index-dir.mjs";
import { createEmptier } from "./trash.mjs";

const COMMIT = /^[0-9a-f]{40}$/;
export const LOCAL_ONLY_GITIGNORE = "*\n"; // what `codegraph init --local-only` writes into .codegraph/.gitignore
// A tree made ready or used this recently is never evicted: a commit built for a waiting caller must live long enough
// to answer it, else a full volume would rebuild the same commit forever.
export const EVICT_GRACE_MS = 30 * 60_000;
// The format of the ready records this version writes. A tree whose record has another format was installed by an
// earlier version, without this version's checks before an install (a fresh .codegraph directory, the full receipt of a
// prefetched base, the commit's own tree in Git): it is not ready, and cleanWork removes it at the next start.
export const READY_FORMAT = 2;

export function sha256File(file) {
  const fd = fs.openSync(file, "r");
  const hash = crypto.createHash("sha256");
  const buffer = Buffer.allocUnsafe(8 << 20);
  let size = 0;
  try {
    for (;;) {
      const n = fs.readSync(fd, buffer, 0, buffer.length, null);
      if (n === 0) break;
      hash.update(buffer.subarray(0, n));
      size += n;
    }
  } finally {
    fs.closeSync(fd);
  }
  return { sha256: hash.digest("hex"), size };
}

function writeJsonAtomic(file, value, mode = 0o644) {
  const tmp = `${file}.${process.pid}.${crypto.randomBytes(4).toString("hex")}.tmp`;
  const fd = fs.openSync(tmp, "w", mode);
  try {
    fs.writeSync(fd, `${JSON.stringify(value)}\n`);
    fs.fsyncSync(fd);
  } finally {
    fs.closeSync(fd);
  }
  fs.renameSync(tmp, file);
}

function readJson(file) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return null;
  }
}

function statfsRatio(dir) {
  const s = fs.statfsSync(dir);
  return s.blocks > 0 ? s.bavail / s.blocks : 1;
}

export function createStore({ dataRoot, now = Date.now, freeRatio, minFreeRatio = 0.2 }) {
  const dirs = {
    mirrors: path.join(dataRoot, "mirrors"),
    objects: path.join(dataRoot, "objects"),
    trees: path.join(dataRoot, "trees"),
    staging: path.join(dataRoot, "staging"),
    bases: path.join(dataRoot, "bases"),
    tmp: path.join(dataRoot, "tmp"),
    trash: path.join(dataRoot, "trash"),
    builds: path.join(dataRoot, "builds"),
  };
  for (const dir of Object.values(dirs)) fs.mkdirSync(dir, { recursive: true, mode: 0o755 });
  const emptyTrash = createEmptier(dirs.trash);
  const lastUsed = new Map();
  const ratio = freeRatio ?? (() => statfsRatio(dataRoot));

  const treeBase = (id, commit) => path.join(dirs.trees, String(id), commit);
  const readyFile = (id, commit) => path.join(treeBase(id, commit), "ready.json");
  const headsFile = (id) => path.join(dirs.trees, String(id), "heads.json");

  function readReady(id, commit) {
    if (!COMMIT.test(commit)) return null;
    const ready = readJson(readyFile(id, commit));
    return ready && ready.commit === commit && ready.format === READY_FORMAT ? ready : null;
  }

  function listReady(id) {
    let names = [];
    try {
      names = fs.readdirSync(path.join(dirs.trees, String(id)));
    } catch {
      return [];
    }
    return names
      .filter((n) => COMMIT.test(n))
      .map((commit) => ({ commit, ready: readReady(id, commit) }))
      .filter((r) => r.ready);
  }

  // dir's place in trash/: its own name and 8 hex characters, so two entries of one name never meet there.
  const trashPath = (dir) =>
    path.join(dirs.trash, `${path.basename(dir)}.${crypto.randomBytes(4).toString("hex")}`);

  // Every removal of a whole tree: dir is renamed into trash/ at once, and the emptier removes it by an rm child process
  // (trash.mjs). Neither rmSync, which holds the whole process (about 2 s for one legion checkout, 64,773 files), nor
  // fs.rm, which fills libuv's thread pool that every DNS lookup also uses (F12). Resolves "gone" once the emptier's
  // pass that follows the rename has removed dir, so its space is free then; "kept" when rm failed on it: it stays in
  // trash/ for the next pass, and its space is not free; "left" at once when dir could not be renamed (it is gone, or
  // the rename failed): dir then stays where it is. Never rejects.
  function discard(dir) {
    const to = trashPath(dir);
    try {
      fs.renameSync(dir, to);
    } catch {
      return Promise.resolve("left");
    }
    return emptyTrash().then(() => (fs.existsSync(to) ? "kept" : "gone"));
  }

  const trashNames = () => {
    try {
      return fs.readdirSync(dirs.trash);
    } catch {
      return [];
    }
  };

  function newStaging(id, commit) {
    return fs.mkdtempSync(path.join(dirs.staging, `${id}-${commit}.`));
  }

  // Moves the sealed database into the staged checkout, the staged tree into place, then writes ready.json.
  function install({
    repositoryId: id,
    commit,
    name,
    staging,
    dbFile,
    source,
    database,
    info = {},
  }) {
    if (!COMMIT.test(commit)) throw new Error("install needs a 40-hex commit");
    const existing = readReady(id, commit);
    if (existing) {
      void discard(staging);
      return existing;
    }
    // A new directory in place of whatever the commit tracks at .codegraph, so no write leaves the staged checkout.
    const index = freshIndexDir(path.join(staging, name));
    fs.writeFileSync(path.join(index, ".gitignore"), LOCAL_ONLY_GITIGNORE);
    const db = path.join(index, "codegraph.db");
    fs.renameSync(dbFile, db);
    fs.chmodSync(db, 0o444);
    const digest = database ?? sha256File(db);
    const base = treeBase(id, commit);
    fs.mkdirSync(path.dirname(base), { recursive: true });
    // A tree moved into place before a crash, never made ready, goes; one that could not be moved fails the rename below.
    void discard(base);
    fs.renameSync(staging, base);
    const ready = {
      repositoryId: id,
      commit,
      name,
      source,
      database: { sha256: digest.sha256, size: digest.size },
      readyAt: new Date(now()).toISOString(),
      installId: crypto.randomUUID(), // this install's identity: another install at the same commit has its own
      ...info,
      format: READY_FORMAT,
    };
    writeJsonAtomic(readyFile(id, commit), ready);
    lastUsed.set(`${id}/${commit}`, now());
    return ready;
  }

  function markUsed(id, commit) {
    const t = now();
    lastUsed.set(`${id}/${commit}`, t);
    const file = path.join(treeBase(id, commit), "used");
    try {
      fs.closeSync(fs.openSync(file, "a"));
      fs.utimesSync(file, t / 1000, t / 1000);
    } catch {}
  }

  function usedAt(id, commit, ready) {
    const known = lastUsed.get(`${id}/${commit}`);
    if (known !== undefined) return known;
    try {
      return fs.statSync(path.join(treeBase(id, commit), "used")).mtimeMs;
    } catch {
      return Date.parse(ready.readyAt) || 0;
    }
  }

  // Sightings of the default branch's head, oldest last sight first: { commit, firstSeenAt, seenAt } (ms). The file is
  // rewritten when the head changes and at most once a minute while it stays; the memory holds each request's sight.
  const headCache = new Map();
  const headWritten = new Map();
  function heads(id) {
    if (!headCache.has(id))
      headCache.set(
        id,
        (readJson(headsFile(id)) ?? []).map((h) => ({
          ...h,
          firstSeenAt: h.firstSeenAt ?? h.seenAt,
        }))
      );
    return headCache.get(id);
  }

  // Records that a ref read saw commit as the default branch's head now; true when it was not the last head seen.
  function noteDefaultHead(id, commit) {
    const t = now();
    const list = heads(id);
    const changed = list.at(-1)?.commit !== commit;
    const held = list.find((h) => h.commit === commit);
    const next = [
      ...list.filter((h) => h.commit !== commit),
      { commit, firstSeenAt: held?.firstSeenAt ?? t, seenAt: t },
    ].slice(-100);
    headCache.set(id, next);
    if (changed || t - (headWritten.get(id) ?? 0) >= 60_000) {
      fs.mkdirSync(path.dirname(headsFile(id)), { recursive: true });
      writeJsonAtomic(headsFile(id), next);
      headWritten.set(id, t);
    }
    return changed;
  }

  // The newest ready commit that was seen as the default branch's head, or null.
  function protectedCommit(id, readyCommits) {
    const ready = new Set(readyCommits);
    const seen = heads(id).filter((h) => ready.has(h.commit));
    return seen.length ? seen.at(-1).commit : null;
  }

  // The repository's full builds, oldest first: { commit, ms, at } (at: when the build ended, ms). builds.json keeps the
  // last 100, for display.
  const buildsFile = (id) => path.join(dirs.trees, String(id), "builds.json");
  function fullBuilds(id) {
    return readJson(buildsFile(id)) ?? [];
  }

  // The longest full build ever recorded for the repository, { commit, ms, at }, or null (R35's full build time). It is
  // kept in trees/<id>/longest-build.json, apart from builds.json, so it outlives that list's last 100 and a restart. A
  // data root from before that file takes the longest of builds.json.
  const longestFile = (id) => path.join(dirs.trees, String(id), "longest-build.json");
  function longestBuild(id) {
    const kept = readJson(longestFile(id));
    if (Number.isFinite(kept?.ms)) return kept;
    let longest = null;
    for (const b of fullBuilds(id))
      if (Number.isFinite(b?.ms) && !(longest && longest.ms >= b.ms)) longest = b;
    return longest;
  }

  function noteBuild(id, { commit, ms }) {
    const build = { commit, ms, at: now() };
    const longest = longestBuild(id); // read before builds.json drops its oldest build
    const next = Number.isFinite(ms) && !(longest && longest.ms >= ms) ? build : longest;
    fs.mkdirSync(path.dirname(buildsFile(id)), { recursive: true });
    // Written first: a crash before builds.json is written loses no longest build.
    if (next && JSON.stringify(next) !== JSON.stringify(readJson(longestFile(id))))
      writeJsonAtomic(longestFile(id), next);
    writeJsonAtomic(buildsFile(id), [...fullBuilds(id), build].slice(-100));
  }

  // A tree that must stop answering now (its base's generation was withdrawn): ready.json goes first, so no reader
  // takes the tree from here on; the tree itself goes by discard.
  // It goes only while its ready record is still the one the caller selected (expected: that record's installId), so a
  // tree installed at the same commit since is kept. Returns whether the tree was withdrawn.
  function withdraw(id, commit, expected) {
    if (!COMMIT.test(commit)) return false;
    const ready = readReady(id, commit);
    if (!ready || ready.installId !== expected) return false;
    fs.rmSync(readyFile(id, commit), { force: true });
    lastUsed.delete(`${id}/${commit}`);
    void discard(treeBase(id, commit));
    return true;
  }

  function repositoryIds() {
    try {
      return fs
        .readdirSync(dirs.trees)
        .filter((n) => /^[0-9]+$/.test(n))
        .map(Number);
    } catch {
      return [];
    }
  }

  // Removes least recently used trees while less than minFreeRatio of the volume is free, never one made ready or used
  // within EVICT_GRACE_MS, one a query reads (inUse.has("<id>/<commit>")), or the repository's newest ready default
  // head. Each tree goes by discard, and the next is picked only once that removal has freed its space. A query, a use
  // or a head sight may come while a removal runs, so each rule is read again just before each tree goes. One eviction
  // runs at a time: a call while one runs resolves [] at once, so two never remove trees for the same missing space.
  // A tree whose rm failed answers no more but still holds its space ({ removed: false }): the eviction ends there, and
  // the next one removes what trash/ holds first, and no ready tree while any of it stays (onTrashKept(count)). What
  // another removal (a failed build's checkout) moves into trash/ during the eviction is removed before the next tree
  // is picked too: its space may be what is missing.
  let evicting = false;
  // Waits until trash/ holds nothing the emptier can still remove: a pass for what it lists, then another for what came
  // in during that pass, which the pass did not list. Returns how many entries a pass listed and left (rm failed). Call
  // it only when trash/ holds entries, so an eviction with nothing there moves its first tree at once.
  async function settleTrash() {
    for (let waiting = trashNames(); waiting.length > 0; waiting = trashNames()) {
      await emptyTrash();
      const kept = waiting.filter((n) => fs.existsSync(path.join(dirs.trash, n))).length;
      if (kept > 0) return kept;
    }
    return 0;
  }
  async function evict({ inUse = new Set(), onEvict = () => {}, onTrashKept = () => {} } = {}) {
    const evicted = [];
    // The leftovers cleanWork is removing free space as they go: evicting now would remove trees that are not in the way.
    if (evicting || clearing > 0 || ratio() >= minFreeRatio) return evicted;
    evicting = true;
    try {
      const kept = trashNames().length > 0 ? await settleTrash() : 0;
      if (kept > 0) {
        onTrashKept(kept);
        return evicted;
      }
      if (ratio() >= minFreeRatio) return evicted;
      const candidates = [];
      const graceEnds = now() - EVICT_GRACE_MS;
      for (const id of repositoryIds()) {
        const ready = listReady(id);
        const keep = protectedCommit(
          id,
          ready.map((r) => r.commit)
        );
        for (const r of ready) {
          if (r.commit === keep || inUse.has(`${id}/${r.commit}`)) continue;
          const used = usedAt(id, r.commit, r.ready);
          if (used > graceEnds) continue;
          candidates.push({ repositoryId: id, commit: r.commit, usedAt: used });
        }
      }
      candidates.sort((a, b) => a.usedAt - b.usedAt);
      for (const c of candidates) {
        const keptNow = trashNames().length > 0 ? await settleTrash() : 0;
        if (keptNow > 0) {
          onTrashKept(keptNow);
          break;
        }
        if (ratio() >= minFreeRatio) break;
        const { repositoryId: id, commit } = c;
        const ready = readReady(id, commit);
        if (!ready || inUse.has(`${id}/${commit}`)) continue;
        if (usedAt(id, commit, ready) > graceEnds) continue;
        const readyNow = listReady(id).map((r) => r.commit);
        if (protectedCommit(id, readyNow) === commit) continue;
        const removal = await discard(treeBase(id, commit));
        if (removal === "left") continue;
        lastUsed.delete(`${id}/${commit}`);
        if (removal === "kept") {
          // Removing another tree for the space this one still holds would remove one too many.
          evicted.push({ repositoryId: id, commit, removed: false });
          onEvict({ ...c, removed: false });
          break;
        }
        evicted.push({ repositoryId: id, commit });
        onEvict(c);
      }
    } finally {
      evicting = false;
    }
    return evicted;
  }

  // Leftovers of a process that ended: staging trees, tmp and trash are this service's own, removed whole, and so is a
  // tree with no ready record of this version's format (moved into place before a crash, or installed by an earlier
  // version). Each is renamed into trash at once (one staging checkout of legion is 64,773 files, about 2 s of rmSync)
  // and removed in the background; resolves { entries, ms } when all are gone. Eviction waits until then. Before such a
  // tree goes, onLegacy({ id, commit, ready }) gets its record when the record names a bucket base's generation: an
  // earlier version kept the link between that generation and the commit nowhere else. keep: names in staging/ that
  // stay, the checkouts of build Jobs the start may take back (running-builds.json).
  let clearing = 0;
  function cleanWork({ onLegacy = () => {}, keep = new Set() } = {}) {
    const started = Date.now();
    const toTrash = (from) => fs.renameSync(from, trashPath(from));
    for (const dir of [dirs.staging, dirs.tmp])
      for (const name of fs.readdirSync(dir))
        if (!(dir === dirs.staging && keep.has(name))) toTrash(path.join(dir, name));
    for (const id of repositoryIds())
      for (const name of fs.readdirSync(path.join(dirs.trees, String(id)))) {
        if (!COMMIT.test(name) || readReady(id, name)) continue;
        const ready = readJson(readyFile(id, name));
        if (ready?.commit === name && typeof ready.base?.generation === "string")
          onLegacy({ id, commit: name, ready });
        toTrash(treeBase(id, name));
      }
    const names = fs.readdirSync(dirs.trash);
    clearing += 1;
    return emptyTrash().then(() => {
      clearing -= 1;
      return { entries: names.length, ms: Date.now() - started };
    });
  }

  // The records of the build Jobs that run (server.mjs writes them as each Job is created and as builds end), for the
  // next process. Each holds the build token's SHA-256, never the token, and the file is the service's alone (0600).
  const runningFile = path.join(dataRoot, "running-builds.json");
  const readRunning = () => {
    const builds = readJson(runningFile)?.builds;
    return Array.isArray(builds) ? builds : [];
  };
  const writeRunning = (builds) => writeJsonAtomic(runningFile, { builds }, 0o600);

  return {
    dirs,
    dataRoot,
    treeBase,
    checkoutPath: (id, commit, name) => path.join(treeBase(id, commit), name),
    mirrorPath: (id) => path.join(dirs.mirrors, `${id}.git`),
    objectsPath: (id) => path.join(dirs.objects, `${id}.git`),
    readReady,
    listReady,
    newStaging,
    discard,
    install,
    markUsed,
    noteDefaultHead,
    defaultHeads: (id) => heads(id).map((h) => ({ ...h })),
    protectedCommit,
    fullBuilds,
    longestBuild,
    noteBuild,
    withdraw,
    evict,
    cleanWork,
    readRunning,
    writeRunning,
  };
}
