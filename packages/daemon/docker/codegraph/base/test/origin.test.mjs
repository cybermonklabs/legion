// Rows for the repository identity: origin normalization, the list lookup and the classify command's exit codes.
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { findSource, normalizeOrigin } from "../lib/origin.mjs";
import { env, git, LISTED, repo, run, tmpdir, write } from "./helpers.mjs";

test("normalizes every origin form Git accepts to host/owner/name", () => {
  const cases = [
    ["https://github.com/cybermonklabs/legion.git", "github.com/cybermonklabs/legion"],
    ["https://github.com/cybermonklabs/legion", "github.com/cybermonklabs/legion"],
    ["https://github.com/cybermonklabs/legion.git/", "github.com/cybermonklabs/legion"],
    [
      "https://x-access-token:secret@github.com/cybermonklabs/legion.git",
      "github.com/cybermonklabs/legion",
    ],
    ["HTTPS://GitHub.COM/cybermonklabs/legion", "github.com/cybermonklabs/legion"],
    ["git@github.com:cybermonklabs/legion.git", "github.com/cybermonklabs/legion"],
    ["github.com:cybermonklabs/legion", "github.com/cybermonklabs/legion"],
    ["ssh://git@github.com/cybermonklabs/legion.git", "github.com/cybermonklabs/legion"],
    ["ssh://git@github.com:22/cybermonklabs/legion", "github.com/cybermonklabs/legion"],
    ["ssh://git@ssh.github.com:443/cybermonklabs/legion.git", "github.com/cybermonklabs/legion"],
    ["git://github.com/theorem-labs/agent-infra", "github.com/theorem-labs/agent-infra"],
    ["https://gitlab.example.com:8443/team/tool.git", "gitlab.example.com/team/tool"],
  ];
  for (const [origin, want] of cases) assert.equal(normalizeOrigin(origin), want, origin);
});

test("gives no identity to a path, a file URL or a URL that does not name owner/name", () => {
  for (const origin of [
    "/work/src/legion",
    "../legion",
    "file:///work/src/legion",
    "https://github.com/cybermonklabs",
    "https://gitlab.example.com/group/sub/tool",
    "",
    "origin",
  ]) {
    assert.equal(normalizeOrigin(origin), null, origin);
  }
});

test("finds a GitHub repository in the list whatever the case of its owner and name", () => {
  assert.equal(findSource(LISTED, "github.com/CyberMonkLabs/Legion")?.repositoryId, 1146927990);
  assert.equal(findSource(LISTED, "github.com/theorem-labs/agent-infra")?.repositoryId, 1418087578);
  assert.equal(findSource(LISTED, "github.com/theorem-labs/other"), null);
  assert.equal(findSource(LISTED, "gitlab.example.com/cybermonklabs/legion"), null);
});

test("classify says listed with exit 0 for a listed checkout, from a subdirectory too", () => {
  const { dir } = repo([{ "src/a.ts": "a\n" }]);
  const result = run(["classify", path.join(dir, "src")], env());
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.state, "listed");
  assert.equal(result.json.repo, "github.com/cybermonklabs/legion");
  assert.equal(result.json.repositoryId, 1146927990);
  assert.equal(result.json.defaultBranch, "main");
  assert.equal(result.json.root, dir);
  assert.equal(result.json.indexDir, path.join(dir, ".codegraph"));
});

test("classify reads the index directory from CODEGRAPH_DIR as CodeGraph does", () => {
  const { dir } = repo([{ "a.ts": "a\n" }]);
  const named = run(["classify", dir], env({ CODEGRAPH_DIR: ".codegraph-worktree-abc" }));
  assert.equal(named.json.indexDir, path.join(dir, ".codegraph-worktree-abc"));
  const invalid = run(["classify", dir], env({ CODEGRAPH_DIR: "../elsewhere" }));
  assert.equal(invalid.json.indexDir, path.join(dir, ".codegraph"));
});

test("classify uses the URL Git uses, after insteadOf, before the configured one", () => {
  const { dir } = repo([{ "a.ts": "a\n" }], { origin: "gh:cybermonklabs/legion" });
  assert.equal(
    run(["classify", dir], env()).code,
    10,
    "CONTROL: the configured URL alone names no repository"
  );
  git(dir, "config", "url.https://github.com/.insteadOf", "gh:");
  const result = run(["classify", dir], env());
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.repo, "github.com/cybermonklabs/legion");
});

test("classify says listed when the configured origin is listed and insteadOf rewrites it to a mirror", () => {
  const { dir } = repo([{ "a.ts": "a\n" }]);
  assert.equal(
    run(["classify", dir], env()).code,
    0,
    "CONTROL: the configured GitHub origin is listed"
  );
  // Git fetches from a mirror, a valid HTTPS URL of another host; the checkout is still one of legion.
  git(
    dir,
    "config",
    "url.https://mirror.example.com/cybermonklabs/.insteadOf",
    "https://github.com/cybermonklabs/"
  );
  assert.equal(
    git(dir, "ls-remote", "--get-url", "origin"),
    "https://mirror.example.com/cybermonklabs/legion.git",
    "CONTROL: Git's effective origin is the mirror"
  );
  const result = run(["classify", dir], env());
  assert.equal(
    result.code,
    0,
    `classify said ${result.stdout.trim()}, want listed by the configured origin`
  );
  assert.equal(result.json.repo, "github.com/cybermonklabs/legion");
  assert.equal(result.json.repositoryId, 1146927990);
});

test("classify says listed when the effective origin is listed and the configured one is not", () => {
  const { dir } = repo([{ "a.ts": "a\n" }], {
    origin: "https://mirror.example.com/cybermonklabs/legion.git",
  });
  assert.equal(
    run(["classify", dir], env()).code,
    10,
    "CONTROL: the configured mirror is not listed"
  );
  git(
    dir,
    "config",
    "url.https://github.com/cybermonklabs/.insteadOf",
    "https://mirror.example.com/cybermonklabs/"
  );
  const result = run(["classify", dir], env());
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.repo, "github.com/cybermonklabs/legion");
});

test("classify says unlisted with exit 10 for another repository, a checkout without origin and a plain directory", () => {
  const other = repo([{ "a.ts": "a\n" }], { origin: "https://github.com/someone/else.git" });
  assert.equal(run(["classify", other.dir], env()).code, 10);
  const bare = repo([{ "a.ts": "a\n" }], { origin: null });
  assert.equal(run(["classify", bare.dir], env()).code, 10);
  const plain = tmpdir();
  write(plain, { "a.ts": "a\n" });
  const result = run(["classify", plain], env());
  assert.equal(result.code, 10);
  assert.equal(result.json.state, "unlisted");
});

test("classify exits 2 for a directory that does not exist", () => {
  const result = run(["classify", "/nonexistent/codegraph-base-row"], env());
  assert.equal(result.code, 2);
});
