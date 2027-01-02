// c-r10-list, the store arm (R10): an old list never replaces a newer one in a consumer store. A refresh paused after
// it fetched revision 4 resumes, with the bucket disconnected, after a second refresh installed revision 5: the store
// keeps revision 5, and the pod step reports base-missing, with no full build, for the repository revision 5 adds.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { fakeGcs } from "./fake-gcs.mjs";
import { HISTORY } from "./flow-helpers.mjs";
import { env, HERE, LISTED, repo, TOOL, tmpdir } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";

const NEWER = { repositoryId: 42, repo: "github.com/theorem-labs/newer", defaultBranch: "main" };
const PREPARE = path.join(HERE, "..", "lib", "prepare.mjs");

// A metadata server that gives the pod step a token for the fake server (and no zone, so both buckets, west first).
async function metadata(token) {
  const server = http.createServer((req, res) => {
    if (req.url.endsWith("/service-accounts/default/token"))
      return res
        .writeHead(200, { "content-type": "application/json" })
        .end(JSON.stringify({ access_token: token, expires_in: 3600 }));
    res.writeHead(404).end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return { host: `127.0.0.1:${server.address().port}`, close: () => server.close() };
}

// A child process: { child, done }, done resolving to { code, json } of its last stdout line.
function child(args, environment) {
  const proc = spawn(process.execPath, ["--disable-warning=ExperimentalWarning", ...args], {
    env: environment,
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stdout = "";
  let stderr = "";
  proc.stdout.on("data", (c) => {
    stdout += c;
  });
  proc.stderr.on("data", (c) => {
    stderr += c;
  });
  const done = new Promise((resolve) =>
    proc.on("close", (code) => {
      let json = null;
      try {
        json = JSON.parse(stdout.trim().split("\n").at(-1));
      } catch {}
      resolve({ code, json, stderr });
    })
  );
  return { child: proc, done };
}

// One refreshSources in a process of its own, as the launcher runs it.
function refresh(environment) {
  return child(
    [
      "--input-type=module",
      "-e",
      `import { refreshSources } from ${JSON.stringify(PREPARE)};
       process.stdout.write(JSON.stringify(await refreshSources(process.env)) + "\\n");`,
    ],
    environment
  );
}

const heldRevision = (e) =>
  JSON.parse(fs.readFileSync(path.join(e.CODEGRAPH_BASES_STORE, "sources.json"), "utf8")).revision;

test("a refresh that fetched revision 4 does not put it back over revision 5 that another refresh installed", async () => {
  const gcs = fakeGcs();
  const endpoint = await gcs.listen();
  const meta = await metadata(gcs.state.token);
  try {
    const e = env({
      CODEGRAPH_BASES_BACKEND: "gcs",
      CODEGRAPH_BASES_GCS_ENDPOINT: endpoint,
      CODEGRAPH_BASES_METADATA: "",
      CODEGRAPH_BASES_METADATA_HOSTS: meta.host,
      CODEGRAPH_BASES_LIST_TIMEOUT_MS: "3000",
    });
    gcs.put("west", "v1/sources.json", JSON.stringify({ revision: 4, sources: LISTED.sources }));
    const pause = pauseAt("refresh-fetched");
    const a = refresh({ ...e, ...pause.env });
    await reached(pause.dir, "refresh-fetched");
    gcs.put(
      "west",
      "v1/sources.json",
      JSON.stringify({ revision: 5, sources: [...LISTED.sources, NEWER] })
    );
    const b = await refresh(e).done;
    assert.equal(b.code, 0, b.stderr);
    assert.deepEqual([b.json.from, b.json.sources.revision], ["bucket", 5]);
    assert.equal(heldRevision(e), 5);
    // The bucket is now disconnected; refresh A goes on with the revision 4 it fetched.
    gcs.failReads("west");
    gcs.failReads("central");
    release(pause.dir, "refresh-fetched");
    const resumed = await a.done;
    assert.equal(resumed.code, 0, resumed.stderr);
    assert.equal(heldRevision(e), 5, "refresh A restored revision 4");
    assert.deepEqual([resumed.json.from, resumed.json.sources.revision], ["held", 5]);
    // The pod step, with the bucket still disconnected, lists the repository that revision 5 adds.
    const other = repo(HISTORY, { origin: "https://github.com/theorem-labs/newer.git" });
    const log = path.join(tmpdir(), "cli.log");
    const step = await child([TOOL, "prepare", other.dir], { ...e, FAKE_CODEGRAPH_LOG: log }).done;
    assert.equal(step.code, 3, JSON.stringify(step.json));
    assert.equal(step.json.state, "base-missing");
    assert.equal(step.json.repositoryId, NEWER.repositoryId);
    assert.equal(fs.existsSync(log), false, "no CodeGraph command ran, so no full build");
    assert.equal(fs.existsSync(path.join(other.dir, ".codegraph", "codegraph.db")), false);
  } finally {
    meta.close();
    await gcs.close();
  }
});
