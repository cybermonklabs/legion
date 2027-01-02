// The entry point: serve starts on an empty data root (the server Job's /data is new after any pod replacement),
// answers GET /healthz, and exits 0 on SIGTERM; help and an unknown command.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import { test } from "node:test";
import { ENTRY, NODE, STOCK_ROOT, tmpdir } from "./helpers.mjs";

test("serve starts on an empty data root, answers /healthz and /v1/status, and exits 0 on SIGTERM", async () => {
  const data = tmpdir("cgq-main-data.");
  const child = spawn(NODE, [ENTRY, "serve"], {
    env: {
      PATH: process.env.PATH,
      HOME: tmpdir("cgq-main-home."),
      CODEGRAPH_QUERY_LISTEN: "127.0.0.1:0",
      CODEGRAPH_QUERY_DATA: data,
      CODEGRAPH_QUERY_ENGINE_ROOT: STOCK_ROOT,
      CODEGRAPH_QUERY_BUCKETS: "off",
      CODEGRAPH_QUERY_KUBE_AUTH: "none",
      CODEGRAPH_QUERY_KUBE_API: "http://127.0.0.1:9",
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let out = "";
  child.stdout.on("data", (c) => (out += c));
  const exited = new Promise((resolve) =>
    child.on("close", (code, signal) => resolve({ code, signal }))
  );
  try {
    const port = await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`no listening line: ${out}`)), 20_000);
      child.stdout.on("data", () => {
        const line = out.split("\n").find((l) => l.includes('"listening"'));
        if (line) {
          clearTimeout(timer);
          resolve(JSON.parse(line).port);
        }
      });
    });
    const health = await fetch(`http://127.0.0.1:${port}/healthz`);
    assert.equal(health.status, 200);
    assert.deepEqual(await health.json(), { state: "ok" });
    const status = await (await fetch(`http://127.0.0.1:${port}/v1/status`)).json();
    assert.deepEqual(
      status.repositories.map((r) => [r.repo, r.ready]),
      [
        ["github.com/cybermonklabs/legion", 0],
        ["github.com/theorem-labs/agent-infra", 0],
      ]
    );
    assert.ok(fs.existsSync(`${data}/trees`));
  } finally {
    child.kill("SIGTERM");
  }
  const { code, signal } = await exited;
  assert.equal(signal, null);
  assert.equal(code, 0);
});

test("help exits 0 and names the commands; an unknown command exits 2", () => {
  const help = spawnSync(NODE, [ENTRY, "help"], { encoding: "utf8" });
  assert.equal(help.status, 0);
  for (const word of ["serve", "build-job", "ask"]) assert.match(help.stdout, new RegExp(word));
  const bad = spawnSync(NODE, [ENTRY, "frobnicate"], { encoding: "utf8" });
  assert.equal(bad.status, 2);
});
