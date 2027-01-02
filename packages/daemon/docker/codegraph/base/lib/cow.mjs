// The shared-page layer (docker/codegraph/cgcow, INFRA-6812): a SQLite extension that makes a checkout's
// codegraph.db a 4096-byte pointer to a container holding only the pages this checkout changed, over the pod store's
// read-only base. The image installs cgcow.so and preload.cjs in /opt/codegraph/libexec/cgcow and the codegraph
// launcher preloads them; this module loads the same files into codegraph-base's own process, so its readers see a
// pointer as an index, and passes the preload to the stock sync it runs.
//
// A SQLite that has not loaded the layer reads a pointer as "file is not a database": it is never silently wrong.
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { engineRoot } from "./engine.mjs";

// The installed layer: CODEGRAPH_BASE_CGCOW_DIR, else libexec/cgcow of the CodeGraph bundle. Null when either file is
// missing, which is how an image without the layer reads.
export function cowDir(env = process.env) {
  const dir = env.CODEGRAPH_BASE_CGCOW_DIR || path.join(engineRoot(env), "libexec", "cgcow");
  const ok = ["cgcow.so", "preload.cjs"].every((name) => {
    try {
      return fs.statSync(path.join(dir, name)).isFile();
    } catch {
      return false;
    }
  });
  return ok ? dir : null;
}

// Whether prepare installs a base as shared pages: the layer is installed and CODEGRAPH_BASES_COW is not "off".
export function cowEnabled(env = process.env) {
  return (env.CODEGRAPH_BASES_COW || "").trim() !== "off" && cowDir(env) !== null;
}

const loaded = new Set();

// Loads the layer into this process once per directory, as preload.cjs does: the extension's init returns
// SQLITE_OK_LOAD_PERMANENTLY and registers the cgcow VFS as the default, so every later connection sees it. Returns
// whether the layer is loaded.
export function loadCow(env = process.env) {
  const dir = cowDir(env);
  if (!dir) return false;
  if (loaded.has(dir)) return true;
  const loader = new DatabaseSync(":memory:", { allowExtension: true });
  try {
    loader.loadExtension(path.join(dir, "cgcow.so"));
  } finally {
    loader.close();
  }
  loaded.add(dir);
  return true;
}

// A database connection that can read a pointer: the layer first, where it is installed.
export function openDatabase(file, options = {}, env = process.env) {
  loadCow(env);
  return new DatabaseSync(file, options);
}

// The environment of a child process that must see the layer, such as the stock sync that writes the index: the
// preload in NODE_OPTIONS, as the image's codegraph launcher sets it, before any NODE_OPTIONS already set.
export function cowChildEnv(env) {
  const dir = cowDir(env);
  if (!dir) return { ...env };
  const preload = `--require="${path.join(dir, "preload.cjs")}"`;
  const current = env.NODE_OPTIONS || "";
  return {
    ...env,
    NODE_OPTIONS: current.includes(path.join(dir, "preload.cjs"))
      ? current
      : `${preload}${current ? ` ${current}` : ""}`,
  };
}

// cgcow_attach and cgcow_info are registered on the connection that loads the extension, so each call loads it into
// a connection of its own; the VFS stays registered from the first load.
function call(sql, args, env) {
  const dir = cowDir(env);
  if (!dir) throw new Error("the shared-page layer is not installed");
  const handle = new DatabaseSync(":memory:", { allowExtension: true });
  try {
    handle.loadExtension(path.join(dir, "cgcow.so"));
    loaded.add(dir);
    const row = handle.prepare(sql).get(...args);
    return JSON.parse(Object.values(row)[0]);
  } finally {
    handle.close();
  }
}

// Makes dbPath a pointer to a new container over base, and returns the layer's receipt:
// { mode: "cow", container, base_path, base_ref: "link" | "path", logical_size }. The caller holds the index's write
// holder (rebuild.pid) and the pod's build lock. Throws the layer's refusal.
export function cowAttach(dbPath, base, env = process.env) {
  return call("SELECT cgcow_attach(?, ?) AS receipt", [dbPath, base], env);
}

// { mode, container, base_path, base_ref, logical_size, blocks_set, allocated_bytes, wal_size } of an index, or
// { mode: "plain", ... } for a database that is no container.
export function cowInfo(dbPath, env = process.env) {
  return call("SELECT cgcow_info(?) AS info", [dbPath], env);
}
