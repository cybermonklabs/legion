// Sealing a CodeGraph database after a full build: checkpoint the WAL into the file, switch to rollback-journal mode
// (readers then create no -wal or -shm beside a read-only file) and require quick_check = ok. Returns { sha256, size }.
import fs from "node:fs";
import { DatabaseSync } from "node:sqlite";
import { sha256File } from "./store.mjs";

export function seal(dbPath) {
  const db = new DatabaseSync(dbPath);
  try {
    const checkpoint = db.prepare("PRAGMA wal_checkpoint(TRUNCATE)").get();
    if (checkpoint && checkpoint.busy !== 0) throw new Error("the WAL checkpoint was busy");
    const mode = db.prepare("PRAGMA journal_mode=DELETE").get().journal_mode;
    if (mode !== "delete") throw new Error(`journal_mode is ${mode}, not delete`);
    const check = db.prepare("PRAGMA quick_check").all();
    if (check.length !== 1 || check[0].quick_check !== "ok")
      throw new Error("quick_check did not return ok");
  } finally {
    db.close();
  }
  for (const suffix of ["-wal", "-shm", "-journal"]) {
    const side = `${dbPath}${suffix}`;
    if (!fs.existsSync(side)) continue;
    if (suffix !== "-shm" && fs.statSync(side).size > 0)
      throw new Error(`${suffix} is left beside the sealed database`);
    fs.rmSync(side);
  }
  return sha256File(dbPath);
}
