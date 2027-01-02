import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../../dispatch-cli";
import { OK, REFUSED, USAGE } from "../exit-codes";

const directory = temporaryDirectories("dispatch-verification");
const head = "0123456789abcdef0123456789abcdef01234567";
const earlier = "fedcba9876543210fedcba9876543210fedcba98";
const decision = {
  repo: "acme/widgets",
  number: 12,
  head,
  issue: "ACME-1",
  revision: 0,
  pass: false,
  legion_pr: true,
  counted: [
    {
      kind: "design_gate",
      id: "ACME-1/spec",
      commit: head,
      source: "design gate",
      detail: "the spec's approval stands",
      carried: null,
    },
    {
      kind: "check",
      id: "k1",
      commit: head,
      source: "ci/test",
      detail: "pass",
      carried: { from: earlier, answer: "forward_merge_only" },
    },
  ],
  missing: [{ kind: "attestation", detail: "task t1 step review has no attestation" }],
};

async function cli(answer: unknown = decision, status = 200, pr = "12", more: string[] = []) {
  const root = directory();
  const requests: string[] = [];
  let output = "";
  const code = await runDispatchCli(
    ["verification", "--repo", "acme/widgets", "--pr", pr, ...more],
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "verification-cli",
    },
    {
      cwd: root,
      stdout: (text) => {
        output += text;
      },
      stderr: () => {},
      readText: () => {
        throw new Error("this command reads no file");
      },
      fetchImpl: Object.assign(
        async (input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
          const url = new URL(new Request(input, init).url);
          requests.push(`${init?.method ?? "GET"} ${url.pathname}${url.search}`);
          if (url.pathname !== "/api/v2/verification")
            return Response.json({ error: "unexpected route" }, { status: 500 });
          return Response.json(answer, { status });
        },
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, output, requests };
}

test("dispatch verification asks for the pull request's number and prints the decision, each counted record with its carry and each missing item", async () => {
  const result = await cli();
  expect(result.code, result.output).toBe(OK);
  expect(result.requests).toEqual(["GET /api/v2/verification?repo=acme%2Fwidgets&number=12"]);
  expect(result.output).toBe(
    [
      "revision 0",
      "acme/widgets#12 at 0123456789: fail (ACME-1, Legion)",
      "counted design_gate ACME-1/spec at 0123456789 by design gate: the spec's approval stands",
      "counted check k1 at 0123456789 by ci/test: pass (carried from fedcba9876: forward_merge_only)",
      "missing attestation: task t1 step review has no attestation",
      "",
    ].join("\n")
  );
});

test("dispatch verification prints pass for a pull request with nothing missing and not Legion for one outside Legion", async () => {
  const result = await cli({ ...decision, pass: true, legion_pr: false, missing: [] });
  expect(result.code, result.output).toBe(OK);
  expect(result.output.split("\n")[1]).toBe(
    "acme/widgets#12 at 0123456789: pass (ACME-1, not Legion)"
  );
  expect(result.output).not.toContain("missing");
});

test("dispatch verification prints a hidden issue's items by kind and commit alone", async () => {
  const result = await cli({
    ...decision,
    issue: null,
    counted: [{ kind: "check", id: "", commit: head, source: "", detail: "", carried: null }],
    missing: [{ kind: "acceptance", detail: "" }],
  });
  expect(result.code, result.output).toBe(OK);
  expect(result.output).toBe(
    [
      "revision 0",
      "acme/widgets#12 at 0123456789: fail (issue hidden, Legion)",
      "counted check at 0123456789",
      "missing acceptance",
      "",
    ].join("\n")
  );
});

test("dispatch verification prints a carry that an older server answers with no answer by its commit alone", async () => {
  const result = await cli({
    ...decision,
    counted: [{ kind: "check", id: "k1", commit: head, source: "ci/test", detail: "pass", carried: { from: earlier } }],
    missing: [],
  });
  expect(result.code, result.output).toBe(OK);
  expect(result.output.split("\n")[2]).toBe(
    "counted check k1 at 0123456789 by ci/test: pass (carried from fedcba9876)"
  );
});

test.each([
  [404, "FEATURE_OFF", "DISPATCH_VERIFICATION is off: this Dispatch decides no pull request"],
  [404, "NOT_FOUND", "Dispatch holds no open or merged head of acme/widgets#12 that an issue owns"],
  [400, "INVALID_REPOSITORY", 'repo must name a repository "owner/name" (got "acme")'],
])("dispatch verification prints a %d %s refusal by its code", async (status, code, error) => {
  const result = await cli({ code, error }, status);
  expect(result.code).toBe(REFUSED);
  expect(result.requests).toHaveLength(1);
  expect(result.output).toContain(`${code}: ${error}`);
});

test("dispatch verification refuses a pull request number below 1 before any request", async () => {
  const result = await cli(decision, 200, "0");
  expect(result.code).toBe(USAGE);
  expect(result.requests).toEqual([]);
  expect(result.output).toContain("- --pr: Too small: expected number to be >=1");
});

test("dispatch verification --revision asks for that stored decision and prints its revision first", async () => {
  const result = await cli({ ...decision, revision: 7 }, 200, "12", ["--revision", "7"]);
  expect(result.code, result.output).toBe(OK);
  expect(result.requests).toEqual(["GET /api/v2/verification?repo=acme%2Fwidgets&number=12&revision=7"]);
  expect(result.output.split("\n").slice(0, 2)).toEqual([
    "revision 7",
    "acme/widgets#12 at 0123456789: fail (ACME-1, Legion)",
  ]);
});

test("dispatch verification --live asks for a decision made for the read, revision 0", async () => {
  const result = await cli(decision, 200, "12", ["--live"]);
  expect(result.code, result.output).toBe(OK);
  expect(result.requests).toEqual(["GET /api/v2/verification?repo=acme%2Fwidgets&number=12&live=true"]);
  expect(result.output.split("\n")[0]).toBe("revision 0");
});

test.each([
  [["--revision", "0"]],
  [["--revision", "7", "--live"]],
])("dispatch verification refuses %p before any request", async (more) => {
  const result = await cli(decision, 200, "12", more);
  expect(result.code).toBe(USAGE);
  expect(result.requests).toEqual([]);
});

test("dispatch verification prints a revision that names no decision of the pull request by its code", async () => {
  const error = "Dispatch stores no decision of acme/widgets#12 at revision 9";
  const result = await cli({ code: "NOT_FOUND", error }, 404, "12", ["--revision", "9"]);
  expect(result.code).toBe(REFUSED);
  expect(result.requests).toEqual(["GET /api/v2/verification?repo=acme%2Fwidgets&number=12&revision=9"]);
  expect(result.output).toContain(`NOT_FOUND: ${error}`);
});
