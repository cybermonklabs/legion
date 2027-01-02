// A restart keeps the builds that run: each build Job's record (its name and UID, the commit, the repository, the engine
// hash, the build token's SHA-256 and the staged checkout) is on the data volume, and a new process of the same engine
// takes back each running Job that has one; its pod's upload then makes the commit ready as usual. A running Job with
// no record, whose record names another engine, or whose UID is not the record's, is deleted, as before, and its
// checkout goes.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import zlib from "node:zlib";
import { jobName } from "../src/kube.mjs";
import { createService } from "../src/server.mjs";
import { call } from "./helpers.mjs";
import { ID, quickService, TOKEN, waitFor } from "./quick-service.mjs";

let q; // the first process, with the fakes every process of this file shares
let second; // the process after the restart
let base2;
let c1Uid; // the UID of c1's Job before the restart
const logs2 = [];
const lines2 = () => logs2.map((l) => JSON.parse(l));
const RECORDS = "running-builds.json";

before(async () => {
  q = await quickService({ settings: { maxBuilds: 4 } });
  const { c1, c2, feature, pr } = q.up.commits;
  for (const [ref, commit] of [
    [c1, c1],
    [c2, c2],
    [feature, feature],
    ["pr:1", pr],
  ]) {
    assert.equal((await q.ask(ref)).status, 202);
    await q.job(commit);
  }
  for (const commit of [c1, c2, feature, pr]) await q.kube.podEnv(jobName(ID, commit));
  await waitFor("each build's Job to be created", () =>
    q.service.status().preparing.every((p) => p.state === "job")
  );
  // A build's record is written once its Job and Secret exist, after the build's state is "job": without this wait a
  // loaded machine stopped the process before pr's record, and pr's Job was deleted as no-record.
  const file = path.join(q.settings.dataRoot, RECORDS);
  await waitFor(
    "each build's record",
    () => fs.existsSync(file) && JSON.parse(fs.readFileSync(file, "utf8")).builds.length === 4
  );
  c1Uid = q.kube.jobs.get(jobName(ID, c1)).metadata.uid;
  await q.service.stop();

  // c2's record names another engine; pr's names another UID (its Job was made again by someone else); feature's record
  // is gone, as for a Job of a version that kept none.
  if (fs.existsSync(file)) {
    const records = JSON.parse(fs.readFileSync(file, "utf8"));
    records.builds = records.builds
      .filter((b) => b.commit !== feature)
      .map((b) =>
        b.commit === c2
          ? { ...b, engineHash: "0".repeat(64) }
          : b.commit === pr
            ? { ...b, uid: "uid-other" }
            : b
      );
    fs.writeFileSync(file, JSON.stringify(records));
  }

  second = createService(q.settings, {
    log: (line) => logs2.push(line),
    freeRatio: () => 1,
    now: () => Date.now() + q.clock.offset,
  });
  base2 = `http://127.0.0.1:${await second.start()}`;
});

after(async () => {
  await second?.stop();
  await q?.stop();
});

// The adopted build's URL on the new process, and its pod's token.
async function podOf(commit) {
  const env = await q.kube.podEnv(jobName(ID, commit));
  return {
    url: `${base2}${new URL(env.CODEGRAPH_QUERY_BUILD_URL).pathname}`,
    auth: `Bearer ${env.CODEGRAPH_QUERY_BUILD_TOKEN}`,
  };
}

test("the adopted build's staged checkout survives the start's cleanup and its pod can fetch it", async () => {
  const { c1 } = q.up.commits;
  await waitFor("the start's cleanup", () =>
    lines2().some((l) => l.event === "startup" && l.state === "cleaned")
  );
  const staged = fs.readdirSync(second.store.dirs.staging);
  assert.equal(staged.length, 1, JSON.stringify(staged));
  assert.ok(staged[0].startsWith(`${ID}-${c1}.`), staged[0]);
  assert.ok(fs.existsSync(path.join(second.store.dirs.staging, staged[0], "legion", ".git")));
  const kept = JSON.parse(fs.readFileSync(path.join(q.settings.dataRoot, RECORDS), "utf8"));
  assert.deepEqual(
    kept.builds.map((b) => b.commit),
    [c1],
    "only the adopted build's record is kept"
  );

  const pod = await podOf(c1);
  const tar = await call(`${pod.url}/checkout.tar`, { headers: { Authorization: pod.auth } });
  assert.equal(tar.status, 200, tar.body.toString("utf8"));
  const names = execFileSync("tar", ["-t"], { input: tar.body }).toString("utf8").split("\n");
  assert.ok(names.includes("./src/a.ts"), names.join(" "));
});

test("a build Job running at a restart is taken back, and its upload makes the commit ready", async () => {
  const { c1 } = q.up.commits;
  const name = jobName(ID, c1);
  assert.ok(q.kube.jobs.has(name), "c1's Job was deleted at the restart");
  assert.equal(q.kube.jobs.get(name).metadata.uid, c1Uid, "c1's Job is the one from before");
  const prep = second.status().preparing.find((p) => p.commit === c1);
  assert.equal(prep?.state, "job", JSON.stringify(second.status().preparing));
  assert.equal(second.status().builds.running, 1);
  assert.ok(
    lines2().some((l) => l.event === "build" && l.state === "adopted" && l.commit === c1),
    "no adopted log row"
  );

  // The Job's pod uploads with the token it was started with; the build URL's host is the new process's port.
  const pod = await podOf(c1);
  const raw = Buffer.from("db-c1-after-restart");
  const body = zlib.zstdCompressSync(raw);
  const put = await call(`${pod.url}/database`, {
    method: "PUT",
    headers: {
      Authorization: pod.auth,
      "X-Raw-Sha256": crypto.createHash("sha256").update(raw).digest("hex"),
      "X-Raw-Size": String(raw.length),
      "Content-Length": String(body.length),
    },
    body,
  });
  assert.equal(put.status, 200, put.body.toString("utf8"));
  assert.equal(second.store.readReady(ID, c1)?.source, "build");

  const res = await call(`${base2}/v1/query`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${TOKEN}` },
    body: JSON.stringify({ repo: "github.com/cybermonklabs/legion", ref: c1, argv: ["files"] }),
  });
  const answer = JSON.parse(res.body.toString("utf8"));
  assert.equal(res.status, 200, JSON.stringify(answer));
  assert.equal(answer.stdout, "db-c1-after-restart", "the query ran on the adopted build's tree");
  assert.ok(
    !second.status().preparing.some((p) => p.commit === c1),
    "c1 is no longer being prepared"
  );
  const kept = JSON.parse(fs.readFileSync(path.join(q.settings.dataRoot, RECORDS), "utf8"));
  assert.deepEqual(kept.builds, [], "a finished build's record is removed");
});

// Each running Job that is not taken back is deleted, with one startup row naming it and why.
for (const [label, key, reason] of [
  ["whose record names another engine", "c2", "other-engine"],
  ["whose UID is not its record's", "pr", "other-uid"],
  ["with no record", "feature", "no-record"],
])
  test(`a build Job running at a restart ${label} is deleted`, () => {
    const commit = q.up.commits[key];
    assert.ok(!q.kube.jobs.has(jobName(ID, commit)), `${key}'s Job is still there`);
    assert.ok(
      lines2().some(
        (l) =>
          l.event === "startup" &&
          l.state === "job-deleted" &&
          l.job === jobName(ID, commit) &&
          l.reason === reason
      ),
      JSON.stringify(lines2().filter((l) => l.event === "startup"))
    );
    assert.ok(!second.status().preparing.some((p) => p.commit === commit));
  });
