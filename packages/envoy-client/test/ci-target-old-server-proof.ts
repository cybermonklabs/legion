import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { startCIResultsStack } from "./ci-results-stack";

// Run only with an exact-source prebuilt server and broker. This is the existing
// real result-grant stack, not a substitute proxy or a mocked route answer.
const [prebuiltArgument, evidenceArgument, expectedCommit] = process.argv.slice(2);
if (!prebuiltArgument || !evidenceArgument || !/^[0-9a-f]{40}$/.test(expectedCommit ?? "")) {
  throw new Error(
    "usage: bun ci-target-old-server-proof.ts <prebuilt-directory> <evidence-directory> <server-commit>"
  );
}
const prebuilt = resolve(prebuiltArgument);
const evidence = resolve(evidenceArgument);
mkdirSync(evidence, { recursive: true });
const work = mkdtempSync(join(tmpdir(), "ci-target-old-server-"));
const fixture = resolve(
  import.meta.dir,
  "../../envoy/cmd/ci-report/testdata/recorded-run/envoy-client"
);
const label = "//.github/ci/jobs:envoy-client_steps";
const records = readFileSync(join(fixture, "test-results.jsonl"), "utf8")
  .trim()
  .split("\n")
  .map((line) => JSON.parse(line));
const record = records.find((item) => item.id.label === label);
if (!record) throw new Error("the captured run has no shell-wrapper target record");
const events = readFileSync(join(fixture, "bep.json"), "utf8")
  .trim()
  .split("\n")
  .map((line) => JSON.parse(line));
const completed = events.find((item) => item.id?.testSummary?.label === label);
if (!completed) throw new Error("the captured run has no completed shell-wrapper summary");
const sha = "fec63b02f49734b0fcf9d820b8faf4bacf0c2cd3";
const input = {
  commit: sha,
  unit: "envoy-client",
  configuration: "ci",
  invocation: "recorded-envoy-client",
  records: [{ ...record, tags: [], cases: [] }],
  summaries: [
    {
      label,
      configuration: record.id.configuration.id,
      status: completed.testSummary.overallStatus,
      runs: completed.testSummary.runCount,
      shards: completed.testSummary.shardCount || 1,
      total: completed.testSummary.totalRunCount,
    },
  ],
};
const requestPath = join(evidence, "request.json");
writeFileSync(requestPath, `${JSON.stringify(input, null, 2)}\n`);
const stack = await startCIResultsStack({ work, prebuilt });
try {
  const health = (await fetch(`${stack.dispatch.url}/healthz`).then((response) =>
    response.json()
  )) as { commit?: unknown };
  if (health.commit !== expectedCommit)
    throw new Error(`server source mismatch: ${JSON.stringify(health)}`);
  const program = `import { readFileSync } from "node:fs";
import { ownIdentityDispatch } from ${JSON.stringify(resolve(import.meta.dir, "../src/dispatch-config.ts"))};
const resolution=ownIdentityDispatch(process.env);
if(!resolution.enabled) throw new Error(resolution.error);
const url=resolution.url+"/api/v1/projects/"+${JSON.stringify(stack.project)}+"/ci-targets";
const body=readFileSync(${JSON.stringify(requestPath)},"utf8");
const response=await fetch(url,{method:"POST",headers:{"Content-Type":"application/json",...await resolution.credential.headers("POST",url)},body,signal:AbortSignal.timeout(60000)});
console.log(JSON.stringify({method:"POST",url,status:response.status,headers:Object.fromEntries(response.headers),body:await response.text()}));
`;
  writeFileSync(join(evidence, "request-process.ts"), program);
  const child = Bun.spawn(
    stack.jobCommand([process.execPath, join(evidence, "request-process.ts")]),
    {
      cwd: work,
      env: {
        PATH: process.env.PATH ?? "",
        HOME: work,
        TMPDIR: tmpdir(),
        DISPATCH_STATE_DIR: join(work, "cli-state"),
        ...stack.jobEnv({
          sha,
          ref: "refs/heads/topic/old-server-proof",
          job: "go-checks",
          runAttempt: 1,
          checkRunId: 18001,
        }),
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [stdout, stderr, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  writeFileSync(join(evidence, "request-process.stderr"), stderr);
  writeFileSync(join(evidence, "request-process.stdout"), stdout);
  if (exit !== 0) throw new Error(`real result-grant request exited ${exit}: ${stderr}`);
  const response = JSON.parse(stdout) as {
    status: number;
    headers: Record<string, string>;
    body: string;
  };
  const captured = {
    server_commit: expectedCommit,
    source_run: "https://github.com/cybermonklabs/legion/actions/runs/48377904523",
    source_artifact: "envoy-image-oci-amd64",
    request_sha256: createHash("sha256").update(readFileSync(requestPath)).digest("hex"),
    transport: "existing CIResultsStack agent-secrets result-grant and real broker proxy",
    fixture_run_event: "push",
    fixture_run_note:
      "The existing fixture grant tests unknown-route handling only; it is not an admitted target-report producer or a P1 target-result proof.",
    ...response,
  };
  writeFileSync(join(evidence, "response.json"), `${JSON.stringify(captured, null, 2)}\n`);
  console.log(JSON.stringify(captured, null, 2));
  if (response.status === 401 || response.status === 403) {
    console.error(
      "STOP: the old server or proxy refuses this ResultsScope request; do not widen the grant, proxy or scope."
    );
    process.exitCode = 1;
  } else if (response.status !== 404 || JSON.parse(response.body).code !== "NOT_FOUND") {
    throw new Error("the old server did not establish the router's own NOT_FOUND response");
  }
} finally {
  await stack.stop();
}
