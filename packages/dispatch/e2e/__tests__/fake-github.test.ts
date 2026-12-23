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
await import(${JSON.stringify(fakeGithub)});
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

// The results read's commit-pulls answer names each pull request's base repository, the repository
// read says whether it is a fork, and a commit GitHub no longer holds answers 422 on both commit
// routes, which still count it.
test(
  "a pull request names its base repository, a fork says so, and a gone commit answers 422",
  async () => {
    const run = await runBounded({
      argv: [
        process.execPath,
        "--eval",
        againstFake(`const sha = "7".repeat(40);
const gone = "9".repeat(40);
// The gone commit is also a bare commit the repository held, so the 422 comes from gone_commits.
const seed = {
  "acme/widgets": {
    installation_id: 1, contents: "read", pull_requests: "read",
    commit_pulls: {[sha]: [5, 6]},
    commits: [gone],
    gone_commits: [gone],
    pulls: {
      5: {head_sha: "5".repeat(40), state: "open", title: "Its own repository's"},
      6: {head_sha: "6".repeat(40), state: "open", title: "Another repository's", base_repo: "upstream/widgets"}
    }
  },
  "acme/forked": {installation_id: 1, contents: "read", pull_requests: "read", fork: true}
};
assert.equal((await fetch(origin + "/__fixture/repos", {
  method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(seed)
})).status, 200);
// The repository read answers only a credential, so it is read as the App's installation reads it.
const get = async (path, init) => {
  const response = await fetch(origin + path, init);
  assert.equal(response.status, 200, path);
  return response.json();
};
const installation = {headers: {Authorization: "Bearer ghs_fake_1"}};
const pulls = await get("/repos/acme/widgets/commits/" + sha + "/pulls");
assert.deepEqual(pulls.map((pull) => [pull.number, pull.base.repo.full_name]),
  [[5, "acme/widgets"], [6, "upstream/widgets"]]);
assert.equal((await get("/repos/acme/forked", installation)).fork, true);
assert.equal((await get("/repos/acme/widgets", installation)).fork, false);
for (const path of ["/commits/" + gone + "/pulls", "/commits/" + gone]) {
  const response = await fetch(origin + "/repos/acme/widgets" + path);
  assert.equal(response.status, 422, path);
  assert.deepEqual(await response.json(), {message: "No commit found for SHA: " + gone}, path);
}
const counters = await get("/__fixture/requests");
assert.equal(counters.routes.commit_pulls["acme/widgets@" + gone].requests, 1);
console.log("PASS base repositories, a fork, and a gone commit's 422 on both commit routes, counted");
process.exit(0);`),
      ],
      bound: "short",
      env: withoutHarnessPort("fakeGithub"),
      from: import.meta.url,
    });
    console.log(run.stdout);
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("PASS base repositories, a fork, and a gone commit's 422");
  },
  rowLimit("short")
);

// The CI reconcile's head read lists a commit's check runs and then its check suites: a run
// answers the commit asked and its pull requests as GitHub's minimal pull request, with a base
// repository, and a suite answers its head branch and its pull requests the same way, a parent
// repository's among them, each read counted by commit.
test(
  "the check-suites read answers a seeded suite and counts it by commit",
  async () => {
    const module = fileURLToPath(new URL("../fake-github.ts", import.meta.url));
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
await import(${JSON.stringify(module)});
assert.ok(origin, "fake GitHub did not report its address");
const sha = "5".repeat(40);
const bare = "6".repeat(40);
const seed = {"acme/widgets": {
  installation_id: 1, contents: "read", pull_requests: "read",
  check_runs: {
    [sha]: [{id: 1, name: "ci-ok", status: "completed", conclusion: "success", check_suite_id: 11, pull_requests: [5]}],
    [bare]: [{id: 2, name: "ci-ok", status: "completed", conclusion: "success", check_suite_id: 12}]
  },
  check_suites: {[sha]: [
    {id: 11, status: "completed", conclusion: "success", head_branch: "refs/pull/5/head"},
    {id: 13, status: "completed", conclusion: "success", app_id: 777, pull_requests: [6], pull_requests_base: "upstream/widgets"}
  ]}
}};
assert.equal((await fetch(origin + "/__fixture/repos", {
  method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(seed)
})).status, 200);
const get = async (path) => {
  const response = await fetch(origin + path);
  assert.equal(response.status, 200, path);
  return response.json();
};
const runs = await get("/repos/acme/widgets/commits/" + sha + "/check-runs");
assert.equal(runs.check_runs[0].head_sha, sha);
assert.equal(runs.check_runs[0].pull_requests[0].number, 5);
assert.match(runs.check_runs[0].pull_requests[0].base.repo.url, /\\/repos\\/acme\\/widgets$/);
const unlisted = await get("/repos/acme/widgets/commits/" + bare + "/check-runs");
assert.deepEqual(unlisted.check_runs[0].pull_requests, []);
const suites = await get("/repos/acme/widgets/commits/" + sha + "/check-suites");
assert.equal(suites.total_count, 2);
assert.equal(suites.check_suites[0].head_branch, "refs/pull/5/head");
assert.equal(suites.check_suites[0].head_sha, sha);
assert.deepEqual(suites.check_suites[0].pull_requests, []);
assert.equal(suites.check_suites[0].repository.full_name, "acme/widgets");
assert.equal(suites.check_suites[0].app.id, 15368);
assert.equal(suites.check_suites[0].app.slug, "github-actions");
assert.equal(suites.check_suites[1].app.id, 777);
assert.equal(suites.check_suites[1].app.slug, "app-777");
assert.equal(suites.check_suites[1].head_branch, null);
assert.match(suites.check_suites[1].pull_requests[0].base.repo.url, /\\/repos\\/upstream\\/widgets$/);
assert.equal(suites.check_suites[1].pull_requests[0].number, 6);
assert.deepEqual((await get("/repos/acme/widgets/commits/" + bare + "/check-suites")).check_suites, []);
assert.equal((await fetch(origin + "/repos/acme/gadgets/commits/" + sha + "/check-suites")).status, 404);
const counters = await get("/__fixture/requests");
assert.equal(counters.routes.check_suites["acme/widgets@" + sha].requests, 1);
assert.equal(counters.routes.check_suites["acme/widgets@" + bare].requests, 1);
console.log("PASS check-suites read, run commits and listed pull requests, counted by commit");
process.exit(0);`,
      ],
      bound: "short",
      env: withoutHarnessPort("fakeGithub"),
      from: import.meta.url,
    });
    console.log(run.stdout);
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("PASS check-suites read, run commits and listed pull requests");
  },
  rowLimit("short")
);
