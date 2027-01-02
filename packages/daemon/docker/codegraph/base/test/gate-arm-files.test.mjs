// The gVisor gate Job (gate-arm/run.sh) fetches the tool's files one by one at the commit under test, by its BASE_FILES
// list. A module that the CLI imports and the list omits fails the Job with ERR_MODULE_NOT_FOUND, far from the change
// that caused it; this row fails at the change instead.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { HERE } from "./helpers.mjs";

const CODEGRAPH = path.join(HERE, "..", "..");
const ENTRIES = ["base/codegraph-base.mjs", "base/trigger.mjs", "base/test/gate-arm/gate.mjs"];
// Static imports, dynamic imports and lazy() subcommands, with a relative specifier.
const SPECIFIER = /(?:\bfrom\s*|\bimport\s*\(\s*|\blazy\(\s*)["'](\.{1,2}\/[^"']+)["']/g;

// The files under docker/codegraph that the entries import, following each relative import.
function closure() {
  const seen = new Set();
  const queue = [...ENTRIES];
  while (queue.length > 0) {
    const file = queue.shift();
    if (seen.has(file)) continue;
    seen.add(file);
    const text = fs.readFileSync(path.join(CODEGRAPH, file), "utf8");
    for (const [, spec] of text.matchAll(SPECIFIER))
      queue.push(
        path.relative(CODEGRAPH, path.resolve(path.dirname(path.join(CODEGRAPH, file)), spec))
      );
  }
  return [...seen].sort();
}

function listed() {
  const run = fs.readFileSync(path.join(HERE, "gate-arm", "run.sh"), "utf8");
  const match = run.match(/^BASE_FILES="([^"]*)"/m);
  assert.ok(match, "CONTROL: run.sh sets BASE_FILES");
  return new Set(match[1].split(/\s+/).filter(Boolean));
}

test("the gate Job fetches every module that the CLI and the gate import", () => {
  const imported = closure();
  assert.ok(
    imported.includes("base/lib/prepare.mjs"),
    "CONTROL: the walk follows the CLI's imports"
  );
  assert.ok(imported.includes("base/lib/gc.mjs"), "CONTROL: the walk follows dynamic imports");
  const files = listed();
  assert.deepEqual(
    imported.filter((file) => !files.has(file)),
    [],
    "modules missing from BASE_FILES"
  );
});
