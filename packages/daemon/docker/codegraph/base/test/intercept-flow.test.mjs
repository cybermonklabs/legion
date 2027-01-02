// End-to-end rows of intercept, the launcher's full builds of a listed checkout, with the fake engine.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { ENGINE, HISTORY, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run, tmpdir } from "./helpers.mjs";

test("intercept routes each full build of a listed checkout, and never runs init or index there", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const log = path.join(tmpdir(), "cli.log");
  const le = { ...e, FAKE_CODEGRAPH_LOG: log };
  const said = () => (fs.existsSync(log) ? fs.readFileSync(log, "utf8").trim().split("\n") : []);

  const fresh = checkoutAt(dir, commits[1]);
  const init = run(["intercept", "init", "--yes", fresh], le);
  assert.equal(init.code, 0, init.stderr);
  assert.match(
    init.stderr,
    new RegExp(
      `CodeGraph base: ready for ${REPO} \\(engine ${ENGINE.slice(0, 12)}\\); no local full build runs \\(INFRA-6812\\)`
    )
  );
  assert.deepEqual(said(), [`sync ${fresh}`]);

  fs.rmSync(log);
  const again = run(["intercept", "init", fresh], le);
  assert.equal(again.code, 0, again.stderr);
  assert.deepEqual(said(), [], "init with an index gives CodeGraph no init");
  assert.match(again.stderr, /CodeGraph base: present for/);

  fs.rmSync(log, { force: true });
  const reindex = run(["intercept", "index", fresh], le);
  assert.equal(reindex.code, 0, reindex.stderr);
  assert.deepEqual(said(), [`sync ${fresh}`], "index with a current index is a sync");
  assert.match(reindex.stderr, /CodeGraph base: synced for/);

  fs.rmSync(log);
  const stale = run(["intercept", "index", fresh], { ...le, FAKE_EXTRACTION_VERSION: "30" });
  assert.notEqual(
    stale.code,
    0,
    "an index of another extraction version needs a base of this engine, and there is none"
  );
  assert.match(stale.stderr, /CodeGraph base: base-missing for/);
  assert.ok(!said().some((line) => /^(init|index) /.test(line)), said().join("\n"));

  fs.rmSync(log, { force: true });
  const installed = checkoutAt(dir, commits[1]);
  const install = run(["intercept", "install", "-yi", "--target", "none"], le, { cwd: installed });
  assert.equal(install.code, 0, install.stderr);
  assert.deepEqual(said(), [`sync ${installed}`, `install ${installed}`]);

  fs.rmSync(log);
  const unbased = repo(HISTORY);
  const none = run(["intercept", "init", unbased.dir], {
    ...le,
    CODEGRAPH_BASES_BACKEND: `file://${tmpdir()}`,
    CODEGRAPH_BASES_STORE: tmpdir(),
  });
  assert.equal(none.code, 3);
  assert.match(none.stderr, /CodeGraph base: base-missing for/);
  assert.deepEqual(said(), [], "no full build when no base is usable");
});
