import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { constants } from "node:os";
import { join, relative } from "node:path";

const purpose = "feedback-only; not a qualifying result or an independently supported population";
const originalEnv = { ...process.env };
const outputs = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
const previous = process.env.DISPATCH_PREVIOUS_BUILD;
const currentServer = process.env.DISPATCH_E2E_SERVER_BIN;
const currentWeb = process.env.DISPATCH_E2E_WEB_DIST;
assert.ok(
  outputs && previous && currentServer && currentWeb,
  "the cross-build target must supply both builds and its output directory"
);
assert.equal(process.env.DATABASE_URL, undefined, "the preflight starts its own isolated Postgres");
assert.equal(process.env.PLAYWRIGHT_BASE_URL, undefined);
assert.equal(process.env.DISPATCH_E2E_REUSE_SERVERS, undefined);
const template = JSON.parse(
  readFileSync(new URL("./browser-run89-feedback-population.json", import.meta.url), "utf8")
) as {
  purpose: string;
  earlierTag: string;
  earlierCommit: string;
  complete: boolean;
  evidence: string[];
  cases: {
    reader: "alice" | "bob";
    case: "missing" | "denied" | "malformed" | "transport" | "silent-decode";
    exception?: "missing" | "denied";
  }[];
};
assert.ok(template.purpose.startsWith("feedback-only"));
const previousCommit = readFileSync(join(previous, "COMMIT"), "utf8").trim();
assert.equal(previousCommit, template.earlierCommit);
assert.equal(previousCommit, process.env.DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE);
const digest = (bytes: Uint8Array | string): string =>
  createHash("sha256").update(bytes).digest("hex");
const fileDigest = (path: string): string => digest(readFileSync(path));
const treeIdentity = (root: string) => {
  const files: [string, string][] = [];
  const visit = (directory: string): void => {
    for (const name of readdirSync(directory).sort()) {
      const path = join(directory, name);
      if (statSync(path).isDirectory()) visit(path);
      else files.push([relative(root, path), fileDigest(path)]);
    }
  };
  visit(root);
  files.sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0));
  return {
    sha256: digest(JSON.stringify(files)),
    encoding: "sha256(JSON.stringify(sorted [relative-path, file-sha256] pairs))",
    files,
  };
};
const earlierServer = join(previous, "envoy-dispatch");
const earlierWeb = join(previous, "web");
const serverADigest = `sha256:${fileDigest(currentServer)}`;
const serverBDigest = `sha256:${fileDigest(earlierServer)}`;
const identity = {
  purpose,
  sourceBuiltNotPulled: true,
  earlierTag: template.earlierTag,
  earlierCommit: previousCommit,
  earlierServer: { path: earlierServer, sha256: serverBDigest },
  earlierWeb: { path: earlierWeb, ...treeIdentity(earlierWeb) },
  currentServer: { path: currentServer, sha256: serverADigest },
  currentWeb: { path: currentWeb, ...treeIdentity(currentWeb) },
};
mkdirSync(outputs, { recursive: true });
writeFileSync(
  join(outputs, "feedback-only-build-identities.json"),
  JSON.stringify(identity, null, 2)
);
console.log(`FEEDBACK_ONLY_BUILD_IDENTITIES ${JSON.stringify(identity)}`);

process.env.DISPATCH_E2E_PROCESSES = "1";
process.env.DISPATCH_E2E_SERVER_BIN = earlierServer;
process.env.DISPATCH_E2E_WEB_DIST = earlierWeb;
process.env.DISPATCH_E2E_REAL_BROKER = "0";
delete process.env.DISPATCH_E2E_BINARY_B;
delete process.env.DISPATCH_E2E_WEB_DIST_B;
const { startStacks, stopStacks } = await import("./harness-pool");
try {
  const [stack] = await startStacks(1, {
    databaseTemplate: process.env.DISPATCH_E2E_PG_TEMPLATE,
  });
  assert.ok(stack, "the earlier preflight server started");
  const origin = `http://127.0.0.1:${stack.env.DISPATCH_E2E_PORT}`;
  const signIn = await fetch(new URL("/auth/_dev/signin?login=alice", origin), {
    redirect: "manual",
  });
  assert.equal(signIn.status, 302);
  const cookie = signIn.headers
    .getSetCookie()
    .find((value) => value.startsWith("dsession="))
    ?.split(";")[0];
  assert.ok(cookie, "the earlier server minted its own test session");
  const headers = { Cookie: cookie, Origin: origin, "Content-Type": "application/json" };
  const write = async (path: string, body: object): Promise<Record<string, unknown>> => {
    const response = await fetch(new URL(path, origin), {
      method: "POST",
      headers,
      body: JSON.stringify(body),
    });
    const text = await response.text();
    assert.ok(response.ok, `${path} answered ${response.status}: ${text}`);
    return JSON.parse(text);
  };
  await write("/api/v1/projects", { key: "PF89", name: "Feedback-only preflight" });
  const issue = await write("/api/v1/issues", {
    project: "PF89",
    title: "Feedback-only comment omission",
    spec: "A feedback-only comment belongs to this document.",
  });
  assert.equal(typeof issue.key, "string");
  const comment = await write(`/api/v1/issues/${issue.key}/comments`, {
    body: "Feedback-only source keeps #q2 today.",
  });
  assert.equal(typeof comment.id, "string");
  const request = {
    method: "GET",
    url: new URL(`/api/v1/issues/${issue.key}/comments`, origin).href,
    headers: { Cookie: "<ephemeral earlier-server test session>", "Dispatch-Trees": "1" },
  };
  const response = await fetch(request.url, { headers: { Cookie: cookie, "Dispatch-Trees": "1" } });
  const responseBody = await response.text();
  writeFileSync(join(outputs, "feedback-only-earlier-comments-response.json"), responseBody);
  const rows: unknown = JSON.parse(responseBody);
  const row = Array.isArray(rows) ? rows.find((value) => value?.id === comment.id) : undefined;
  const verdict =
    response.status !== 200 || row === undefined
      ? "invalid-read"
      : Object.hasOwn(row, "question_document")
        ? "present"
        : "absent";
  const receipt = {
    purpose,
    earlierTag: template.earlierTag,
    earlierCommit: previousCommit,
    earlierServerSha256: serverBDigest,
    earlierWebSha256: identity.earlierWeb.sha256,
    request,
    command:
      "fetch(request.url, { headers: { Cookie: earlierServerSession, 'Dispatch-Trees': '1' } })",
    response: { status: response.status, body: responseBody, sha256: digest(responseBody) },
    comment: comment.id,
    verdict,
  };
  writeFileSync(
    join(outputs, "feedback-only-earlier-comment-read.json"),
    JSON.stringify(receipt, null, 2)
  );
  console.log(`FEEDBACK_ONLY_EARLIER_COMMENT_READ ${JSON.stringify(receipt)}`);
  assert.equal(
    verdict,
    "absent",
    "wrong earlier build or invalid read: question_document must be absent before any browser run"
  );
} finally {
  await stopStacks(true);
}
const { readDist } = await import("./two-builds-pair");
const dist = readDist(currentWeb);
const entryDigest = dist.files.get(dist.entry);
assert.ok(entryDigest, "the current browser has its exact entry bytes");
const browserBuild = `index-sha256:${dist.indexSha256};entry-sha256:${entryDigest}`;
const population = {
  purpose,
  earlierTag: template.earlierTag,
  earlierCommit: previousCommit,
  complete: template.complete,
  evidence: [
    ...template.evidence,
    `feedback-only: earlier-server direct comment read and build receipts under ${outputs}`,
  ],
  builds: [browserBuild],
  required: template.cases.map((run) => ({
    ...run,
    browserBuild,
    startingServerDigest: serverBDigest,
    destinationServerDigest: serverADigest,
    direction: "forward",
    tab: "retained",
    form: "omitted-comment-map",
    metadata: "omitted",
  })),
};
const populationPath = join(outputs, "feedback-only-selected-question-runs.json");
writeFileSync(populationPath, JSON.stringify(population, null, 2));
console.log(`FEEDBACK_ONLY_POPULATION ${JSON.stringify(population)}`);
const command = [
  "bun",
  "run",
  "e2e:multiprocess:run",
  "--",
  "--project=chromium",
  "--output",
  join(outputs, "test-results"),
  "e2e/cross-build.multiprocess.e2e.ts",
  "--grep",
  "question links in a retained tab through rollout and rollback \\(part [0-9]+ of [0-9]+\\): page a, server b$",
];
console.log(`FEEDBACK_ONLY_BROWSER_COMMAND ${JSON.stringify(command)}`);
const child = Bun.spawn(command, {
  env: {
    ...originalEnv,
    DISPATCH_E2E_SELECTED_QUESTION_RUNS: populationPath,
    DISPATCH_E2E_SELECTED_QUESTION_CANDIDATE_PROCESS: "a",
  },
  stdin: "inherit",
  stdout: "inherit",
  stderr: "inherit",
});
const signalHandlers = (["SIGINT", "SIGTERM", "SIGHUP", "SIGQUIT"] as const).map((signal) => ({
  signal,
  forward: () => child.kill(signal),
}));
for (const { signal, forward } of signalHandlers) process.on(signal, forward);
const exit = await child.exited;
for (const { signal, forward } of signalHandlers) process.off(signal, forward);
process.exit(child.signalCode === null ? exit : 128 + constants.signals[child.signalCode]);
