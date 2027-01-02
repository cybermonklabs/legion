// A prepare removes only staging directories whose owner is provably gone (PRCReview at 23523518): a second prepare of
// another index directory of the same checkout, with another engine, keeps the first prepare's live staging directory.
import assert from "node:assert/strict";
import fs from "node:fs";
import { test } from "node:test";
import { pathEnv, query } from "./cow.mjs";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";
import { E2_ENV, start } from "./store-helpers.mjs";

for (const firstMode of ["cow", "copy"]) {
  test(`preparing another index of the same checkout preserves a live ${firstMode} stage`, async () => {
    const env = pathEnv();
    const firstEnv = { ...env, CODEGRAPH_BASES_COW: firstMode === "copy" ? "off" : "on" };
    const secondEnv = { ...env, ...E2_ENV, CODEGRAPH_DIR: ".codegraph-second" };
    const { dir, commits } = repo(HISTORY);
    assert.equal(publish(firstEnv, dir, commits[0]).code, 0);
    assert.equal(publish(secondEnv, dir, commits[0]).code, 0);
    const checkout = checkoutAt(dir, commits[3]);
    const pause = pauseAt("fake-sync");
    const first = start(["prepare", checkout], { ...firstEnv, ...pause.env });
    let kept;
    try {
      await reached(pause.dir, "fake-sync");
      const stages = () =>
        fs.readdirSync(checkout).filter((name) => name.startsWith(".codegraph-staging-"));
      const [active] = stages();
      assert.ok(active, "control: the first prepare has a stage open in stock sync");
      const second = run(["prepare", checkout], secondEnv);
      assert.equal(second.code, 0, second.stdout + second.stderr);
      assert.equal(query(checkout, { extra: { CODEGRAPH_DIR: secondEnv.CODEGRAPH_DIR } }).code, 0);
      kept = stages().includes(active);
    } finally {
      release(pause.dir, "fake-sync");
      await first.done;
    }
    const result = await first.done;
    assert.deepEqual(
      { kept, exit: result.code, mode: result.json?.mode },
      { kept: true, exit: 0, mode: firstMode },
      `the second prepare deleted the first prepare’s live stage: ${result.json?.reason ?? result.json?.fallback?.reason}`
    );
  });
}
