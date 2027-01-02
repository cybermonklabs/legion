"use strict";
const { createHash } = require("node:crypto");
const { closeSync, fstatSync, openSync, readFileSync, readSync } = require("node:fs");
const { DatabaseSync } = require("node:sqlite");

const TIME_COLUMNS = {
  nodes: ["updated_at"],
  files: ["indexed_at"],
  project_metadata: ["updated_at"],
  schema_versions: ["applied_at"],
};
const MASK = (1n << 256n) - 1n;

function quote(name) {
  return `"${name.replaceAll('"', '""')}"`;
}

function encode(value) {
  if (value === null) return "n";
  if (typeof value === "bigint") return `i${value}`;
  if (typeof value === "number")
    return Number.isInteger(value) ? `i${value}` : `r${value.toString()}`;
  if (typeof value === "string") return `t${Buffer.byteLength(value)}:${value}`;
  if (value instanceof Uint8Array) return `b${value.length}:${Buffer.from(value).toString("hex")}`;
  throw new Error(`unexpected value type ${typeof value}`);
}

function dumpTable(db, name, sql, keepTime) {
  const info = db.prepare(`PRAGMA table_info(${quote(name)})`).all();
  const dropped = keepTime ? [] : TIME_COLUMNS[name] || [];
  const kept = info.map((column) => column.name).filter((column) => !dropped.includes(column));
  const withoutRowid = /WITHOUT\s+ROWID/i.test(sql || "");
  const keys = info
    .filter((column) => column.pk > 0)
    .sort((a, b) => a.pk - b.pk)
    .map((column) => quote(column.name));
  const order = withoutRowid ? keys.join(", ") : "rowid";
  const rowid = withoutRowid ? "" : 'rowid AS "__rowid", ';
  const statement = db.prepare(
    `SELECT ${rowid}${kept.map(quote).join(", ")} FROM ${quote(name)} ORDER BY ${order}`
  );
  statement.setReadBigInts(true);
  const ordered = createHash("sha256");
  let content = 0n;
  let rows = 0;
  for (const row of statement.iterate()) {
    const values = Object.values(row).map(encode);
    ordered.update(`${values.join("\x1f")}\x1e`);
    const fields = withoutRowid ? values : values.slice(1);
    content =
      (content + BigInt(`0x${createHash("sha256").update(fields.join("\x1f")).digest("hex")}`)) &
      MASK;
    rows += 1;
  }
  return {
    rows,
    ordered: ordered.digest("hex"),
    content: content.toString(16).padStart(64, "0"),
    dropped,
  };
}

function dump(path, keepTime) {
  const db = new DatabaseSync(path, { readOnly: true });
  try {
    const integrity = db
      .prepare("PRAGMA integrity_check")
      .all()
      .map((row) => Object.values(row)[0]);
    const tables = {};
    for (const { name, sql } of db
      .prepare("SELECT name, sql FROM sqlite_schema WHERE type = 'table' ORDER BY name")
      .all()) {
      if (/^CREATE VIRTUAL TABLE/i.test(sql || "")) continue;
      tables[name] = dumpTable(db, name, sql, keepTime);
    }
    return { integrity, tables };
  } finally {
    db.close();
  }
}

function names(path, changedFile, kinds) {
  const changed = JSON.parse(readFileSync(changedFile, "utf8"));
  const db = new DatabaseSync(path, { readOnly: true });
  try {
    const inFile = db.prepare("SELECT DISTINCT name FROM nodes WHERE file_path = ?");
    const found = new Set();
    for (const file of changed) for (const { name } of inFile.all(file)) found.add(name);
    const marks = kinds
      .split(",")
      .map(() => "?")
      .join(", ");
    const other = db
      .prepare(`SELECT DISTINCT name FROM nodes WHERE kind IN (${marks})`)
      .all(...kinds.split(","));
    return { changed: [...found], other: other.map((row) => row.name) };
  } finally {
    db.close();
  }
}

function counts(path) {
  const db = new DatabaseSync(path, { readOnly: true });
  try {
    const one = (sql) => Number(Object.values(db.prepare(sql).get())[0]);
    return {
      files: one("SELECT count(*) FROM files"),
      nodes: one("SELECT count(*) FROM nodes"),
      edges: one("SELECT count(*) FROM edges"),
      page_size: one("PRAGMA page_size"),
      page_count: one("PRAGMA page_count"),
      journal_mode: Object.values(db.prepare("PRAGMA journal_mode").get())[0],
    };
  } finally {
    db.close();
  }
}

function target(basePath, dbPath, namesFile) {
  const names = JSON.parse(readFileSync(namesFile, "utf8"))
    .map((name, index) => [index, Buffer.from(name, "utf8")])
    .filter(([, bytes]) => bytes.length >= 4);
  const db = new DatabaseSync(dbPath, { readOnly: true });
  let pageSize;
  let pages;
  try {
    pageSize = Number(Object.values(db.prepare("PRAGMA page_size").get())[0]);
    pages = db
      .prepare(
        "SELECT pageno FROM dbstat WHERE name = 'nodes' AND pagetype = 'leaf' ORDER BY pageno"
      )
      .all()
      .map((row) => Number(row.pageno));
  } finally {
    db.close();
  }
  const baseFd = openSync(basePath, "r");
  const dbFd = openSync(dbPath, "r");
  try {
    const baseSize = fstatSync(baseFd).size;
    const before = Buffer.alloc(pageSize);
    const after = Buffer.alloc(pageSize);
    let changed = 0;
    let candidates = 0;
    let best = null;
    for (const pageno of pages) {
      const offset = (pageno - 1) * pageSize;
      readSync(dbFd, after, 0, pageSize, offset);
      const inBase = offset + pageSize <= baseSize;
      if (
        inBase &&
        readSync(baseFd, before, 0, pageSize, offset) === pageSize &&
        before.equals(after)
      )
        continue;
      changed += 1;
      const hits = names.filter(([, bytes]) => after.includes(bytes)).map(([index]) => index);
      if (!hits.length) continue;
      candidates += 1;
      const better =
        !best ||
        (inBase && !best.inBase) ||
        (inBase === best.inBase && hits.length > best.hits.length);
      if (better) best = { pageno, hits, inBase };
    }
    return {
      page_size: pageSize,
      nodes_leaf_pages: pages.length,
      changed_leaf_pages: changed,
      candidate_pages: candidates,
      pageno: best ? best.pageno : null,
      in_base: best ? best.inBase : null,
      hits: best ? best.hits : [],
    };
  } finally {
    closeSync(baseFd);
    closeSync(dbFd);
  }
}

function recover(path) {
  const db = new DatabaseSync(path);
  try {
    const mode = Object.values(db.prepare("PRAGMA journal_mode").get())[0];
    const rows = Number(Object.values(db.prepare("SELECT count(*) FROM sqlite_schema").get())[0]);
    return { journal_mode: mode, schema_rows: rows };
  } finally {
    db.close();
  }
}

function withLoader(so, callback) {
  const db = new DatabaseSync(":memory:", { allowExtension: true });
  try {
    db.loadExtension(so);
    return callback(db);
  } finally {
    db.close();
  }
}

function pragmaOnce(path, sql) {
  const db = new DatabaseSync(path);
  try {
    return db.prepare(sql).get();
  } finally {
    db.close();
  }
}

function main(argv) {
  const [command, ...args] = argv;
  let out;
  if (command === "dump") {
    out = dump(args[0], args[1] === "keep-time");
  } else if (command === "target") {
    out = target(args[0], args[1], args[2]);
  } else if (command === "recover") {
    out = recover(args[0]);
  } else if (command === "names") {
    out = names(args[0], args[1], args[2]);
  } else if (command === "counts") {
    out = counts(args[0]);
  } else if (command === "seal") {
    const checkpoint = pragmaOnce(args[0], "PRAGMA wal_checkpoint(TRUNCATE)");
    out = { checkpoint, mode: pragmaOnce(args[0], "PRAGMA journal_mode = DELETE") };
  } else if (command === "checkpoint") {
    out = { checkpoint: pragmaOnce(args[0], "PRAGMA wal_checkpoint(TRUNCATE)") };
  } else if (command === "attach") {
    const [so, path, base] = args;
    out = withLoader(so, (db) =>
      JSON.parse(db.prepare("SELECT cgcow_attach(?, ?) AS r").get(path, base).r)
    );
  } else if (command === "info") {
    const [so, path] = args;
    out = withLoader(so, (db) => JSON.parse(db.prepare("SELECT cgcow_info(?) AS r").get(path).r));
  } else {
    throw new Error(`unknown command ${command}`);
  }
  process.stdout.write(
    `${JSON.stringify(out, (_key, value) => (typeof value === "bigint" ? value.toString() : value))}\n`
  );
}

main(process.argv.slice(2));
