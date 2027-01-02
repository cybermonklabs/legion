// Rows for the builder's source: the broker request for a private repository's credential, the fetch URL and what
// the builder prints when Git fails.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { HISTORY } from "./flow-helpers.mjs";
import { env, git, repo, run, tmpdir } from "./helpers.mjs";

const PRIVATE = { repo: "github.com/theorem-labs/agent-infra", id: 1418087578 };

// A stand-in for the broker's client on PATH: it appends its arguments (one per line, then "--end--") to the log, puts
// a JSON object of installations in GITHUB_CODEGRAPH_BASES_READ as a GitHub profile does, and runs the command.
export function stubBroker() {
  const dir = tmpdir("cgb-broker.");
  const log = path.join(dir, "calls.log");
  fs.writeFileSync(
    path.join(dir, "agent-secrets"),
    `#!/bin/sh
for arg in "$@"; do printf '%s\\n' "$arg" >> '${log}'; done
printf -- '--end--\\n' >> '${log}'
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done
shift
GITHUB_CODEGRAPH_BASES_READ='{"installations":{"theorem-labs":{"token":"stub-token"}}}' exec "$@"
`,
    { mode: 0o755 }
  );
  return {
    bin: dir,
    calls: () =>
      fs.existsSync(log)
        ? fs
            .readFileSync(log, "utf8")
            .split("--end--\n")
            .filter(Boolean)
            .map((call) => call.split("\n").filter(Boolean))
        : [],
  };
}

function targetsOf(call) {
  return call.flatMap((arg, i) => (arg === "--target" ? [call[i + 1]] : []));
}

test("the broker request for a private repository's credential targets owner/name, with no host", () => {
  const broker = stubBroker();
  const e = env({ PATH: `${broker.bin}:${process.env.PATH}` });
  const { dir, commits } = repo(HISTORY, { origin: `https://${PRIVATE.repo}.git` });
  git(dir, "update-ref", "refs/heads/main", commits[1]);
  const result = run(
    [
      "build",
      "--repo",
      PRIVATE.repo,
      "--repository-id",
      String(PRIVATE.id),
      "--branch",
      "main",
      "--test-buckets",
      "west,central",
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${dir}`,
      "--source-broker",
      "https://broker.invalid",
      "--job",
      "cgb-test",
    ],
    e
  );
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.state, "published");
  const calls = broker.calls();
  assert.ok(calls.length > 0, "CONTROL: the build asked the broker");
  for (const call of calls) {
    assert.equal(call[0], "GITHUB_CODEGRAPH_BASES_READ");
    assert.deepEqual(targetsOf(call), ["theorem-labs/agent-infra"]);
  }
});
