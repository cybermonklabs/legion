// c-r12's settings arm on the installed engine (/opt/codegraph, where it exists): the list of settings comes from the
// engine source, and each engine-affecting one it reads changes the gate's hash and the pod step's the same way.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { ENGINE_SETTINGS } from "../lib/engine.mjs";
import { OTHER_SETTINGS } from "../lib/engine-settings.mjs";
import { gate, REAL, settingsArms } from "./gate-helpers.mjs";
import { env } from "./helpers.mjs";

test("against the installed engine: every setting its source reads is classified, and each engine-affecting one it reads changes both hashes", {
  skip: !fs.existsSync(path.join(REAL, "lib", "dist", "extraction", "extraction-version.js")),
}, () => {
  // The list comes from the engine source here, not from the hash code: every process.env read of a CODEGRAPH_
  // name in the modules that write an index (extraction, resolution, db, the indexer).
  const found = new Set();
  const walk = (dir) => {
    for (const d of fs.readdirSync(dir, { withFileTypes: true })) {
      const file = path.join(dir, d.name);
      if (d.isDirectory()) walk(file);
      else if (d.name.endsWith(".js"))
        for (const m of fs
          .readFileSync(file, "utf8")
          .matchAll(/process\.env\.(CODEGRAPH_[A-Z0-9_]+)/g))
          found.add(m[1]);
    }
  };
  const dist = path.join(REAL, "lib", "dist");
  for (const sub of ["extraction", "resolution", "db"]) walk(path.join(dist, sub));
  for (const m of fs
    .readFileSync(path.join(dist, "index.js"), "utf8")
    .matchAll(/process\.env\.(CODEGRAPH_[A-Z0-9_]+)/g))
    found.add(m[1]);
  assert.ok(found.size > 0, "the scan read the engine source (an empty scan proves nothing)");
  for (const name of found)
    assert.ok(ENGINE_SETTINGS.includes(name) || name in OTHER_SETTINGS, `${name} is classified`);
  const affecting = [...found].filter((name) => ENGINE_SETTINGS.includes(name));
  assert.ok(affecting.length > 0);
  const e = env();
  const g = gate({ ...e, CODEGRAPH_BASE_ENGINE_ROOT: REAL }, ["--unchanged-from", "0".repeat(64)]);
  assert.deepEqual(
    g.rows[0].unclassified,
    [],
    "the gate's own scan of the whole engine finds no unclassified name"
  );
  settingsArms(REAL, affecting);
});
