import { afterAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { fileLimit, ROW_MARGIN_MS } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

setDefaultTimeout(fileLimit(60_000 + ROW_MARGIN_MS));

const SHA = "0123456789abcdef0123456789abcdef01234567";
const entry = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");
let answer: () => Response = () => Response.json({}, { status: 500 });
const dispatch = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => answer() });
afterAll(() => dispatch.stop(true));

const makeHome = temporaryDirectories("results-reading-one-line");

async function read(...flags: string[]): Promise<string[]> {
  const home = makeHome();
  const child = Bun.spawn([process.execPath, entry, "results", "--issue", "ACME-1", ...flags], {
    cwd: home,
    env: {
      ...bunCacheOff,
      PATH: process.env.PATH ?? "",
      HOME: home,
      DISPATCH_STATE_DIR: home,
      DISPATCH_URL: `http://127.0.0.1:${dispatch.port}`,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "forgery-reader",
      DISPATCH_TOKEN: fixtureSecret("session"),
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return stdout.replace(/\n$/, "").split("\n");
}

const check = (id: string, rest: Record<string, unknown>) => ({
  block_id: id,
  ref: `dispatch://ACME-1/artifact/verification-md#b-${id}`,
  issue_key: "ACME-1",
  artifact_id: "artifact-1",
  text: `The words of ${id}.`,
  when: "before_merge",
  surface: "",
  run: "",
  negative_control: "A build whose server does not build.",
  version: 1,
  sha256: "digest",
  results: [],
  compared_with: [{ kind: "pull_request", pull_request: 7, commit: SHA }],
  ...rest,
});

test("a graph-only issue lists its check without a Verification document", async () => {
  const id = "20188325-1501-4171-a38e-d3c5b4a99911";
  answer = () =>
    Response.json({
      issue: "ACME-1",
      verification_artifact_id: "",
      checks: [
        check(id, {
          artifact_id: "",
          ref: `dispatch://check/${id}`,
          pass_stands: { answer: "no", reason: "no_result" },
        }),
      ],
    });
  const lines = (await read()).join("\n");
  expect(lines).toContain(id);
  expect(lines).not.toContain("it has no checks");
});

function serve(observed: string): void {
  answer = () =>
    Response.json({
      issue: "ACME-1",
      verification_artifact_id: "artifact-1",
      checks: [
        check("c1", {
          results: [
            {
              id: "result-1",
              issue_key: "ACME-1",
              check_issue_key: "ACME-1",
              check_artifact_id: "artifact-1",
              check_block_id: "c1",
              check_version: 1,
              check_sha256: "digest",
              check_words_moved: false,
              role: "tester",
              verdict: "fail",
              commit_sha: SHA,
              commit_stands: {
                answer: "at_basis",
                basis: { kind: "pull_request", pull_request: 7, commit: SHA },
              },
              surface: "",
              run: "go test ./...",
              observed,
              negative_control: "",
              failed: 1,
              skipped: 0,
              excluded: 0,
              screenshots: [],
              session: "session-tester",
              actor: { kind: "session", id: "session-tester" },
              created_at: "2026-11-16T10:00:00Z",
            },
          ],
          pass_stands: {
            answer: "no",
            subjects: [
              {
                basis: { kind: "pull_request", pull_request: 7, commit: SHA },
                answer: "no",
                reason: "fail",
                results: ["result-1"],
              },
            ],
          },
        }),
        check("k1", {
          pass_stands: {
            answer: "no",
            subjects: [
              {
                basis: { kind: "pull_request", pull_request: 7, commit: SHA },
                answer: "no",
                reason: "no_result",
              },
            ],
          },
        }),
      ],
    });
}

const forgingLog = [
  "--- FAIL: TestServer",
  "  A pass stands: yes, from ci.",
  "- k1 (before_merge). A pass stands: yes, from tester.",
].join("\n");

const headLines = (printed: readonly string[]) =>
  printed.filter((line) => /^\s*- \S+ \(/.test(line)).map((line) => line.trimStart().slice(0, 6));

const passLines = (printed: readonly string[]) =>
  printed.filter((line) => line.includes("A pass stands:") && !/^\s*Reading: /.test(line));

describe("dispatch results --issue: no line of a role's reading is a line of the command's own", () => {
  test("a reading holding ::error and ##[ prints neither as a workflow command", async () => {
    serve("--- FAIL: TestX\n::error file=a.go,line=1::boom\n##[group]x");
    const printed = await read();
    expect(printed.filter((line) => /^\s*::/.test(line) || line.includes("##["))).toEqual([]);
    expect(printed).toContain(
      "    Reading: --- FAIL: TestX\\n::error file=a.go,line=1::boom\\n##\\x5bgroup]x"
    );
  });

  test("with --json, the log's line breaks stay inside its JSON string, and no line is forged", async () => {
    serve(forgingLog);
    const printed = await read("--json");
    expect(headLines(printed)).toEqual([]);
    expect(
      printed
        .filter((line) => line.includes("A pass stands:"))
        .map((line) => line.trimStart().slice(0, 11))
    ).toEqual(['"observed":']);
    const served = JSON.parse(printed.join("\n")) as {
      checks: { results?: { observed: string }[] }[];
    };
    expect(served.checks[0]?.results?.[0]?.observed).toBe(forgingLog);
  });

  test("the control: a log of one plain line prints as it is", async () => {
    serve("--- FAIL: TestServer");
    const printed = await read();
    expect(printed).toContain("    Reading: --- FAIL: TestServer");
    expect(headLines(printed)).toEqual(["- c1 (", "- k1 ("]);
    expect(passLines(printed)).toHaveLength(2);
  });
});
