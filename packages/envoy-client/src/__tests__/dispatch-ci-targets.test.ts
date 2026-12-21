import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-ci-targets");
const commit = "4086481cc79380029ef5fc9c399356917316a22e";
const target = "//example:checks_test";
const report = {
  reports: [
    {
      run_id: 841,
      run_attempt: 1,
      check_run_id: 842,
      job: "go-checks",
      unit: "checks",
      bazel_configuration: "ci",
      recorded_at: "2026-12-15T00:00:00Z",
      records: [],
      summaries: [],
    },
  ],
};

async function cli(head: string, deny = false) {
  const root = directory();
  const requests: Request[] = [];
  let output = "";
  let errors = "";
  const code = await runDispatchCli(
    ["ci-targets", "--project", "ACME", "--commit", head, "--target", target],
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ci-targets-cli",
    },
    {
      cwd: root,
      stdout: (text) => {
        output += text;
      },
      stderr: (text) => {
        errors += text;
      },
      readText: () => {
        throw new Error("ci-targets reads no file");
      },
      fetchImpl: Object.assign(
        async (input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
          const request = new Request(input, init);
          requests.push(request);
          if (deny)
            return Response.json(
              { code: "PROJECT_NOT_FOUND", error: "project not found" },
              { status: 404 }
            );
          return Response.json(report);
        },
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, output, errors, requests };
}

test("dispatch ci-targets reads the exact commit and target and prints the stored reports", async () => {
  const result = await cli(commit);
  expect(result.code, result.errors).toBe(0);
  expect(result.requests).toHaveLength(1);
  const request = result.requests[0];
  const url = new URL(request.url);
  expect(request.method).toBe("GET");
  expect(url.pathname).toBe("/api/v2/projects/ACME/ci-targets");
  expect(Object.fromEntries(url.searchParams)).toEqual({ commit, target });
  expect(JSON.parse(result.output)).toEqual(report);
});

test("dispatch ci-targets sends the whole 64-digit commit ID", async () => {
  const head = "b".repeat(64);
  const result = await cli(head);
  expect(result.code, result.output).toBe(0);
  expect(result.requests).toHaveLength(1);
  expect(new URL(result.requests[0].url).searchParams.get("commit")).toBe(head);
});

test("dispatch ci-targets refuses a short commit without making an HTTP request", async () => {
  const result = await cli("4086481c");
  expect(result.code).toBe(1);
  expect(result.requests).toHaveLength(0);
  expect(result.output).toContain(
    "commit must be 40 lowercase hex characters, or 64 for a SHA-256 repository"
  );
});

test("dispatch ci-targets exits 1 on Dispatch's refusal", async () => {
  const result = await cli(commit, true);
  expect(result.code).toBe(1);
  expect(result.requests).toHaveLength(1);
  expect(result.output).toContain("PROJECT_NOT_FOUND: project not found");
});
