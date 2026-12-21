import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { withoutHarnessPort } from "../harness-ports";
import { rowLimit, runBounded } from "./bounded-subprocess";

const fakeModule = fileURLToPath(new URL("../fake-github.ts", import.meta.url));

/** The source one bounded child evaluates: it boots the fake, sets `origin` to the address the
 *  fake reports, and then runs `body`, whose last line exits. */
function againstFake(body: string): string {
  return `import { strict as assert } from "node:assert";
let origin = "";
const log = console.log;
console.log = (line) => {
  const match = /fake github listener on (127\\.0\\.0\\.1:\\d+)/.exec(String(line));
  if (match) origin = "http://" + match[1];
  log(line);
};
// Static import would boot the side-effectful listener before its ready-line capture is installed.
await import(${JSON.stringify(fakeModule)});
assert.ok(origin, "fake GitHub did not report its address");
${body}`;
}

// One bounded child owns the fake and exits with it; no browser or Dispatch stack is started.
test(
  "GitHub attribution reads page commits and return complete consistent pull requests",
  async () => {
    const run = await runBounded({
      argv: [
        process.execPath,
        "--eval",
        againstFake(`const sha = "1".repeat(40);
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
process.exit(0);`),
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

// A fork's commit read names the parent's pull request whose head it is, answered as in the
// parent, and the parent, which the App is not installed on, answers its pull request to the
// fork's installation token while it is public and hides it once it is private. The fork's own
// read names the parent as GitHub's `parent` does, which Dispatch reads before it takes a pull
// request of another repository as the parent's.
test(
  "a fork's commit names its parent's pull request, which another installation's token reads",
  async () => {
    const run = await runBounded({
      argv: [
        process.execPath,
        "--eval",
        againstFake(`const head = "2".repeat(40);
const seed = (visibility) => ({
  "acme/fork": {
    installation_id: 1, contents: "read", pull_requests: "read", visibility: "PUBLIC",
    commit_pulls: {[head]: ["acme-upstream/widgets#7"]}, parent: "acme-upstream/widgets"
  },
  "acme-upstream/widgets": {
    installation_id: 2, contents: "read", pull_requests: "read", installation_missing: true,
    visibility,
    pulls: {7: {head_sha: head, head_repo: "acme/fork", head_ref: "PPR-1-popup", base_ref: "main",
      state: "open", title: "Fix the popup"}}
  }
});
const put = async (body) => assert.equal((await fetch(origin + "/__fixture/repos", {
  method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)
})).status, 200);
const asFork = {headers: {Authorization: "Bearer ghs_fake_1"}};
await put(seed("PUBLIC"));
const named = await fetch(origin + "/repos/acme/fork/commits/" + head + "/pulls", asFork);
assert.equal(named.status, 200);
const pulls = await named.json();
assert.deepEqual(
  pulls.map((pull) => [pull.number, pull.base.repo.full_name, pull.head.repo.full_name, pull.html_url]),
  [[7, "acme-upstream/widgets", "acme/fork", "https://github.com/acme-upstream/widgets/pull/7"]]
);
assert.equal((await fetch(origin + "/repos/acme/fork/commits/" + head, asFork)).status, 422,
  "a commit only another repository's pull request names is no commit the fork is seeded with");
const read = await fetch(origin + "/repos/acme-upstream/widgets/pulls/7", asFork);
assert.equal(read.status, 200, "the public parent answers the fork's installation token");
assert.deepEqual(await read.json(), pulls[0]);
const fork = await (await fetch(origin + "/repos/acme/fork", asFork)).json();
assert.deepEqual([fork.fork, fork.parent?.full_name], [true, "acme-upstream/widgets"],
  "the fork's read names the repository it is a fork of");
const answered = (await (await fetch(origin + "/__fixture/requests")).json()).log;
assert.deepEqual(
  answered.filter((entry) => entry.route === "pull")
    .map((entry) => [entry.key, entry.installation, entry.status]),
  [["acme-upstream/widgets#7", 1, 200]],
  "the request log names the installation the token names"
);
await put(seed("PRIVATE"));
assert.equal((await fetch(origin + "/repos/acme-upstream/widgets/pulls/7", asFork)).status, 404,
  "a private parent hides its pull request from another installation's token");
assert.equal((await fetch(origin + "/repos/acme-upstream/widgets/pulls/7/commits", asFork)).status,
  404, "and its commits");
console.log("PASS parent pull named by the fork's commit, read with the fork's token while public, hidden once private");
process.exit(0);`),
      ],
      bound: "short",
      env: withoutHarnessPort("fakeGithub"),
      from: import.meta.url,
    });
    console.log(run.stdout);
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("PASS parent pull named by the fork's commit");
  },
  rowLimit("short")
);
