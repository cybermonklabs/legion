// The service's log lines hold repository, commit, action, states, exit codes, byte counts and times only (rulings 102,
// 145): a field outside that list, or a value of the wrong shape, never reaches the line.
import assert from "node:assert/strict";
import http from "node:http";
import { test } from "node:test";
import { request } from "../src/http.mjs";
import { createLogger } from "../src/log.mjs";
import { closedBase } from "./helpers.mjs";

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

// A build's failed row says why (HostedLead's F12b): the error's class, and the HTTP status of the reply it reports or
// its code, never its message, which can name a URL, a path or a token.
test("errorFields gives an error's class and HTTP status or code, and the row holds none of its message", async () => {
  const { errorFields } = await import("../src/log.mjs");
  assert.equal(typeof errorFields, "function", "log.mjs exports errorFields");
  const { lines, log } = capture();
  const row = (error) => {
    log({ event: "build", state: "failed", ...errorFields(error) });
    const { t, ...rest } = JSON.parse(lines.at(-1));
    return rest;
  };
  const failed = { event: "build", state: "failed" };
  const planted = "ghs_secret https://kube.example/apis /data/trees/1";
  // A Kubernetes API reply of another status (kube.mjs).
  assert.deepEqual(
    row(Object.assign(new Error(`Kubernetes create Job: HTTP 500 ${planted}`), { status: 500 })),
    { ...failed, errorClass: "Error", httpStatus: 500 }
  );
  // node:http's refused connection (kube.mjs's requests).
  const refused = await request(await closedBase()).catch((error) => error);
  assert.deepEqual(row(refused), { ...failed, errorClass: "Error", errno: "ECONNREFUSED" });
  // fetch's TypeError, whose code is on its cause (undici).
  const fetched = await fetch(await closedBase()).catch((error) => error);
  assert.deepEqual(row(fetched), { ...failed, errorClass: "TypeError", errno: "ECONNREFUSED" });
  // No reply within the request's timeout (http.mjs).
  const silent = http.createServer((req) => req.resume());
  await new Promise((resolve) => silent.listen(0, "127.0.0.1", resolve));
  try {
    const timedOut = await request(`http://127.0.0.1:${silent.address().port}/`, {
      timeoutMs: 200,
    }).catch((error) => error);
    assert.deepEqual(row(timedOut), { ...failed, errorClass: "Error", errno: "ETIMEDOUT" });
  } finally {
    silent.closeAllConnections();
    await new Promise((resolve) => silent.close(resolve));
  }
  // Values not of their shapes are dropped: a class name, status or code that could carry text, a numeric code.
  class ghs_leak extends Error {}
  assert.deepEqual(
    row(Object.assign(new ghs_leak(planted), { status: 9999, code: planted })),
    failed
  );
  assert.deepEqual(row(new DOMException(planted, "TimeoutError")), {
    ...failed,
    errorClass: "DOMException",
  });
  assert.deepEqual(row(undefined), failed);
  assert.doesNotMatch(
    lines.join(""),
    /ghs_|kube\.example|\/data|timed out|fetch failed|127\.0\.0\.1/
  );
});
