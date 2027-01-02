// The checks, with the engine's own scanDirectory and hashContent. Both return counts, never paths: the repository may
// be private, and its paths must not reach stdout or a log.
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { cowChildEnv, openDatabase } from "./cow.mjs";
import { codegraphCli } from "./engine.mjs";

function gitZ(root, args) {
  const [command, ...rest] = args;
  return execFileSync("git", ["-C", root, command, "-z", ...rest], {
    encoding: "utf8",
    maxBuffer: 1 << 30,
    stdio: ["ignore", "pipe", "pipe"],
  })
    .split("\0")
    .filter(Boolean);
}

// D: the paths where the working tree differs from commit (modified, added, deleted; no rename pairing), and every
// untracked path Git does not ignore.
export function differences(root, commit) {
  return new Set([
    ...gitZ(root, ["diff", "--no-renames", "--name-only", commit, "--"]),
    ...gitZ(root, ["ls-files", "-o", "--exclude-standard"]),
  ]);
}

// The engine's hash of the file at relative, as sync computes it: null for a file it stores no row for, undefined for
// one it cannot read.
function fileHash(engine, root, relative) {
  try {
    const { content } = engine.readForHash(path.join(root, relative), relative);
    return content === null ? null : engine.hashContent(content);
  } catch {
    return undefined;
  }
}

// The tracked paths whose working-tree content Git does not compare, so a change to them is in no D: `git ls-files -v`
// tags an assume-unchanged entry with a lowercase letter and a skip-worktree entry with S.
export function hiddenChanges(root) {
  const hidden = new Set();
  for (const entry of gitZ(root, ["ls-files", "-v"])) {
    const tag = entry[0];
    if ((tag >= "a" && tag <= "z") || tag === "S") hidden.add(entry.slice(2));
  }
  return hidden;
}

// The statement that makes stock sync hash a row's file. Stock sync skips a file when its size and floor(mtime) both
// equal the row's (extraction/index.js:2365), so modified_at 0 alone does not do it for a same-size file whose mtime is
// the epoch. No file has size -1, so the row's size never matches.
const INVALIDATE = "UPDATE files SET modified_at = 0, size = -1 WHERE path = ?";

// The alignment before sync. A row whose path is in D, or hidden from D (hiddenChanges), or forced (a file the content
// check named), is invalidated (INVALIDATE), so stock sync must hash its file: the base's size and mtime may equal the
// checkout's for a changed file. Every other row gets the checkout file's current size and mtime, from a stat and no
// hash, so stock sync skips it. This trusts Git (a path outside D and not hidden from it has the base commit's content)
// and the digest checks (the database is the one the builder published for that commit).
export function alignStats({
  db,
  root,
  differences: d,
  hidden = hiddenChanges(root),
  forced = new Set(),
}) {
  const handle = openDatabase(db);
  try {
    const paths = handle
      .prepare("SELECT path FROM files")
      .all()
      .map((r) => r.path);
    const update = handle.prepare("UPDATE files SET modified_at = ?, size = ? WHERE path = ?");
    const invalidate = handle.prepare(INVALIDATE);
    let aligned = 0;
    let absent = 0;
    let invalidated = 0;
    handle.exec("BEGIN");
    for (const file of paths) {
      if (d.has(file) || hidden.has(file) || forced.has(file)) {
        invalidate.run(file);
        invalidated++;
        continue;
      }
      let stats;
      try {
        stats = fs.statSync(path.join(root, file));
      } catch {
        absent++;
        continue;
      }
      update.run(stats.mtimeMs, stats.size, file);
      aligned++;
    }
    handle.exec("COMMIT");
    return {
      rows: paths.length,
      differences: d.size,
      hidden: hidden.size,
      aligned,
      absent,
      invalidated,
    };
  } finally {
    handle.close();
  }
}

// The number of problems SQLite reports for the files table and its indexes (at most 100): PRAGMA integrity_check with
// the table's name checks each page of the table and of its indexes, and that every row has its entry in every index
// and no index has more entries than rows. Every row can be right while an index page is stale (a lost write to it);
// then a lookup through that index, as stock sync's lookup by path and its REPLACE make, misses a row or reads another
// one. quick_check does not compare index entries with rows, so it misses that. A stale index page names no file, and
// no re-index of a file mends it, so the failure outlasts prepare's re-index and prepare falls back to a full copy. The
// messages hold rowids and index names; only their count leaves.
function integrityErrors(handle) {
  const problems = handle
    .prepare("PRAGMA integrity_check(files)")
    .all()
    .map((r) => r.integrity_check);
  return problems.length === 1 && problems[0] === "ok" ? 0 : problems.length;
}

// The content check's counts, and the set of paths it names (a hash mismatch, a missing row, an extra row, a duplicate
// row), which no caller prints. It reads the table itself (NOT INDEXED), not the path index: stock sync re-indexes a
// file by deleting its row and inserting a new one, so a lost write to the old row's page leaves that row in the table
// beside the new one, where a lookup by path never reaches it. The indexes get SQLite's own check (integrityErrors).
function contentFindings({ db, root, engine }) {
  const scanned = engine.scanDirectory(root);
  const scannedSet = new Set(scanned);
  const handle = openDatabase(db, { readOnly: true });
  const rows = new Map();
  let total = 0;
  let integrity;
  try {
    for (const r of handle.prepare("SELECT path, content_hash FROM files NOT INDEXED").all()) {
      total++;
      const hashes = rows.get(r.path);
      if (hashes) hashes.push(r.content_hash);
      else rows.set(r.path, [r.content_hash]);
    }
    integrity = integrityErrors(handle);
  } finally {
    handle.close();
  }
  const named = new Set();
  let hashMismatches = 0;
  let missingRows = 0;
  let extraRows = 0;
  let duplicateRows = 0;
  let unreadable = 0;
  for (const [file, hashes] of rows)
    if (hashes.length > 1) {
      duplicateRows += hashes.length - 1;
      named.add(file);
    }
  for (const file of scanned) {
    const hash = fileHash(engine, root, file);
    const hashes = rows.get(file);
    if (hash === undefined) unreadable++;
    else if (hash === null) {
      if (hashes !== undefined) {
        extraRows++;
        named.add(file);
      }
    } else if (hashes === undefined) {
      missingRows++;
      named.add(file);
    } else if (hashes.some((h) => h !== hash)) {
      hashMismatches++;
      named.add(file);
    }
  }
  for (const file of rows.keys())
    if (!scannedSet.has(file)) {
      extraRows++;
      named.add(file);
    }
  const ok =
    hashMismatches === 0 &&
    missingRows === 0 &&
    extraRows === 0 &&
    duplicateRows === 0 &&
    unreadable === 0 &&
    integrity === 0;
  return {
    named,
    result: {
      ok,
      scanned: scanned.length,
      rows: total,
      hashMismatches,
      missingRows,
      extraRows,
      duplicateRows,
      unreadable,
      integrityErrors: integrity,
    },
  };
}

// The content check (R8), after sync: every scanned file has a row whose content_hash is the file's hash, no row names a
// file that is not scanned, and SQLite finds the files table and its indexes sound (integrityErrors). named, when given,
// receives the paths the check names, for prepare's re-index of a shared-page index and never for output.
export function contentCheck({ db, root, engine, named = null }) {
  const findings = contentFindings({ db, root, engine });
  if (named) for (const file of findings.named) named.add(file);
  return findings.result;
}

// Invalidates the rows of files (INVALIDATE), so the next stock sync hashes each file again and re-indexes the ones
// whose row is stale. A file without a row needs nothing: sync adds it. Returns the number of rows changed.
export function forceReindex(db, files) {
  const handle = openDatabase(db);
  try {
    const invalidate = handle.prepare(INVALIDATE);
    let changed = 0;
    handle.exec("BEGIN");
    for (const file of files) changed += Number(invalidate.run(file).changes);
    handle.exec("COMMIT");
    return changed;
  } finally {
    handle.close();
  }
}

// The check the acceptance runs: the content check; when it fails, the rows of the files it names are invalidated
// (INVALIDATE) and stock sync runs in the index directory (CodeGraph's launcher, CODEGRAPH_DIR set to the directory's
// name), so sync hashes each of those files and parses it again when it differs; then the content check runs again. The
// result is the second check's counts with reindexed (the number of files named), syncExit and first (the first check's
// counts).
export function checkIndex({ db, root, engine, env = process.env }) {
  const first = contentFindings({ db, root, engine });
  if (first.result.ok) return { ...first.result, reindexed: 0 };
  const handle = openDatabase(db);
  try {
    const invalidate = handle.prepare(INVALIDATE);
    handle.exec("BEGIN");
    for (const file of first.named) invalidate.run(file);
    handle.exec("COMMIT");
  } finally {
    handle.close();
  }
  const sync = spawnSync(codegraphCli(env), ["sync", root], {
    cwd: root,
    env: cowChildEnv({ ...env, CODEGRAPH_DIR: path.basename(path.dirname(db)) }),
    stdio: "ignore",
  });
  return {
    ...contentFindings({ db, root, engine }).result,
    reindexed: first.named.size,
    syncExit: sync.status,
    first: first.result,
  };
}

// CodeGraph's tables, which every index of 1.6.4 holds.
const SCHEMA_TABLES = ["files", "schema_versions", "project_metadata"];

// Whether dbPath is an index: the file exists and holds CodeGraph's schema, read through the shared-page layer where it
// is installed (a pointer is an index when its container is). A database without the schema (an interrupted init
// leaves one) is no index, so prepare replaces it and never hands it to stock init.
export function indexReady(dbPath) {
  try {
    if (!fs.statSync(dbPath).isFile()) return false;
    const handle = openDatabase(dbPath, { readOnly: true });
    try {
      const names = new Set(
        handle
          .prepare("SELECT name FROM sqlite_master WHERE type = 'table'")
          .all()
          .map((r) => r.name)
      );
      return SCHEMA_TABLES.every((name) => names.has(name));
    } finally {
      handle.close();
    }
  } catch {
    return false;
  }
}

// The earlier name of indexReady, for its callers.
export const dbExists = indexReady;
