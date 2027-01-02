// A restart whose list of build Jobs fails keeps the builds that run. Without the list no Job is deleted: each record
// the new process could take back is taken back, with its staged checkout and its record, and the Job poll then
// confirms the Job (its name and UID) or fails the build. The next restart with a working list takes back what still
// runs. Before, a failed list left running-builds.json empty, and the next restart deleted each running Job as
// no-record.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import zlib from "node:zlib";
import { createKube, jobName } from "../src/kube.mjs";
import { createService } from "../src/server.mjs";
import { call } from "./helpers.mjs";
import { ID, quickService, waitFor } from "./quick-service.mjs";

const RECORDS = "running-builds.json";
let q; // the first process, with the fakes every process of this file shares
let second; // the process whose first list of Jobs fails
let third; // the next process, whose list works
let base2;
let base3;
const logs2 = [];
const logs3 = [];
const lines = (logs) => logs.map((l) => JSON.parse(l));
const uids = {}; // commit -> the UID of its Job before the restarts

const recordsFile = () => path.join(q.settings.dataRoot, RECORDS);
const records = () => JSON.parse(fs.readFileSync(recordsFile(), "utf8")).builds;
const staged = (service, commit) =>
  fs.readdirSync(service.store.dirs.staging).filter((n) => n.startsWith(`${ID}-${commit}.`));

// A Kubernetes client as the service makes one from its settings.
const clientOf = (s) =>
  createKube({
    api: s.k8sApi,
    namespace: s.namespace,
    auth: s.k8sAuth,
    tokenFile: s.k8sTokenFile,
    caFile: s.k8sCaFile,
    metadataHost: s.metadataHost,
  });

// That client, except that its first listJobs fails as it does when the API server answers 503.
function listFailsOnce(client) {
  let failed = false;
  return new Proxy(client, {
    get(target, key) {
      if (key === "listJobs" && !failed)
        return async () => {
          failed = true;
          throw new Error("list Jobs: HTTP 503");
        };
      const value = target[key];
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
}

const processOf = (logs) =>
  createService(q.settings, {
    log: (line) => logs.push(line),
    freeRatio: () => 1,
    now: () => Date.now() + q.clock.offset,
  });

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
  await waitFor(
    "each build's record",
    () => fs.existsSync(recordsFile()) && records().length === 4
  );
  for (const commit of [c1, c2, feature, pr])
    uids[commit] = q.kube.jobs.get(jobName(ID, commit)).metadata.uid;
  await q.service.stop();

  // While no process runs, feature's Job goes from the API, and pr's record comes to name another UID.
  await clientOf(q.settings).deleteJob(jobName(ID, feature));
  const file = JSON.parse(fs.readFileSync(recordsFile(), "utf8"));
  file.builds = file.builds.map((b) => (b.commit === pr ? { ...b, uid: "uid-other" } : b));
  fs.writeFileSync(recordsFile(), JSON.stringify(file));

  second = createService(q.settings, {
    log: (line) => logs2.push(line),
    freeRatio: () => 1,
    now: () => Date.now() + q.clock.offset,
    kube: listFailsOnce(clientOf(q.settings)),
  });
  base2 = `http://127.0.0.1:${await second.start()}`;
});

after(async () => {
  await third?.stop();
  await second?.stop();
  await q?.stop();
});

// The build URL of commit's Job on the process at base, and its pod's token.
async function podOf(base, commit) {
  const env = await q.kube.podEnv(jobName(ID, commit));
  return {
    url: `${base}${new URL(env.CODEGRAPH_QUERY_BUILD_URL).pathname}`,
    auth: `Bearer ${env.CODEGRAPH_QUERY_BUILD_TOKEN}`,
  };
}

async function upload(base, commit, text) {
  const pod = await podOf(base, commit);
  const raw = Buffer.from(text);
  const body = zlib.zstdCompressSync(raw);
  return call(`${pod.url}/database`, {
    method: "PUT",
    headers: {
      Authorization: pod.auth,
      "X-Raw-Sha256": crypto.createHash("sha256").update(raw).digest("hex"),
      "X-Raw-Size": String(raw.length),
      "Content-Length": String(body.length),
    },
    body,
  });
}

test("a restart whose Job list fails deletes no Job and keeps the records and checkouts of the builds it can take back", async () => {
  const { c1, c2 } = q.up.commits;
  await waitFor("the start's cleanup", () =>
    lines(logs2).some((l) => l.event === "startup" && l.state === "cleaned")
  );
  assert.ok(
    lines(logs2).some((l) => l.event === "startup" && l.state === "jobs-unlisted"),
    "no jobs-unlisted row"
  );
  assert.deepEqual(
    lines(logs2).filter((l) => l.event === "startup" && l.state === "job-deleted"),
    []
  );
  for (const commit of [c1, c2]) {
    assert.equal(
      q.kube.jobs.get(jobName(ID, commit))?.metadata.uid,
      uids[commit],
      "the Job is there"
    );
    const record = records().find((b) => b.commit === commit);
    assert.equal(
      record?.uid,
      uids[commit],
      `the record of ${commit} was erased: ${JSON.stringify(records())}`
    );
    assert.equal(staged(second, commit).length, 1, `the checkout of ${commit} was removed`);
    assert.equal(second.status().preparing.find((p) => p.commit === commit)?.state, "job");
  }
});

test("the Job poll fails a build taken back without the list whose Job is gone or has another UID; its record and checkout go", async () => {
  const { feature, pr } = q.up.commits;
  for (const commit of [feature, pr])
    await waitFor(`the failed build of ${commit}`, () =>
      lines(logs2).some(
        (l) =>
          l.event === "build" &&
          l.state === "failed" &&
          l.commit === commit &&
          l.reason === "job-gone"
      )
    );
  await waitFor("their records and checkouts to go", () =>
    [feature, pr].every(
      (commit) => !records().some((b) => b.commit === commit) && staged(second, commit).length === 0
    )
  );
});

test("a build taken back without the list takes its pod's upload", async () => {
  const { c1 } = q.up.commits;
  const put = await upload(base2, c1, "db-c1-unlisted");
  assert.equal(put.status, 200, put.body.toString("utf8"));
  assert.equal(second.store.readReady(ID, c1)?.source, "build");
  assert.ok(!records().some((b) => b.commit === c1), "a finished build's record is removed");
});

test("the next restart, whose list works, takes back the Job the failed list kept", async () => {
  const { c2 } = q.up.commits;
  await second.stop();
  third = processOf(logs3);
  base3 = `http://127.0.0.1:${await third.start()}`;
  const name = jobName(ID, c2);
  assert.equal(
    q.kube.jobs.get(name)?.metadata.uid,
    uids[c2],
    "c2's Job was deleted at the restart"
  );
  assert.ok(
    lines(logs3).some((l) => l.event === "build" && l.state === "adopted" && l.commit === c2),
    JSON.stringify(lines(logs3).filter((l) => l.event === "startup"))
  );
  const put = await upload(base3, c2, "db-c2-after-restarts");
  assert.equal(put.status, 200, put.body.toString("utf8"));
  assert.equal(third.store.readReady(ID, c2)?.source, "build");
});
