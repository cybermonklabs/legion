import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-parent-approve");
const token = fixtureSecret("dsp");
const session = "parent-architect";
const argv = [
  "parent-approve",
  "--issue",
  "CHILD-2",
  "--spec-version",
  "2",
  "--verification-version",
  "3",
  "--divides-json",
  '{"child-req":"dispatch://PARENT-1/spec#b-parent-req"}',
  "--carries-json",
  '{"child-check":"dispatch://PARENT-1/artifact/verification-md#b-parent-check"}',
];

const approvalRequest = {
  method: "POST",
  path: "/api/v2/issues/CHILD-2/parent-approvals",
  authorization: `Bearer ${token}`,
  body: {
    spec_version: 2,
    verification_version: 3,
    divides: { "child-req": "dispatch://PARENT-1/spec#b-parent-req" },
    carries: { "child-check": "dispatch://PARENT-1/artifact/verification-md#b-parent-check" },
  },
};

function review(id: string, artifactId: string, version: number) {
  return {
    id,
    artifact_id: artifactId,
    version,
    state: "approved",
    kind: "parent_owner",
    carries_version: null,
    actor: { kind: "session", id: session, proven: true },
    reason: "Approved by the architect of dispatch://PARENT-1.",
    ask_id: null,
    created_at: new Date().toISOString(),
    content_sha256: "a".repeat(64),
    content_sha256_source: "insert",
  };
}

async function cli(answer: Response, args: string[] = argv) {
  const root = directory();
  const requests: { method: string; path: string; authorization: string | null; body: unknown }[] =
    [];
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    args,
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: token,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: session,
    },
    {
      cwd: root,
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: () => {
        throw new Error("this call reads no file argument");
      },
      fetchImpl: Object.assign(
        keyedLayer(
          async (input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
            const request = new Request(input, init);
            const url = new URL(request.url);
            const path = `${url.pathname}${url.search}`;
            const text = await request.text();
            requests.push({
              method: request.method,
              path,
              authorization: request.headers.get("Authorization"),
              body: text === "" ? undefined : JSON.parse(text),
            });
            if (request.method !== "POST" || path !== "/api/v2/issues/CHILD-2/parent-approvals") {
              return Response.json({ error: "unexpected request" }, { status: 400 });
            }
            return answer.clone();
          },
          { judged: (response) => response.ok || response.status === 409 }
        ),
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, stdout, stderr, requests };
}

test.each([
  ["--verification-version", "--divides-json"],
  ["--spec-version", "--carries-json"],
] as const)(
  "dispatch parent-approve refuses %s with an empty %s and no matching version",
  async (version, map) => {
    const result = await cli(Response.json({}), [
      "parent-approve",
      "--issue",
      "CHILD-2",
      version,
      "2",
      map,
      "{}",
    ]);
    expect(result.code).toBe(2);
    expect(result.requests).toEqual([]);
    expect(result.stdout + result.stderr).toContain(
      "also give the version of the document it describes"
    );
  }
);

test("dispatch parent-approve sends the named versions and maps and prints the recorded reviews", async () => {
  const result = await cli(
    Response.json(
      {
        reviews: [
          review("spec-review", "child-spec", 2),
          review("check-review", "child-checks", 3),
        ],
      },
      { status: 201 }
    )
  );

  expect(result.code, result.stdout + result.stderr).toBe(0);
  expect(result.requests).toEqual([approvalRequest]);
  const lines = result.stdout.split("\n");
  expect(lines.find((line) => line.includes("spec-review"))).toMatch(/\bv(?:ersion\s+)?2\b/i);
  expect(lines.find((line) => line.includes("check-review"))).toMatch(/\bv(?:ersion\s+)?3\b/i);
});

test("dispatch parent-approve prints a notice when no review was recorded", async () => {
  const notice = "Verification (document child-checks) is at version 4. Review that version first.";
  const result = await cli(Response.json({ reviews: [], notice }));
  expect(result.code, result.stdout + result.stderr).toBe(0);
  expect(result.requests).toEqual([approvalRequest]);
  expect(result.stdout).toContain(notice);
  expect(result.stdout).not.toContain("is approved");
});

test("dispatch parent-approve reports the exact version that needs a person's approval", async () => {
  const result = await cli(
    Response.json(
      {
        code: "PARENT_APPROVAL_NEEDS_PERSON",
        error:
          'Verification (document checks-2) v3: The new version changes the approved check "child-check". A person must approve this version.',
      },
      { status: 409 }
    )
  );

  expect(result.code, result.stdout + result.stderr).toBe(1);
  expect(result.requests).toEqual([approvalRequest]);
  expect(result.stdout).toContain("PARENT_APPROVAL_NEEDS_PERSON:");
  expect(result.stdout).toContain("Verification (document checks-2) v3:");
  expect(result.stdout).toContain("A person must approve this version.");
});
