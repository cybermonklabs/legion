// Two codegraph-query instances in one namespace (say production and a check copy made from mutated code): each deletes
// at its start only its own build Jobs, and their Jobs of one commit have different names, so neither ends the other's
// builds.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { createKube, jobManifest, jobName } from "../src/kube.mjs";
import { createService } from "../src/server.mjs";
import { fakeKube, STOCK_CLI, STOCK_ROOT, tmpdir } from "./helpers.mjs";

const ID = 1146927990;
const COMMIT = "0123456789abcdef0123456789abcdef01234567";

test("a service deletes at its start only the running build Jobs of its own instance", async () => {
  const kube = await fakeKube();
  const tokenFile = path.join(tmpdir("cgq-sa."), "token");
  fs.writeFileSync(tokenFile, "kube-token");
  const client = createKube({ api: kube.base, auth: "serviceaccount", tokenFile });
  const start = async (instance) => {
    const settings = {
      ...loadSettings({ CODEGRAPH_QUERY_INSTANCE: instance }),
      host: "127.0.0.1",
      port: 0,
      dataRoot: tmpdir("cgq-data."),
      engineRoot: STOCK_ROOT,
      cli: STOCK_CLI,
      buckets: [],
      k8sApi: kube.base,
      k8sAuth: "serviceaccount",
      k8sTokenFile: tokenFile,
      jobPollMs: 0,
    };
    const service = createService(settings, { log: () => {} });
    await service.start();
    await service.stop();
  };
  try {
    for (const instance of ["codegraph-query", "codegraph-query-check"]) {
      const name = jobName(ID, COMMIT, instance);
      const manifest = jobManifest({
        name,
        namespace: "engineering",
        image: "i",
        repositoryId: ID,
        commit: COMMIT,
        buildUrl: "u",
        buildToken: "t",
        instance,
      });
      assert.equal(
        (await client.createJob(manifest)).state,
        "created",
        `${instance}'s Job of the commit`
      );
    }
    await start("codegraph-query-check");
    assert.deepEqual(
      [...kube.jobs.keys()],
      [jobName(ID, COMMIT, "codegraph-query")],
      "the check instance ended only its own Job"
    );
    await start("codegraph-query");
    assert.deepEqual([...kube.jobs.keys()], []);
  } finally {
    await kube.close();
  }
});
