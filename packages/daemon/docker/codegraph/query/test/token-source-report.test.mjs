// F06: the server reads build.token.source only as it starts, so it reports the build token source it loaded in
// .build.token.source beside the .code.sha256 that the server Job writes where it unpacks the code
// (/opt/codegraph-query); deploy.sh reads both with kubectl exec. The file holds the effective value (the variable wins
// over the mounted file), and a checkout, which has no .code.sha256, gets no such file.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { NODE, QUERY_DIR, STOCK_ROOT, tmpdir } from "./helpers.mjs";

// Copies src/ as the server Job unpacks it (with .code.sha256 beside it unless `checkout`), runs serve from there with
// build.token.source `mounted` (none when not given) in the code ConfigMap's mount and the extra environment `env`, and
// resolves the names in the code directory and its .build.token.source (null: none) once the server listens.
async function serve({ mounted, env = {}, checkout = false }) {
  const code = tmpdir("cgq-report-code.");
  fs.cpSync(path.join(QUERY_DIR, "src"), path.join(code, "src"), { recursive: true });
  if (!checkout) fs.writeFileSync(path.join(code, ".code.sha256"), "f".repeat(64));
  const archive = tmpdir("cgq-report-archive.");
  if (mounted !== undefined) fs.writeFileSync(path.join(archive, "build.token.source"), mounted);
  const child = spawn(NODE, [path.join(code, "src", "main.mjs"), "serve"], {
    env: {
      PATH: process.env.PATH,
      HOME: tmpdir("cgq-report-home."),
      CODEGRAPH_QUERY_LISTEN: "127.0.0.1:0",
      CODEGRAPH_QUERY_DATA: tmpdir("cgq-report-data."),
      CODEGRAPH_QUERY_ENGINE_ROOT: STOCK_ROOT,
      CODEGRAPH_QUERY_BUCKETS: "off",
      CODEGRAPH_QUERY_KUBE_AUTH: "none",
      CODEGRAPH_QUERY_KUBE_API: "http://127.0.0.1:9",
      CODEGRAPH_QUERY_GIT_BASE: "http://127.0.0.1:9",
      CODEGRAPH_QUERY_PUBLIC_REPOS: "off",
      CODEGRAPH_QUERY_CODE_ARCHIVE: archive,
      ...env,
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let out = "";
  child.stdout.on("data", (c) => (out += c));
  child.stderr.on("data", (c) => (out += c));
  const exited = new Promise((resolve) => child.on("close", resolve));
  try {
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`no listening line: ${out}`)), 20_000);
      const seen = () => {
        if (!out.includes('"listening"')) return;
        clearTimeout(timer);
        resolve();
      };
      child.stdout.on("data", seen);
      child.on("close", () => reject(new Error(`the server exited: ${out}`)));
    });
    const file = path.join(code, ".build.token.source");
    return {
      names: fs.readdirSync(code).sort(),
      report: fs.existsSync(file) ? fs.readFileSync(file, "utf8") : null,
    };
  } finally {
    child.kill("SIGTERM");
    await exited;
  }
}

test("the running server reports the build token source it loaded in .build.token.source beside .code.sha256", async () => {
  const [mountedEnv, variableWins, noFile, checkout] = await Promise.all([
    serve({ mounted: "env" }),
    serve({ mounted: "env", env: { CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE: "secret" } }),
    serve({}),
    serve({ mounted: "env", checkout: true }),
  ]);
  assert.equal(
    mountedEnv.report,
    "env\n",
    "a server that loaded env from the mount does not report env"
  );
  assert.deepEqual(
    mountedEnv.names,
    [".build.token.source", ".code.sha256", "src"],
    "the code directory holds another file than the report"
  );
  assert.equal(
    variableWins.report,
    "secret\n",
    "the report is not the effective source (the variable wins over the mount)"
  );
  assert.equal(
    noFile.report,
    "secret\n",
    "a server with no build.token.source does not report secret"
  );
  assert.equal(
    checkout.report,
    null,
    "a server run from a checkout (no .code.sha256) wrote a report"
  );
});
