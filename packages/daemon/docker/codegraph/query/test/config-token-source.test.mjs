// The build token source (CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE) without a server-job.yaml change: when the variable is
// unset, the server reads build.token.source from the code ConfigMap's mount (CODEGRAPH_QUERY_CODE_ARCHIVE, else
// /code-archive), where deploy.sh writes "env" for its test instance, whose server may not create Secrets; with no
// such file it is "secret". The variable wins, and the file's value is checked as the variable's is.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { tmpdir } from "./helpers.mjs";

test("the build token source: the variable, else build.token.source in the code ConfigMap's mount, else secret", () => {
  const dir = tmpdir("cgq-token-source.");
  const file = path.join(dir, "build.token.source");
  const load = (env = {}) =>
    loadSettings({ CODEGRAPH_QUERY_CODE_ARCHIVE: dir, ...env }).buildTokenSource;
  assert.equal(load(), "secret", "no file and no variable");
  fs.writeFileSync(file, "env"); // a ConfigMap key's file, as the kubelet writes it: no newline
  assert.equal(load(), "env", "the mounted build.token.source=env was not read");
  fs.writeFileSync(file, "env\n");
  assert.equal(load(), "env", "a trailing newline was not ignored");
  assert.equal(
    load({ CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE: "secret" }),
    "secret",
    "the file won over the variable"
  );
  fs.writeFileSync(file, "yes\n");
  assert.throws(() => load(), /build\.token\.source yes: use secret or env/);
  assert.equal(load({ CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE: "env" }), "env");
  assert.equal(
    loadSettings({ CODEGRAPH_QUERY_CODE_ARCHIVE: path.join(dir, "missing") }).buildTokenSource,
    "secret",
    "a mount directory that is not there"
  );
});
