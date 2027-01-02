// The full build time a build records (the default branch's ancestor bound is twice the longest, R35) runs from its
// Job's creation to its verified upload. The checkout a build makes when it takes its slot comes before the Job and is
// not part of it, so a slow checkout does not widen the window in which a default request answers from an older
// ancestor.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import zlib from "node:zlib";
import { createService } from "../src/server.mjs";
import { call, tmpdir } from "./helpers.mjs";
import { ID, quickService, waitFor } from "./quick-service.mjs";

// A git for the service whose checkout step (git checkout --quiet --detach, run only by a build's checkout) waits until
// release() is called; every other git call runs as usual.
function holdingGit() {
  const dir = tmpdir("cgq-hold-git.");
  const waiting = path.join(dir, "waiting");
  const go = path.join(dir, "go");
  const wrapper = path.join(dir, "git");
  fs.writeFileSync(
    wrapper,
    `#!/bin/sh\ncase " $* " in *" checkout --quiet --detach "*) : > '${waiting}'; while [ ! -e '${go}' ]; do sleep 0.05; done ;; esac\nexec git "$@"\n`,
    { mode: 0o755 }
  );
  return {
    wrapper,
    held: () => fs.existsSync(waiting),
    release: () => fs.writeFileSync(go, ""),
  };
}

test("a build's recorded full time starts at its Job's creation, not at the checkout before it", async (t) => {
  const git = holdingGit();
  const q = await quickService({ settings: { gitBinary: git.wrapper } });
  t.after(async () => {
    git.release();
    await q.stop();
  });
  const { c1 } = q.up.commits;
  assert.equal((await q.ask(c1)).status, 202);
  await waitFor("the build's checkout", git.held);
  q.clock.offset += 600_000; // the checkout takes ten minutes
  git.release();
  await q.job(c1);
  await q.upload(c1, "db-c1");
  const longest = q.service.store.longestBuild(ID);
  assert.equal(longest?.commit, c1);
  assert.ok(longest.ms < 60_000, `the recorded full build (${longest.ms} ms) counts the checkout`);
});

// A record of a build Job written by an earlier revision that timed the build from its slot, before the checkout, has
// no jobAt. The Job's creation time is then unknown, so the build taken back at a restart records no full build time,
// and a slot time ten minutes before the Job does not widen the ancestor bound.
test("a build taken back at a restart without its Job's creation time records no full build time", async (t) => {
  const q = await quickService();
  let second;
  t.after(async () => {
    await second?.stop();
    await q.stop();
  });
  const { c1 } = q.up.commits;
  assert.equal((await q.ask(c1)).status, 202);
  const name = await q.job(c1);
  const file = path.join(q.settings.dataRoot, "running-builds.json");
  const records = () =>
    fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, "utf8")).builds : [];
  await waitFor("c1's record", () => records().length === 1);
  await q.service.stop();
  fs.writeFileSync(
    file,
    JSON.stringify({
      builds: records().map(({ jobAt: _jobAt, ...b }) => ({
        ...b,
        startedAt: b.startedAt - 600_000,
      })),
    })
  );

  second = createService(q.settings, {
    log: () => {},
    freeRatio: () => 1,
    now: () => Date.now() + q.clock.offset,
  });
  const base2 = `http://127.0.0.1:${await second.start()}`;
  const env = await q.kube.podEnv(name);
  const raw = Buffer.from("db-c1-after-restart");
  const body = zlib.zstdCompressSync(raw);
  const put = await call(`${base2}${new URL(env.CODEGRAPH_QUERY_BUILD_URL).pathname}/database`, {
    method: "PUT",
    headers: {
      Authorization: `Bearer ${env.CODEGRAPH_QUERY_BUILD_TOKEN}`,
      "X-Raw-Sha256": crypto.createHash("sha256").update(raw).digest("hex"),
      "X-Raw-Size": String(raw.length),
      "Content-Length": String(body.length),
    },
    body,
  });
  assert.equal(put.status, 200, put.body.toString("utf8"));
  assert.equal(second.store.readReady(ID, c1)?.source, "build");
  const longest = second.store.longestBuild(ID);
  assert.ok(
    !(longest?.ms >= 60_000),
    `the adopted build recorded ${longest?.ms} ms, timed from its record's slot time`
  );
});
