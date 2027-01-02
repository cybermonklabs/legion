// R18: a caller is answered only for a repository that its own GitHub credential can clone. The check is the caller's
// `git ls-remote` of the repository, which also resolves the ref, with the token in the environment only.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { createAccess, parseRef, repoUrl } from "../src/access.mjs";
import { runGit } from "../src/git.mjs";
import { closedBase, fakeGitHub, flakyProxy, git, tmpdir, upstream } from "./helpers.mjs";

const REPO = "github.com/cybermonklabs/legion";
let root;
let up;
let gh;
let home;

before(async () => {
  root = tmpdir("cgq-gh.");
  up = upstream(root);
  upstream(root, { owner: "theorem-labs", name: "agent-infra" });
  gh = await fakeGitHub(root, { ghs_reader: "*", ghs_legion_only: ["cybermonklabs/legion"] });
  home = tmpdir("cgq-home.");
});
after(() => gh.close());

function access(options = {}) {
  return createAccess({ gitBase: gh.base, home, ...options });
}

test("parseRef names the default branch, a pull request head, a commit and a branch", () => {
  assert.deepEqual(parseRef(undefined), { kind: "default" });
  assert.deepEqual(parseRef(""), { kind: "default" });
  assert.deepEqual(parseRef("pr:12"), { kind: "pr", number: 12, refName: "refs/pull/12/head" });
  assert.deepEqual(parseRef("A".repeat(40)), { kind: "commit", commit: "a".repeat(40) });
  assert.deepEqual(parseRef("feat/x"), { kind: "branch", refName: "refs/heads/feat/x" });
  for (const bad of [
    "pr:x",
    "pr:",
    "a..b",
    "-x",
    "a b",
    "x:y",
    "a\u0000b",
    "/x",
    "x/",
    "x.lock",
    5,
  ])
    assert.equal(parseRef(bad), null, String(bad));
});

test("resolves the default branch (by no ref and by its name), a branch, a pull request head and a commit with a token that may clone", async () => {
  const a = access();
  const { c3, feature, pr, c1 } = up.commits;
  const cases = [
    [undefined, { commit: c3, refKind: "default", refName: "refs/heads/main" }],
    ["main", { commit: c3, refKind: "default", refName: "refs/heads/main" }],
    ["feature", { commit: feature, refKind: "branch", refName: "refs/heads/feature" }],
    ["pr:1", { commit: pr, refKind: "pr", refName: "refs/pull/1/head" }],
    [c1, { commit: c1, refKind: "commit", refName: null }],
  ];
  for (const [ref, want] of cases) {
    const got = await a.check({ repo: REPO, token: "ghs_reader", ref });
    assert.equal(got.ok, true, JSON.stringify(got));
    assert.deepEqual({ commit: got.commit, refKind: got.refKind, refName: got.refName }, want);
  }
});

test("refuses with 403 a token that GitHub rejects and a token that may not clone the repository", async () => {
  const a = access();
  const rejected = await a.check({ repo: REPO, token: "ghs_unknown", ref: "" });
  assert.deepEqual({ ok: rejected.ok, status: rejected.status }, { ok: false, status: 403 });
  const narrow = await a.check({
    repo: "github.com/theorem-labs/agent-infra",
    token: "ghs_legion_only",
    ref: "",
  });
  assert.deepEqual({ ok: narrow.ok, status: narrow.status }, { ok: false, status: 403 });
  const allowed = await a.check({ repo: REPO, token: "ghs_legion_only", ref: "" });
  assert.equal(allowed.ok, true);
});

test("answers 404 for a branch or pull request that does not exist", async () => {
  const a = access();
  for (const ref of ["no-such-branch", "pr:999", "feat"]) {
    const got = await a.check({ repo: REPO, token: "ghs_reader", ref });
    assert.deepEqual({ ok: got.ok, status: got.status }, { ok: false, status: 404 }, ref);
  }
});

// The pkt-lines of a protocol v2 request body, as text ("0000" and "0001" as themselves).
function pktLines(buffer) {
  const lines = [];
  for (let i = 0; i + 4 <= buffer.length; ) {
    const n = Number.parseInt(buffer.subarray(i, i + 4).toString("latin1"), 16);
    if (!(n >= 4)) lines.push(buffer.subarray(i, i + 4).toString("latin1"));
    else
      lines.push(
        buffer
          .subarray(i + 4, i + n)
          .toString("utf8")
          .replace(/\n$/, "")
      );
    i += n >= 4 ? n : 4;
  }
  return lines;
}

// git ls-remote sends no ref-prefix for its patterns, so it downloads every ref of the repository (118,769 for legion,
// about 2 s from the cluster) and filters them itself. One check must ask GitHub for HEAD and the asked ref only.
test("one check is one protocol v2 ls-refs request that asks GitHub for HEAD and the requested ref only", async () => {
  for (const [ref, prefixes] of [
    ["", ["HEAD"]],
    ["feature", ["HEAD", "refs/heads/feature"]],
    ["pr:1", ["HEAD", "refs/pull/1/head"]],
    [up.commits.c1, ["HEAD"]],
  ]) {
    const n = gh.requests.length;
    const got = await access().check({ repo: REPO, token: "ghs_reader", ref });
    assert.equal(got.ok, true, `${ref}: ${got.reason}`);
    const sent = gh.requests.slice(n);
    assert.deepEqual(
      sent.map((r) => `${r.method} ${r.path} ${r.protocol}`),
      ["POST /cybermonklabs/legion.git/git-upload-pack version=2"],
      `${ref}: one v2 request`
    );
    const lines = pktLines(Buffer.concat(sent[0].body));
    assert.equal(lines[0], "command=ls-refs", ref);
    assert.deepEqual(
      lines
        .filter((l) => l.startsWith("ref-prefix "))
        .map((l) => l.slice(11))
        .sort(),
      prefixes,
      `${ref}: the ref prefixes asked`
    );
    assert.equal(sent[0].token, "ghs_reader");
  }
});

test("caches the decision for 300 s per token and repository, and reads a branch or the default ref at GitHub on every check", async () => {
  let clock = 1_000_000;
  const a = access({ now: () => clock });
  const count = () => gh.requests.length;
  await a.check({ repo: REPO, token: "ghs_reader", ref: "feature" });
  let n = count();
  git(up.bare, "update-ref", "refs/heads/feature", up.commits.c1);
  try {
    const moved = await a.check({ repo: REPO, token: "ghs_reader", ref: "feature" });
    assert.equal(
      moved.commit,
      up.commits.c1,
      "a ref that moved a moment ago resolves to its new head (c-r35 compares with GitHub's head at each request)"
    );
  } finally {
    git(up.bare, "update-ref", "refs/heads/feature", up.commits.feature);
  }
  assert.ok(count() > n, "the second check read the ref at GitHub");
  n = count();
  await a.check({ repo: REPO, token: "ghs_legion_only", ref: "feature" });
  assert.ok(count() > n, "another token is checked on its own");
  n = count();
  clock += 200_000;
  const denied = await a.check({ repo: REPO, token: "ghs_unknown", ref: "feature" });
  assert.equal(denied.status, 403);
  assert.ok(count() > n, "an unknown token is never answered from another token's decision");
  n = count();
  const cachedDeny = await a.check({ repo: REPO, token: "ghs_unknown", ref: "feature" });
  assert.equal(cachedDeny.status, 403);
  assert.equal(count(), n, "a refusal is cached too");
  const commit = up.commits.c1;
  await a.check({ repo: REPO, token: "ghs_reader", ref: commit });
  assert.equal(
    count(),
    n,
    "a commit ref within 300 s of the token's last check asks GitHub nothing"
  );
  clock += 301_000;
  await a.check({ repo: REPO, token: "ghs_reader", ref: commit });
  assert.ok(count() > n, "the decision is taken again after 300 s");
});

// /v1/status lists a repository by canClone: a check that GitHub did not answer (lsRefs "failed": a status other than
// 200, 401, 403 or 404, a closed connection, no reply within the timeout, no server) must not read as a refusal, and
// decides nothing for later calls (HostedLead's F12b).
test("canClone says allowed, refused or unchecked, and a check GitHub did not answer decides nothing", async () => {
  const proxy = await flakyProxy(gh.base);
  try {
    // The default timeout (30 s): a loaded pod can take seconds for an answered check. Only "hang" uses a short one.
    const a = access({ gitBase: proxy.base });
    for (const [how, label] of [
      [503, "a 503"],
      [500, "a 500"],
      ["close", "a connection closed with no reply"],
    ]) {
      proxy.setFail(() => how);
      assert.equal(await a.canClone({ repo: REPO, token: "ghs_reader" }), "unchecked", label);
    }
    proxy.setFail(() => "hang");
    assert.equal(
      await access({ gitBase: proxy.base, timeoutMs: 300 }).canClone({
        repo: REPO,
        token: "ghs_reader",
      }),
      "unchecked",
      "no reply within the timeout"
    );
    const nobody = access({ gitBase: await closedBase() });
    assert.equal(
      await nobody.canClone({ repo: REPO, token: "ghs_reader" }),
      "unchecked",
      "a refused connection"
    );
    proxy.setFail(() => "pass");
    assert.equal(await a.canClone({ repo: REPO, token: "ghs_reader" }), "allowed");
    assert.equal(await a.canClone({ repo: REPO, token: "ghs_unknown" }), "refused");
    assert.equal(
      await a.canClone({ repo: "github.com/theorem-labs/agent-infra", token: "ghs_legion_only" }),
      "refused"
    );
    // An empty repository: GitHub lists its refs for the token, with no HEAD.
    git(root, "init", "--quiet", "--bare", "cybermonklabs/empty.git");
    assert.equal(
      await a.canClone({ repo: "github.com/cybermonklabs/empty", token: "ghs_reader" }),
      "allowed",
      "an empty repository the token may clone"
    );
    // GitHub stops answering: each held decision still answers.
    proxy.setFail(() => 503);
    assert.equal(await a.canClone({ repo: REPO, token: "ghs_reader" }), "allowed", "held allow");
    assert.equal(await a.canClone({ repo: REPO, token: "ghs_unknown" }), "refused", "held refusal");
  } finally {
    await proxy.close();
  }
});

// The mirror fetches (trees.mjs) run git with the caller's token through runGit.
test("runGit passes the token to git in the environment only, with no prompt and no credential helper", async () => {
  const shimDir = tmpdir("cgq-shim.");
  const record = path.join(shimDir, "calls.log");
  const shim = path.join(shimDir, "git");
  fs.writeFileSync(
    shim,
    `#!/bin/sh\nprintf 'ARGV %s\\n' "$*" >> '${record}'\nenv | grep -E '^(GIT_|HOME=)' | sort >> '${record}'\nexec git "$@"\n`,
    { mode: 0o755 }
  );
  const got = await runGit(["ls-remote", repoUrl(gh.base, REPO), "refs/heads/feature"], {
    gitBinary: shim,
    home,
    token: "ghs_reader",
  });
  assert.equal(got.code, 0, got.stderr.toString());
  const log = fs.readFileSync(record, "utf8");
  const argvLines = log.split("\n").filter((l) => l.startsWith("ARGV "));
  assert.ok(argvLines.length >= 1);
  for (const line of argvLines) assert.doesNotMatch(line, /ghs_reader|Authorization|extraHeader/i);
  const basic = Buffer.from("x-access-token:ghs_reader").toString("base64");
  assert.match(log, new RegExp(`GIT_CONFIG_VALUE_\\d=Authorization: Basic ${basic}`));
  assert.match(log, /GIT_CONFIG_KEY_\d=http\.extraHeader/);
  assert.match(log, /^GIT_CONFIG_KEY_0=credential\.helper$/m);
  assert.match(log, /^GIT_CONFIG_VALUE_0=$/m);
  assert.match(log, /GIT_TERMINAL_PROMPT=0/);
  assert.match(log, /GIT_CONFIG_NOSYSTEM=1/);
  assert.match(log, /GIT_CONFIG_GLOBAL=\/dev\/null/);
  assert.match(log, new RegExp(`HOME=${home}`));
});
