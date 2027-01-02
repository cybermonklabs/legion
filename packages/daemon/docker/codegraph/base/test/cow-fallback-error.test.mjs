// An exception in cow mode after the content check has named files (spec v41 R8's gate): the fallback to the full copy
// still forces those files, and a full copy that then fails its own content check is an error, never a ready index.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { pathEnv } from "./cow.mjs";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, FAKE_CLI, repo, run, tmpdir } from "./helpers.mjs";

test("a fallback still re-indexes known mismatches when the second check cannot open the cow database", () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[0]);
  // After the first sync, a.ts changes with its size kept, so the first check names it; after the second sync through
  // the layer, the pointer is gone, so the second check cannot open the database and throws.
  const wrapper = path.join(tmpdir(), "sync");
  const marker = `${wrapper}.ran`;
  fs.writeFileSync(
    wrapper,
    `#!/bin/sh
set -eu
"${FAKE_CLI}" "$@"
if [ "$1" = sync ]; then
  db="$2/$CODEGRAPH_DIR/codegraph.db"
  if [ ! -e '${marker}' ]; then
    printf 'a9\\n' > "$2/a.ts"
    touch '${marker}'
  elif [ "$(dd if="$db" bs=15 count=1 status=none)" = CGCOW-POINTER-1 ]; then
    rm -- "$db"
  fi
fi
`,
    { mode: 0o755 }
  );
  const result = run(["prepare", checkout], { ...env, CODEGRAPH_BASE_CLI: wrapper });
  assert.equal(result.code, 0, result.stdout + result.stderr);
  assert.equal(result.json.mode, "copy");
  assert.ok(fs.existsSync(marker), "control: the checkout changed after the first sync");
  const { fallback, contentCheck } = result.json;
  const diagnostic = JSON.stringify({ fallback, contentCheck });
  assert.equal(fallback.reason, "error", diagnostic);
  assert.equal(fallback.forced, 1, diagnostic);
  assert.equal(contentCheck.ok, true, diagnostic);
});

test("a full copy after a fallback whose content check fails exits with an error and publishes no index", () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  // FAKE_SYNC_CORRUPT=cow makes both syncs through the layer store a wrong hash, so cow mode falls back; the wrapper
  // makes the copy's sync (a plain database) store a wrong hash too.
  const wrapper = path.join(tmpdir(), "sync");
  const marker = `${wrapper}.ran`;
  fs.writeFileSync(
    wrapper,
    `#!/bin/sh
set -eu
if [ "$1" = sync ] && [ "$(dd if="$2/$CODEGRAPH_DIR/codegraph.db" bs=15 count=1 status=none)" != CGCOW-POINTER-1 ]; then
  FAKE_SYNC_CORRUPT=1
  export FAKE_SYNC_CORRUPT
  touch '${marker}'
fi
exec "${FAKE_CLI}" "$@"
`,
    { mode: 0o755 }
  );
  const result = run(["prepare", checkout], {
    ...env,
    CODEGRAPH_BASE_CLI: wrapper,
    FAKE_SYNC_CORRUPT: "cow",
  });
  assert.ok(fs.existsSync(marker), "control: the copy's sync ran with the fault");
  assert.equal(result.json.state, "error", result.stdout + result.stderr);
  assert.equal(result.code, 2);
  assert.equal(result.json.reason, "content check failed after the full copy");
  const indexDir = path.join(checkout, ".codegraph");
  assert.equal(fs.existsSync(path.join(indexDir, "codegraph.db")), false, "no index is published");
  assert.equal(
    fs.existsSync(path.join(indexDir, "base-receipt.json")),
    false,
    "no receipt says ready"
  );
  assert.deepEqual(
    fs.readdirSync(checkout).filter((n) => n.startsWith(".codegraph-")),
    [],
    "no staging directory is left"
  );
});
