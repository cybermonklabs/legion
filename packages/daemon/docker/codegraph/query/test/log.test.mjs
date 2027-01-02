// The service's log lines hold repository, commit, action, states, exit codes, byte counts and times only (rulings 102,
// 145): a field outside that list, or a value of the wrong shape, never reaches the line.
import assert from "node:assert/strict";
import { test } from "node:test";
import { createLogger } from "../src/log.mjs";

function capture() {
  const lines = [];
  return { lines, log: createLogger((line) => lines.push(line)) };
}

test("writes one JSON line with a time and the allowed fields", () => {
  const { lines, log } = capture();
  log({
    event: "query",
    repositoryId: 1146927990,
    commit: "a".repeat(40),
    action: "callers",
    status: 200,
    exitCode: 0,
    bytes: 12,
    ms: 5,
  });
  assert.equal(lines.length, 1);
  assert.ok(lines[0].endsWith("\n"));
  const row = JSON.parse(lines[0]);
  assert.match(row.t, /^\d{4}-\d\d-\d\dT/);
  assert.deepEqual(
    { ...row, t: undefined },
    {
      t: undefined,
      event: "query",
      repositoryId: 1146927990,
      commit: "a".repeat(40),
      action: "callers",
      status: 200,
      exitCode: 0,
      bytes: 12,
      ms: 5,
    }
  );
});

test("drops fields outside the list: a token, a query text, a path", () => {
  const { lines, log } = capture();
  log({
    event: "query",
    token: "ghs_secret",
    query: "SecretSymbol",
    path: "/data/trees/1/x",
    argv: ["query", "SecretSymbol"],
  });
  assert.doesNotMatch(lines[0], /ghs_secret|SecretSymbol|\/data\/trees/);
});

test("drops a value of the wrong shape in an allowed field", () => {
  const { lines, log } = capture();
  log({
    event: "query",
    commit: "SecretSymbol",
    action: "SecretSymbol",
    state: "Secret Symbol /x",
    reason: "the file /data/x",
  });
  assert.doesNotMatch(lines[0], /SecretSymbol|Secret Symbol|\/data/);
});

test("a refused base logs the name of the refused entry field, and only a name from the fixed list", () => {
  const { lines, log } = capture();
  log({ event: "bucket", state: "refused", field: "database.objectGeneration" });
  log({ event: "bucket", state: "refused", field: "raw.sha256" });
  log({ event: "bucket", state: "refused", field: "/data/bases/1/SecretSymbol" });
  assert.equal(JSON.parse(lines[0]).field, "database.objectGeneration");
  assert.equal(JSON.parse(lines[1]).field, "raw.sha256");
  assert.equal(JSON.parse(lines[2]).field, undefined);
});

test("a ready line names the base's object generation and SHA-256", () => {
  const { lines, log } = capture();
  log({
    event: "ready",
    source: "bucket",
    objectGeneration: 1735776000123456,
    sha256: "f".repeat(64),
  });
  log({ event: "ready", objectGeneration: "12; rm", sha256: "SecretSymbol" });
  assert.equal(JSON.parse(lines[0]).objectGeneration, 1735776000123456);
  assert.equal(JSON.parse(lines[0]).sha256, "f".repeat(64));
  assert.doesNotMatch(lines[1], /SecretSymbol|rm/);
});
