import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { SPEC_COMMIT, storedSpecResult } from "../../test/spec-check-result";
import { runDispatchCli } from "../dispatch-cli";
import { parseCommand } from "../dispatch-command";
import { observedAsKept } from "../dispatch-commands/observed-text";
import { readFileText } from "../dispatch-file-text";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-observed-text");
const PLACEHOLDER = "agent-secrets-placeholder-result-Run4242abcdefghijklmnopqrstu";
const TOKEN = fixtureSecret("observed");
const projectStored = routeAnswer(
  "POST /api/v1/projects/{key}/results",
  storedSpecResult(43, "pass", "", 1),
  201
);

interface Seen {
  readonly route: string;
  readonly body: unknown;
}
const seen: Seen[] = [];
const dispatch = Bun.serve({
  port: 0,
  hostname: "127.0.0.1",
  fetch: keyedLayer(async (request: Request) => {
    const { pathname } = new URL(request.url);
    const text = await request.text();
    seen.push({
      route: `${request.method} ${pathname}`,
      body: text === "" ? undefined : JSON.parse(text),
    });
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    if (pathname === "/api/v1/projects/ACME/results") {
      return Response.json(projectStored, { status: 201 });
    }
    if (pathname === "/api/v2/issues/DSP-1/results") {
      return Response.json(
        {
          line: "result line",
          result: {
            id: "res-1",
            verdict: "pass",
            role: "implementer",
            session: "ses-1",
            check_block_id: "c-1",
            check_issue_key: "DSP-1",
            commit_sha: SPEC_COMMIT,
          },
        },
        { status: 201 }
      );
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});
afterAll(() => dispatch.stop(true));

let stateDir = "";
beforeEach(() => {
  stateDir = makeDirectory();
  seen.length = 0;
});

const ISSUE = ["result", "--issue", "DSP-1", "--check", "c-1", "--verdict", "pass"];
const PROJECT = ["result", "--project", "ACME", "--check", "p-1", "--verdict", "pass"];
const record = [...PROJECT, "--commit", SPEC_COMMIT];

function environment(form: "job" | "session"): Record<string, string | undefined> {
  const shared = {
    PATH: process.env["PATH"],
    HOME: stateDir,
    DISPATCH_STATE_DIR: stateDir,
    DISPATCH_URL: `http://127.0.0.1:${dispatch.port}`,
  };
  return form === "job"
    ? { ...shared, DISPATCH_RESULTS_TOKEN: PLACEHOLDER }
    : { ...shared, DISPATCH_TOKEN: TOKEN, DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-1" };
}

async function run(
  argv: readonly string[],
  form: "job" | "session" = "job"
): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(argv, environment(form), {
    stdout: (text) => {
      stdout += text;
    },
    stderr: (text) => {
      stderr += text;
    },
    readText: readFileText,
    cwd: stateDir,
  });
  return { code, stdout, stderr };
}

function observedOf(body: unknown): unknown {
  return body !== null && typeof body === "object" && "observed" in body
    ? body.observed
    : undefined;
}

describe("result's observed text, as a CI job sends it", () => {
  async function postObserved(content: string | Uint8Array): Promise<string> {
    const file = join(stateDir, "observed.txt");
    writeFileSync(file, content);
    const before = seen.length;
    const ran = await run([...record, "--observed-file", file]);
    expect(ran.code, ran.stdout).toBe(0);
    const posted = seen.slice(before);
    expect(posted.map(({ route }) => route)).toEqual(["POST /api/v1/projects/ACME/results"]);
    const observed = observedOf(posted[0]?.body);
    if (typeof observed !== "string") throw new Error("the recorded request has no observed text");
    return observed;
  }

  test("sends at most 2,000 observed code points, including the first 500 and the end around a cut note", async () => {
    const points = Array.from({ length: 2_501 }, (_, index) =>
      String.fromCodePoint(0x10000 + index)
    );
    expect(await postObserved(points.slice(0, 2_000).join(""))).toBe(
      points.slice(0, 2_000).join("")
    );
    for (const length of [2_001, 2_501]) {
      const input = points.slice(0, length);
      const bytes = input.map((point, index) => {
        if (index === 1 || index === input.length - 2) return Buffer.of(0);
        if (index === 2 || index === input.length - 3) return Buffer.of(0xff);
        return Buffer.from(point);
      });
      for (const index of [1, 2, input.length - 3, input.length - 2]) input[index] = "\uFFFD";
      const kept = [...(await postObserved(Buffer.concat(bytes)))];
      expect(kept).toHaveLength(2_000);
      expect(kept.slice(0, 500)).toEqual(input.slice(0, 500));

      let suffixLength = 0;
      while (
        suffixLength < kept.length &&
        kept.at(-1 - suffixLength) === input.at(-1 - suffixLength)
      ) {
        suffixLength += 1;
      }
      expect(suffixLength).toBeGreaterThan(3);
      const note = kept.slice(500, -suffixLength);
      expect(note.length).toBeGreaterThan(0);
      const inputPoints = new Set(input);
      expect(note.some((point) => inputPoints.has(point))).toBe(false);
    }
  });

  test("keeps both ends of a 1 MiB log and replaces malformed bytes in short output", async () => {
    const start = "=== RUN   TestP\n";
    const end = "--- FAIL: TestP\n";
    const log = `${start}${"x".repeat(1_048_576 - start.length - end.length)}${end}`;
    const kept = await postObserved(log);
    expect([...kept]).toHaveLength(2_000);
    expect(kept.startsWith(log.slice(0, 500))).toBe(true);
    expect(kept.endsWith(end)).toBe(true);
    expect(await postObserved(Buffer.of(0x61, 0x00, 0x62, 0xff, 0x63))).toBe("a\uFFFDb\uFFFDc");
    expect(await postObserved("a\u0000b")).toBe("a\uFFFDb");
  });

  test("what a result keeps of observed has each NUL replaced, which Dispatch cannot store", () => {
    expect(observedAsKept("a\u0000b\u0000")).toBe("a\uFFFDb\uFFFD");
  });

  test("a --reason-file with a NUL, in UTF-8 or before a byte that is not, or with invalid UTF-8 exits 1, names the first such character, and sends nothing", async () => {
    const rows: [content: Buffer, named: string][] = [
      [
        Buffer.from([0x61, 0x00, 0x62]),
        "NUL_CHARACTER: reason holds a NUL character (U+0000) at character 2",
      ],
      [
        Buffer.from([0x61, 0x00, 0x62, 0xff, 0x63]),
        "NUL_CHARACTER: reason holds a NUL character (U+0000) at character 2",
      ],
      [
        Buffer.from([0x61, 0xff, 0x62]),
        "INVALID_UTF8: reason holds a byte that is not UTF-8 (0xFF) at character 2",
      ],
    ];
    const outcomes: unknown[] = [];
    for (const [content, named] of rows) {
      const file = join(stateDir, "reason-unstorable.txt");
      writeFileSync(file, content);
      const ran = await run([...record, "--reason-file", file]);
      outcomes.push({
        code: ran.code,
        named: ran.stdout.includes(named),
        stderr: ran.stderr,
        sent: seen.length,
      });
    }
    expect(outcomes).toEqual(rows.map(() => ({ code: 1, named: true, stderr: "", sent: 0 })));
  });

  test("an observed file one byte past 1,048,576 exits 2, names the flag and the bound, and sends nothing", async () => {
    const log = join(stateDir, "observed-over.txt");
    writeFileSync(log, `=== RUN   TestP\n${"x".repeat(1024 * 1024 - 32 + 1)}--- FAIL: TestP\n`);
    const ran = await run([...record, "--observed-file", log]);
    expect({
      code: ran.code,
      flag: ran.stdout.includes("--observed-file"),
      bound: ran.stdout.includes("1,048,576"),
      stderr: ran.stderr,
      sent: seen.length,
    }).toEqual({ code: 2, flag: true, bound: true, stderr: "", sent: 0 });
  });
});

describe("result's observed text keeps each NUL and each invalid UTF-8 sequence as U+FFFD", () => {
  const contents: [name: string, bytes: Buffer, kept: string][] = [
    ["not UTF-8", Buffer.from([0x61, 0x00, 0x62, 0xff, 0x63, 0xe2, 0x82]), "a\uFFFDb\uFFFDc\uFFFD"],
    ["UTF-8 with a NUL", Buffer.from("a\u0000b", "utf8"), "a\uFFFDb"],
  ];
  const forms: [name: string, words: string[]][] = [
    ["--issue", ISSUE],
    ["--project", PROJECT],
  ];

  test("read from a file, for a path and for -, in the --issue form and the --project form", () => {
    const observed: Record<string, unknown> = {};
    const expected: Record<string, string> = {};
    for (const [content, bytes, kept] of contents) {
      const file = join(makeDirectory(), "observed.txt");
      writeFileSync(file, bytes);
      for (const [name, words] of forms) {
        for (const path of [file, "-"]) {
          const key = `${content}, ${name} ${path === "-" ? "-" : "path"}`;
          const parsed = parseCommand(
            [...words, "--commit", SPEC_COMMIT, "--observed-file", path],
            { readText: (read, bound) => readFileText(read, bound, () => bytes) }
          );
          observed[key] = parsed.kind === "call" ? parsed.args["observed"] : parsed;
          expected[key] = kept;
        }
      }
    }
    expect(Object.keys(observed)).toHaveLength(8);
    expect(observed).toEqual(expected);
  });

  test("given inline, in the --issue form and the --project form, as a separate value and after =", () => {
    const observed: Record<string, unknown> = {};
    for (const [name, words] of forms) {
      for (const given of [["--observed", "a\u0000b\u0000"], ["--observed=a\u0000b\u0000"]]) {
        const parsed = parseCommand([...words, "--commit", SPEC_COMMIT, ...given], {
          readText: () => {
            throw new Error("no file is read");
          },
        });
        observed[`${name} ${given.length === 1 ? "=" : "value"}`] =
          parsed.kind === "call" ? parsed.args["observed"] : parsed;
      }
    }
    expect(observed).toEqual({
      "--issue value": "a\uFFFDb\uFFFD",
      "--issue =": "a\uFFFDb\uFFFD",
      "--project value": "a\uFFFDb\uFFFD",
      "--project =": "a\uFFFDb\uFFFD",
    });
  });

  test("given inline, the --issue form sends U+FFFD and the --project dry run prints it", async () => {
    const sent = await run(
      [...ISSUE, "--commit", SPEC_COMMIT, "--observed", "a\u0000b"],
      "session"
    );
    const posted = seen.filter(({ route }) => route === "POST /api/v2/issues/DSP-1/results");
    const dry = await run([...record, "--observed", "a\u0000b", "--dry-run"]);
    expect(
      {
        sent: sent.code,
        observed: posted.map(({ body }) => observedOf(body)),
        dry: dry.code,
        printed: dry.stdout.includes('"observed": "a\uFFFDb"'),
      },
      sent.stdout
    ).toEqual({ sent: 0, observed: ["a\uFFFDb"], dry: 0, printed: true });
  });

  test("the 1,048,576-byte bound comes first: 1,048,577 bytes that are not UTF-8 are refused with the bound", () => {
    const file = join(makeDirectory(), "observed-over.txt");
    writeFileSync(file, Buffer.alloc(1_048_577, 0xff));
    const parsed = parseCommand([...ISSUE, "--commit", SPEC_COMMIT, "--observed-file", file], {
      readText: readFileText,
    });
    const problems = parsed.kind === "refused" ? parsed.problems : [];
    expect({
      kind: parsed.kind,
      count: problems.length,
      named: problems.some(
        (problem) => problem.includes("--observed-file") && problem.includes("1,048,576")
      ),
    }).toEqual({ kind: "refused", count: 1, named: true });
  });
});
