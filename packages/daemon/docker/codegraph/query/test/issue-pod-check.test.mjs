// deploy/dispatch/issue-pod-check.sh: the stderr and log tails it emits (and attaches to a Dispatch issue) carry no
// GitHub token. GitHub App installation tokens can be several hundred characters long with ".", "-" and "_" inside
// them, so a redaction that stops at the first such character leaves most of the token in the output.
// The test runs the script's own one-line function, and reads the lines that emit a tail.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { QUERY_DIR } from "./helpers.mjs";

const SCRIPT = path.join(QUERY_DIR, "deploy", "dispatch", "issue-pod-check.sh");

function redact(text) {
  const script = [
    "set -euo pipefail",
    `eval "$(grep -E '^redact\\(\\) ' "$SCRIPT")"`,
    'declare -F redact > /dev/null || { echo "issue-pod-check.sh has no one-line function redact" >&2; exit 90; }',
    "redact",
  ].join("\n");
  const r = spawnSync("bash", ["-c", script], {
    env: { PATH: process.env.PATH, SCRIPT },
    input: text,
    encoding: "utf8",
  });
  assert.equal(r.status, 0, r.stderr);
  return r.stdout;
}

// Synthetic tokens in the shapes GitHub issues, built from pieces so that no literal in this file looks like a
// credential to a secret scanner; none is a real credential.
const INSTALLATION = [
  "ghs",
  `Ab12cD3e.${"fGh4IjK5lMn6".repeat(8)}-Op7_Qr8.St9Uv0Wx-Yz${"aB1cD2eF3gH4".repeat(12)}`,
].join("_");
const CLASSIC = ["ghp", "Q7r".repeat(12)].join("_");
const FINE_GRAINED = ["github", "pat", `11AB${"c4D5e6".repeat(4)}`, "x9Y8".repeat(15)].join("_");

test("every GitHub token shape is replaced whole, and the text around it is kept", () => {
  const cases = [
    [`fatal: token ${INSTALLATION} rejected\n`, "fatal: token [redacted] rejected\n"],
    [
      `url https://x-access-token:${INSTALLATION}@github.com/x.git\n`,
      "url https://x-access-token:[redacted]@github.com/x.git\n",
    ],
    [`a ${CLASSIC} b\n`, "a [redacted] b\n"],
    [`"${FINE_GRAINED}",\n`, '"[redacted]",\n'],
    [
      "no token here: ghx_not, gh_, github.com/org/repo\n",
      "no token here: ghx_not, gh_, github.com/org/repo\n",
    ],
  ];
  for (const [input, want] of cases) assert.equal(redact(input), want);
  const out = redact(`${INSTALLATION} ${INSTALLATION}\n`);
  assert.equal(out, "[redacted] [redacted]\n");
  for (const piece of INSTALLATION.split(/[._-]/).slice(1))
    assert.ok(!out.includes(piece), "a part of the token is left");
});

test("each emitted tail is redacted before it is cut, so a token cut by the tail cannot keep its unprefixed rest", () => {
  const tails = fs
    .readFileSync(SCRIPT, "utf8")
    .split("\n")
    .filter((line) => /tail -c/.test(line));
  assert.ok(
    tails.length >= 3,
    `expected the clone, install and harness tails, found ${tails.length}`
  );
  for (const line of tails)
    assert.match(line, /\$\(redact < "\$work\/[A-Za-z.]+" \| tail -c [0-9]+\)/, line);
});
