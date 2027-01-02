// codegraph-query ask, the small client: the caller's token from `git credential fill` for the repository, one POST
// /v1/query, the service's JSON printed as it came (never the token), and an exit status by state.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { after, before, test } from "node:test";
import { ENTRY, NODE, tmpdir } from "./helpers.mjs";

const TOKEN = "ghs_ask_token_3c9d";
let server;
let base;
const seen = [];
let replies = [];

function ask(args, extraEnv = {}) {
  const home = tmpdir("cgq-ask-home.");
  const credLog = path.join(home, "credential-input");
  const env = {
    PATH: process.env.PATH,
    HOME: home,
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_COUNT: "2",
    GIT_CONFIG_KEY_0: "credential.helper",
    GIT_CONFIG_VALUE_0: `!f() { test "$1" = get || exit 0; cat > '${credLog}'; echo username=x-access-token; echo password=${TOKEN}; }; f`,
    // So that git hands the helper the path that ask names (by default git keeps only the host).
    GIT_CONFIG_KEY_1: "credential.useHttpPath",
    GIT_CONFIG_VALUE_1: "true",
    CODEGRAPH_QUERY_ASK_POLL_MS: "50",
    ...extraEnv,
  };
  return new Promise((resolve) => {
    const child = spawn(NODE, [ENTRY, "ask", ...args], { env, stdio: ["ignore", "pipe", "pipe"] });
    const out = [];
    const err = [];
    child.stdout.on("data", (c) => out.push(c));
    child.stderr.on("data", (c) => err.push(c));
    child.on("close", (code) => {
      const credential = fs.existsSync(credLog) ? fs.readFileSync(credLog, "utf8") : null;
      resolve({
        code,
        stdout: Buffer.concat(out).toString("utf8"),
        stderr: Buffer.concat(err).toString("utf8"),
        credential,
      });
    });
  });
}

before(async () => {
  server = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      seen.push({
        method: req.method,
        url: req.url,
        auth: req.headers.authorization,
        body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
      });
      const [status, body] = replies.length > 1 ? replies.shift() : replies[0];
      res.writeHead(status, { "Content-Type": "application/json" });
      res.end(body);
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  base = `http://127.0.0.1:${server.address().port}`;
});

after(() => new Promise((resolve) => server.close(resolve)));

test("sends the caller's credential for the repository and prints the service's JSON as it came; answered exits 0", async () => {
  const body =
    '{"state":"answered","commit":"' +
    "a".repeat(40) +
    '","exitCode":0,"stdout":"x\\n","stderr":""}';
  replies = [[200, body]];
  seen.length = 0;
  const r = await ask([
    "--repo",
    "cybermonklabs/legion",
    "--ref",
    "pr:7",
    "--url",
    base,
    "--",
    "callers",
    "Foo",
    "--limit",
    "20",
  ]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(r.stdout, `${body}\n`);
  assert.equal(seen.length, 1);
  assert.equal(seen[0].method, "POST");
  assert.equal(seen[0].url, "/v1/query");
  assert.equal(seen[0].auth, `Bearer ${TOKEN}`);
  assert.deepEqual(seen[0].body, {
    repo: "github.com/cybermonklabs/legion",
    ref: "pr:7",
    argv: ["callers", "Foo", "--limit", "20"],
  });
  assert.match(
    r.credential,
    /^protocol=https\nhost=github\.com\npath=cybermonklabs\/legion\.git\n/
  );
  assert.ok(!(r.stdout + r.stderr).includes(TOKEN), "the token is never printed");
});

test("preparing exits 2; a refusal exits 1 and names the HTTP status on stderr", async () => {
  replies = [[202, '{"state":"preparing","etaSeconds":60}']];
  assert.equal(
    (await ask(["--repo", "github.com/cybermonklabs/legion", "--url", base, "--", "files"])).code,
    2
  );
  replies = [[403, '{"state":"refused","reason":"no"}']];
  const refused = await ask(["--repo", "cybermonklabs/legion", "--url", base, "--", "files"]);
  assert.equal(refused.code, 1);
  assert.match(refused.stderr, /HTTP 403/);
  assert.equal(seen.at(-1).body.ref, "", "no --ref asks for the default branch");
});

test("--wait asks again while the service prepares, until it answers", async () => {
  replies = [
    [202, '{"state":"preparing","etaSeconds":1}'],
    [202, '{"state":"preparing","etaSeconds":1}'],
    [200, '{"state":"answered","exitCode":0,"stdout":"","stderr":""}'],
  ];
  seen.length = 0;
  const r = await ask([
    "--repo",
    "cybermonklabs/legion",
    "--url",
    base,
    "--wait",
    "30",
    "--",
    "files",
  ]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(seen.length, 3);
  assert.match(r.stdout, /"answered"/);
});

test("with no credential the request goes without one; CODEGRAPH_QUERY_URL names the service", async () => {
  replies = [[401, '{"state":"refused","reason":"no credential"}']];
  seen.length = 0;
  const r = await ask(["--repo", "cybermonklabs/legion", "--", "files"], {
    GIT_CONFIG_COUNT: "0",
    CODEGRAPH_QUERY_URL: base,
  });
  assert.equal(r.code, 1);
  assert.equal(seen[0].auth, undefined);
});

test("bad arguments exit 2 with a usage line", async () => {
  const r = await ask(["--", "files"]);
  assert.equal(r.code, 2);
  assert.match(r.stderr, /--repo/);
});
