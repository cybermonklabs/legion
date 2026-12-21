import { expect, test } from "bun:test";
import { createServer } from "node:net";
import { fileURLToPath } from "node:url";
import { withoutHarnessPort } from "../harness-ports";
import { rowLimit, runBounded } from "./bounded-subprocess";

const fakeGithub = fileURLToPath(new URL("../fake-github.ts", import.meta.url));

/** The GitHub link's authorization as a browser follows it from Dispatch's redirect, from a child
 *  that boots the fake on `env`'s port. The child prints `REFUSED <why>` when the fake refuses to
 *  start. Otherwise another program then tries to take the fake's port at [::1], answering
 *  whatever connects with bytes that are no HTTP, as a program of another tenant of the machine
 *  can, and the child prints whether it could; then it follows the authorization at both
 *  addresses of `localhost`, [::1] first as a browser does, and prints each status and title. */
function followLinkRedirect(env: Record<string, string>) {
  return runBounded({
    argv: [
      process.execPath,
      "--eval",
      `let port = "";
const log = console.log;
console.log = (line) => {
  const match = /fake github listener on 127\\.0\\.0\\.1:(\\d+)/.exec(String(line));
  if (match) port = match[1];
  log(line);
};
// Static import would boot the side-effectful listener before its ready-line capture is installed.
try {
  await import(${JSON.stringify(fakeGithub)});
} catch (error) {
  log("REFUSED " + error.message);
  process.exit(0);
}
const { createServer } = await import("node:net");
const other = createServer((socket) => socket.end("not http\\r\\n"));
const taken = await new Promise((resolve) => {
  other.once("error", (error) => resolve(error.code));
  other.listen(Number(port), "::1", () => resolve("taken"));
});
log("[::1] for another program: " + taken);
for (const host of ["[::1]", "127.0.0.1"]) {
  try {
    const answer = await fetch("http://" + host + ":" + port + "/login/oauth/authorize?client_id=Iv1.e2efake", { signal: AbortSignal.timeout(5000) });
    const title = /<h1>([^<]*)<\\/h1>/.exec(await answer.text())?.[1];
    log(host + " " + answer.status + " " + title);
  } catch (error) {
    log(host + " failed " + error.message);
  }
}
process.exit(0);`,
    ],
    bound: "short",
    env: { ...withoutHarnessPort("fakeGithub"), ...env },
    from: import.meta.url,
  });
}

test(
  "the fake GitHub answers the link's authorization at both addresses of localhost",
  async () => {
    const run = await followLinkRedirect({});
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("[::1] for another program: EADDRINUSE");
    expect(run.stdout).toContain("[::1] 404 Not Found");
    expect(run.stdout).toContain("127.0.0.1 404 Not Found");
  },
  rowLimit("short")
);

test(
  "the fake GitHub refuses a port another program holds at [::1], where the link's authorization would land",
  async () => {
    const holder = createServer((socket) => socket.end("not http\r\n"));
    const listening = Promise.withResolvers<void>();
    holder.once("error", listening.reject);
    holder.listen(0, "::1", listening.resolve);
    await listening.promise;
    const address = holder.address();
    if (address === null || typeof address === "string") throw new Error("the holder has no port");
    try {
      const run = await followLinkRedirect({ FAKE_GITHUB_PORT: String(address.port) });
      expect(run.code, run.stderr).toBe(0);
      expect(run.stdout).toContain(`REFUSED [::1]:${address.port}`);
    } finally {
      const closed = Promise.withResolvers<void>();
      holder.close(() => closed.resolve());
      await closed.promise;
    }
  },
  rowLimit("short")
);

// One bounded child owns the fake and exits with it; no browser or Dispatch stack is started.
test(
  "GitHub attribution reads page commits and return complete consistent pull requests",
  async () => {
    const run = await runBounded({
      argv: [
        process.execPath,
        "--eval",
        `import { strict as assert } from "node:assert";
let origin = "";
const log = console.log;
console.log = (line) => {
  const match = /fake github listener on (127\\.0\\.0\\.1:\\d+)/.exec(String(line));
  if (match) origin = "http://" + match[1];
  log(line);
};
// Static import would boot the side-effectful listener before its ready-line capture is installed.
await import(${JSON.stringify(fakeGithub)});
assert.ok(origin, "fake GitHub did not report its address");
const sha = "1".repeat(40);
const date = "2026-01-02T03:04:05Z";
const messages = Array.from({length: 101}, (_, i) => "Commit " + i + "\\n\\nDispatch: PROOF-1");
const seed = {"acme/widgets": {
  installation_id: 1, contents: "read", actions: "read", pull_requests: "read",
  commit_pulls: {[sha]: [7]},
  check_runs: {[sha]: [
    {app_id: null, check_suite_id: 1, conclusion: null, id: 1, name: "no-app", status: "queued"},
    {check_suite_id: 2, conclusion: null, id: 2, name: "actions", status: "queued"}
  ]},
  pulls: {
    7: {head_sha: sha, head_repo: "acme/widgets", head_ref: "work/neutral", base_ref: "main",
      state: "closed", merged: true, title: "A change", body: "Dispatch: PROOF-1",
      author: "octocat", labels: ["non-task"], created_at: date, updated_at: date,
      merged_at: date, merge_commit_sha: sha, messages},
    8: {head_sha: sha, state: "open", title: "No commit messages"}
  }
}};
assert.equal((await fetch(origin + "/__fixture/repos", {
  method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(seed)
})).status, 200);
const get = async (path) => {
  const response = await fetch(origin + path);
  assert.equal(response.status, 200, path);
  return response.json();
};
const pull = await get("/repos/acme/widgets/pulls/7");
assert.equal(pull.html_url, "https://github.com/acme/widgets/pull/7");
assert.deepEqual(pull.user, {login: "octocat"});
assert.deepEqual(pull.labels, [{name: "non-task"}]);
assert.equal(pull.body, "Dispatch: PROOF-1");
for (const field of ["created_at", "updated_at", "merged_at"]) assert.equal(pull[field], date);
assert.equal(pull.merge_commit_sha, sha);
assert.deepEqual(await get("/repos/acme/widgets/commits/" + sha + "/pulls"), [pull]);
const first = await get("/repos/acme/widgets/pulls/7/commits?per_page=100&page=1");
const last = await get("/repos/acme/widgets/pulls/7/commits?per_page=100&page=2");
assert.equal(first.length, 100);
assert.equal(last.length, 1);
assert.deepEqual([...first, ...last].map((c) => c.commit.message), messages);
assert.equal(first[0].commit.author.date, date);
assert.match(first[0].sha, /^[a-f0-9]{40}$/);
assert.notEqual(first[0].sha, last[0].sha);
assert.deepEqual(await get("/repos/acme/widgets/pulls/7/commits?per_page=1"), [first[0]]);
assert.deepEqual(await get("/repos/acme/widgets/pulls/8/commits"), []);
assert.equal((await fetch(origin + "/repos/acme/widgets/pulls/999/commits")).status, 404);
assert.equal((await fetch(origin + "/repos/acme/widgets/pulls/999")).status, 500);
const counters = await get("/__fixture/requests");
assert.equal(counters.paths["/repos/acme/widgets/pulls/7/commits"], 3);
assert.deepEqual(counters.check_runs, {});
await fetch(origin + "/__fixture/repos", {method: "PUT", body: JSON.stringify(seed)});
assert.deepEqual((await get("/__fixture/requests")).paths, {});
const putFixture = (path, body) => fetch(origin + path, {
  method: "PUT", body: JSON.stringify(body)
});
const failedPath = "/repos/acme/widgets/pulls/7";
await putFixture("/__fixture/faults", [
  {route: "pull", key: "acme/widgets#7", count: 1, status: 503}
]);
assert.equal((await fetch(origin + failedPath)).status, 503);
assert.equal((await get("/__fixture/requests")).paths[failedPath], 1,
  "a faulted request must count by pathname");
await putFixture("/__fixture/requests", {});
await putFixture("/__fixture/gate", {installation: 1, route: "pull_commits", status: 403});
const gated = {headers: {Authorization: "Bearer ghs_fake_1"}};
const firedPath = "/repos/acme/widgets/pulls/7/commits";
assert.equal((await fetch(origin + firedPath, gated)).status, 403);
const heldPath = "/repos/acme/widgets/pulls/8";
const held = fetch(origin + heldPath, gated);
let during;
// Read the fake's own arrival log while the held response cannot finish yet.
do {
  during = await get("/__fixture/requests");
} while (!during.log.some((entry) => entry.gate === "held"));
assert.equal(during.paths[firedPath], 1, "the request firing the gate must count");
assert.equal(during.paths[heldPath], 1, "a held request must count before release");
assert.equal((await fetch(origin + "/__fixture/gate/release", {method: "POST"})).status, 200);
assert.equal((await held).status, 200);
await get("/healthz");
const after = await get("/__fixture/requests");
assert.equal(after.paths[heldPath], 1, "releasing a request must not count it twice");
assert.equal(after.paths["/healthz"], 1);
assert.ok(Object.keys(after.paths).every((path) => !path.startsWith("/__fixture/")));
await putFixture("/__fixture/requests", {});
assert.deepEqual((await get("/__fixture/requests")).paths, {});
// The badge's browser rows take what they cover from these two answers.
const checkRuns = (await get("/repos/acme/widgets/commits/" + sha + "/check-runs")).check_runs;
assert.deepEqual(checkRuns.map((run) => [run.name, run.app]),
  [["no-app", null], ["actions", {id: 15368, slug: "github-actions"}]]);
console.log("PASS complete pull, commit-pulls, paginated messages, first-commit date, empty known PR, unseeded errors and counters, check-run Apps");
process.exit(0);`,
      ],
      bound: "short",
      env: withoutHarnessPort("fakeGithub"),
      from: import.meta.url,
    });
    console.log(run.stdout);
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("PASS complete pull, commit-pulls, paginated messages");
  },
  rowLimit("short")
);
