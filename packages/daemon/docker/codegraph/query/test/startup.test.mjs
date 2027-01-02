// The startup log line counts the leftovers of an earlier process that the service removes in the background, so a
// slow restart can be told from a fast one in the live log (LiveDeploy2's D6: the count was dropped by the logger).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { createService } from "../src/server.mjs";
import { STOCK_ROOT, tmpdir } from "./helpers.mjs";
import { sleep } from "./quick-service.mjs";

test("the startup line names how many leftovers were cleaned", async (t) => {
  const dataRoot = tmpdir("cgq-data.");
  for (const name of ["1146927990-a.x1", "1146927990-b.x2", "1146927990-c.x3"])
    fs.mkdirSync(path.join(dataRoot, "staging", name, "legion"), { recursive: true });
  fs.mkdirSync(path.join(dataRoot, "tmp", "home-1"), { recursive: true });
  const logs = [];
  const settings = {
    ...loadSettings({}),
    dataRoot,
    engineRoot: STOCK_ROOT,
    buckets: [],
    k8sAuth: "none",
  };
  const service = createService(settings, {
    log: (line) => logs.push(JSON.parse(line)),
    kube: { listJobs: async () => [] },
  });
  t.after(service.stop);
  let line;
  for (let i = 0; i < 100 && !line; i++) {
    line = logs.find((l) => l.event === "startup" && l.state === "cleaned");
    if (!line) await sleep(20);
  }
  assert.ok(line, "a startup cleaned line");
  assert.equal(line.entries, 4, JSON.stringify(line));
  assert.ok(Number.isSafeInteger(line.ms));
});
