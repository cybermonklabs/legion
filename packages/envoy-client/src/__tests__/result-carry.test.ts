import { afterAll, beforeEach, expect, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { moveNoRouteWaits, withRetryWaits } from "../../test/retry-waits";
import { runDispatchCli } from "../dispatch-cli";

const makeDirectory = temporaryDirectories("result-carry");
const token = fixtureSecret("dsp");
const commit = "1111111111111111111111111111111111111111";
const source = "2222222222222222222222222222222222222222";
const reason = "Only an unrelated guide changed.";
const line = `carried from ${source}: ${reason}`;
const freshRoute = "/api/v1/issues/DSP-1/results";
const route = "/api/v1/issues/DSP-1/result-carries";
const carry = ["result", "--issue", "DSP-1", "--check", "k1", "--commit", commit];
const argv = [...carry, "--carried-from", source, "--reason", reason];
const requests: { method: string; path: string; body: unknown }[] = [];
let refusal: "conflict" | "not offered" | undefined;
let acknowledgedSource: string | null | undefined;
const conflictCode = "CARRY_SOURCE_HAS_NO_PASS";
const conflictMessage = `Check k1 has no standing pass at ${source}.`;
const carryRead = "Read the results with `dispatch results --issue DSP-1` before retrying.";

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(
    async (request: Request) => {
      const { pathname } = new URL(request.url);
      const text = await request.text();
      requests.push({
        method: request.method,
        path: pathname,
        body: text === "" ? undefined : JSON.parse(text),
      });
      if (request.method === "POST" && pathname === `${freshRoute}/dry-run`) {
        return Response.json({ line: "Fresh result preview." });
      }
      if (request.method === "POST" && pathname === freshRoute) {
        return Response.json(
          {
            line: "Fresh result recorded.",
            result: {
              id: "fresh-result",
              verdict: "pass",
              role: "tester",
              check_block_id: "k1",
              check_issue_key: "DSP-1",
              commit_sha: commit,
            },
          },
          { status: 201 }
        );
      }
      if (request.method !== "POST" || (pathname !== route && pathname !== `${route}/dry-run`)) {
        return Response.json(
          { error: `Unexpected ${request.method} ${pathname}` },
          { status: 500 }
        );
      }
      if (refusal === "not offered") {
        return Response.json(
          { code: "NOT_FOUND", error: `${NO_ROUTE_MESSAGE_PREFIX}POST ${pathname}` },
          { status: 404 }
        );
      }
      if (refusal === "conflict") {
        return Response.json({ code: conflictCode, error: conflictMessage }, { status: 409 });
      }
      if (pathname === `${route}/dry-run`) return Response.json({ line });
      if (acknowledgedSource === null) return Response.json({}, { status: 201 });
      return Response.json(
        {
          line,
          result: {
            id: "res-1",
            verdict: "pass",
            role: "tester",
            session: "ses-1",
            check_block_id: "k1",
            check_issue_key: "DSP-1",
            commit_sha: commit,
            carried_from: acknowledgedSource,
            observed: line,
          },
        },
        { status: 201 }
      );
    },
    { judged: (response) => response.ok || response.status === 409 }
  ),
});

afterAll(() => server.stop(true));
beforeEach(() => {
  requests.length = 0;
  refusal = undefined;
  acknowledgedSource = source;
});

async function run(args: readonly string[], fetchImpl?: typeof fetch) {
  const stateDir = makeDirectory();
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    args,
    {
      HOME: stateDir,
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      DISPATCH_TOKEN: token,
      DISPATCH_STATE_DIR: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
    },
    {
      cwd: stateDir,
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: () => {
        throw new Error("This command does not take file input.");
      },
      fetchImpl,
    }
  );
  return { code, stdout, stderr };
}

for (const dryRun of [false, true]) {
  test(`dispatch result ${dryRun ? "previews" : "records"} a carried pass`, async () => {
    const { code, stdout } = await run(dryRun ? [...argv, "--dry-run"] : argv);
    expect(code, stdout).toBe(0);
    expect(requests).toEqual([
      {
        method: "POST",
        path: dryRun ? `${route}/dry-run` : route,
        body: {
          actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
          check: "k1",
          commit,
          carried_from: source,
          reason,
        },
      },
    ]);
    expect(stdout).toContain(`Result line:\n${line}\n`);
    if (dryRun) expect(stdout).toContain("Nothing was recorded: this is a dry run.");
  });
}

for (const dryRun of [false, true]) {
  test(`dispatch result sends screenshots when it ${dryRun ? "previews" : "records"} a carry`, async () => {
    const screenshot = "dispatch://DSP-1/artifact/proof";
    const { code, stdout } = await run([
      ...argv,
      "--screenshot",
      screenshot,
      ...(dryRun ? ["--dry-run"] : []),
    ]);
    expect(code, stdout).toBe(0);
    expect(requests).toHaveLength(1);
    expect(requests[0]?.body).toMatchObject({ screenshots: [screenshot] });
  });
}

for (const [flag, value] of [
  ["--verdict", "pass"],
  ["--run", "bun test"],
  ["--surface", "CLI"],
  ["--observed", "12 pass"],
  ["--negative-control", "Removed the guard"],
  ["--failed", "0"],
  ["--skipped", "0"],
  ["--excluded", "0"],
] as const) {
  test(`dispatch result refuses ${flag} with --carried-from before sending anything`, async () => {
    const { code, stdout } = await run([...argv, flag, value]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain(`--carried-from cannot be used with ${flag}`);
    expect(requests).toEqual([]);
  });
}
for (const [problem, extra] of [
  ["missing", []],
  ["blank", ["--reason", "   "]],
  ["multiline", ["--reason", "one\ntwo"]],
  ["longer than 300 characters", ["--reason", "x".repeat(301)]],
] as const) {
  test(`dispatch result refuses a carry reason that is ${problem}`, async () => {
    const { code, stdout } = await run([...carry, "--carried-from", source, ...extra]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain("--carried-from needs --reason");
    expect(requests).toEqual([]);
  });
}

for (const dryRun of [false, true]) {
  test(`dispatch result prints the code and message of a carry refusal${dryRun ? " in a dry run" : ""}`, async () => {
    refusal = "conflict";
    const { code, stdout, stderr } = await run(dryRun ? [...argv, "--dry-run"] : argv);
    const output = stdout + stderr;
    expect(code, output).toBe(1);
    if (dryRun) {
      expect(output).toContain(`${conflictCode}: ${conflictMessage}`);
      expect(output).not.toContain(carryRead);
    } else {
      expect(output).toContain(`HTTP 409 ${conflictCode}: ${conflictMessage}`);
      expect(output).toContain("Dispatch did not confirm the requested carry.");
      expect(output).toContain(carryRead);
    }
    expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
      `POST ${dryRun ? `${route}/dry-run` : route}`,
    ]);
  });
}

for (const dryRun of [false, true]) {
  test(`dispatch result never falls back to a fresh result if Dispatch does not offer carry${dryRun ? " preview" : ""}`, async () => {
    refusal = "not offered";
    const { code, stdout, stderr } = await withRetryWaits(
      fetch,
      (fetchImpl) => run(dryRun ? [...argv, "--dry-run"] : argv, fetchImpl),
      (waits) => moveNoRouteWaits(waits, () => requests.length)
    );
    const output = stdout + stderr;
    expect(code, output).toBe(1);
    if (dryRun) {
      expect(output).toContain("does not offer");
      expect(output).not.toContain(carryRead);
    } else {
      expect(output).toContain(`HTTP 404 NOT_FOUND: ${NO_ROUTE_MESSAGE_PREFIX}POST ${route}`);
      expect(output).toContain("Dispatch did not confirm the requested carry.");
      expect(output).toContain(carryRead);
    }
    expect(stdout).not.toContain("Result line:");
    expect(requests.length).toBeGreaterThan(0);
    expect(new Set(requests.map(({ method, path }) => `${method} ${path}`))).toEqual(
      new Set([`POST ${dryRun ? `${route}/dry-run` : route}`])
    );
  }, 15_000);
}

for (const [problem, ack] of [
  ["omits the carry source", undefined],
  ["changes the carry source", commit],
  ["omits the entire result", null],
] as const) {
  test(`dispatch result does not report success if the write answer ${problem}`, async () => {
    acknowledgedSource = ack;
    const { code, stdout, stderr } = await run(argv);
    expect(code, stdout + stderr).toBe(1);
    expect(stdout + stderr).toContain("did not confirm");
    expect(stdout + stderr).toContain(carryRead);
    expect(stdout + stderr).not.toMatch(/nothing was (recorded|written)/i);
    expect(stdout).not.toContain("Result line:");
    expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([`POST ${route}`]);
  });
}
