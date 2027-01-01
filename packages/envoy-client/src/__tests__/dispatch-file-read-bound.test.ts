import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { closeSync, openSync, truncateSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { commandFlags, commandName, parseCommand } from "../dispatch-command";
import { FileTooLongError, readFileText } from "../dispatch-file-text";
import { schemaFileFlags, schemaFlagsWithoutAFile } from "./file-flags";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const BOUND = 1_048_576;
const BOUND_TEXT = "1,048,576";
const OBJECT_BYTES = 26_214_400;
const OBJECT_TEXT = "26,214,400";
const API_BYTES = 27_262_976;
const API_TEXT = "27,262,976";
const LARGER_BOUNDS: Record<string, [bytes: number, text: string]> = {
  "artifact --content-file": [OBJECT_BYTES, OBJECT_TEXT],
  "api --body-file": [API_BYTES, API_TEXT],
};

function boundOf(command: string): [bytes: number, text: string] {
  return LARGER_BOUNDS[command] ?? [BOUND, BOUND_TEXT];
}
const STDIN_PATHS = ["-", "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"] as const;
const makeDirectory = temporaryDirectories("dispatch-file-read-bound");

function thrownBy(read: () => unknown): unknown {
  try {
    read();
  } catch (error) {
    return error;
  }
  return undefined;
}

describe("readFileText stops one byte past the request bound", () => {
  test("a file of 1,048,576 bytes is read whole, and one of 1,048,577 bytes is refused with the bound", () => {
    const directory = makeDirectory();
    const whole = join(directory, "whole.txt");
    const over = join(directory, "over.txt");
    writeFileSync(whole, "a".repeat(BOUND));
    writeFileSync(over, "a".repeat(BOUND + 1));
    expect(readFileText(whole)).toHaveLength(BOUND);
    const refused = thrownBy(() => readFileText(over));
    expect(refused).toBeInstanceOf(FileTooLongError);
    expect((refused as Error).message).toContain(BOUND_TEXT);
  });

  test("stdin given as - is asked for at most 1,048,577 bytes, and 1,048,576 of them pass", () => {
    const asked: number[] = [];
    const stdin = (length: number) => (limit?: number) => {
      asked.push(limit ?? -1);
      return new Uint8Array(length).fill(0x61);
    };
    expect(readFileText("-", BOUND, stdin(BOUND))).toHaveLength(BOUND);
    expect(thrownBy(() => readFileText("-", BOUND, stdin(BOUND + 1)))).toBeInstanceOf(
      FileTooLongError
    );
    expect(asked).toEqual([BOUND + 1, BOUND + 1]);
  });

  test("/dev/zero is refused once it has given 1,048,577 bytes", () => {
    expect(thrownBy(() => readFileText("/dev/zero"))).toBeInstanceOf(FileTooLongError);
  });
});

describe("the -file flags that the tool schemas name", () => {
  test("each text field of a tool's schema is read by --<field>-file and each JSON field by --<field>-json-file, and these are the command's -file flags", () => {
    const declared = dispatchToolSpecs.flatMap((spec) =>
      commandFlags(spec.name)
        .filter((flag) => flag.endsWith("-file"))
        .map((flag) => `${commandName(spec.name)} ${flag}`)
    );
    const named = schemaFileFlags().map((row) => row.label);
    expect(named.length).toBeGreaterThan(250);
    expect([...named].sort()).toEqual([...declared].sort());
  });

  test("config takes its fields as words and --project as given, and an options list is given by --option or --options-json, so none of them reads a file", () => {
    const refused: Record<string, boolean> = {};
    for (const row of schemaFlagsWithoutAFile()) {
      const parsed = parseCommand([...row.words, row.flag, "notes.txt"], {
        readText: () => {
          throw new Error("no file is read");
        },
      });
      refused[row.label] =
        parsed.kind === "refused" && parsed.problems.includes(`unknown flag ${row.flag}`);
    }
    expect(refused).toEqual({
      "ask --options-json-file": true,
      "edit-ask --options-json-file": true,
      "config --action-file": true,
      "config --setting-file": true,
      "config --value-file": true,
      "config --project-file": true,
    });
  });

  test("each refuses one byte past the bound of the request that carries it, with one problem that names the flag and the bound, and takes the bound", () => {
    const filled = new Uint8Array(API_BYTES + 1).fill(0x61);
    for (const { words, flag, label } of schemaFileFlags()) {
      const [bytes, text] = boundOf(label);
      const read: number[] = [];
      const given = (length: number) => {
        read.length = 0;
        const parsed = parseCommand([...words, flag, "-"], {
          readText: (path, bound) => {
            const kept = readFileText(path, bound, () => filled.subarray(0, length));
            read.push(kept.length);
            return kept;
          },
        });
        return parsed.kind === "refused" ? parsed.problems : [];
      };
      const problems = given(bytes + 1);
      expect(
        problems.filter((problem) => problem.includes(flag) && problem.includes(text)),
        label
      ).toHaveLength(1);
      const under = given(bytes - 1).length;
      const whole = given(bytes);
      expect({ read, problems: whole.length }, label).toEqual({ read: [bytes], problems: under });
    }
  });

  // SLOW(>=2s): the reads across all schema flags take about 344 MiB from a sparse file.
  test("each file flag refuses a 1 TiB sparse regular file with its own bound", () => {
    const sparse = join(makeDirectory(), "sparse");
    writeFileSync(sparse, "");
    truncateSync(sparse, 2 ** 40);
    for (const { words, flag, label } of schemaFileFlags()) {
      const [, text] = boundOf(label);
      const parsed = parseCommand([...words, flag, sparse], { readText: readFileText });
      const problems = parsed.kind === "refused" ? parsed.problems : [];
      expect(
        problems.filter((problem) => problem.includes(flag) && problem.includes(text)),
        label
      ).toHaveLength(1);
    }
  }, 15_000);

  test("every flag whose bare - refusal names a -file twin has that twin", () => {
    let pointed = 0;
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      const flags = commandFlags(spec.name);
      for (const flag of flags) {
        const parsed = parseCommand([...words, flag, "-"], {
          readText: () => {
            throw new Error("the test gives no file");
          },
        });
        const problems = parsed.kind === "refused" ? parsed.problems : [];
        if (!problems.some((problem) => problem.includes(` ${flag}-file -`))) continue;
        pointed += 1;
        expect(flags, `${words.join(" ")} ${flag}`).toContain(`${flag}-file`);
      }
    }
    expect(pointed).toBeGreaterThan(100);
  });
});

describe("the flags whose bound is not one request's, at the bound and one byte past it", () => {
  const rows: [command: string, words: string[], field: string, bytes: number, text: string][] = [
    [
      "artifact --content-file",
      ["artifact", "--issue", "DSP-1", "--name", "notes.txt", "--content-file"],
      "content",
      OBJECT_BYTES,
      OBJECT_TEXT,
    ],
    [
      "api --body-file",
      ["api", "--method", "POST", "--path", "/api/v1/issues/DSP-1/comments", "--body-file"],
      "body",
      API_BYTES,
      API_TEXT,
    ],
    [
      "artifact --summary-file",
      ["artifact", "--issue", "DSP-1", "--name", "notes.txt", "--content", "x", "--summary-file"],
      "summary",
      BOUND,
      BOUND_TEXT,
    ],
  ];

  test("each takes its bound whole and refuses one byte more, from a finite file and from stdin", () => {
    const seen: Record<string, unknown> = {};
    const expected: Record<string, unknown> = {};
    for (const [command, words, field, bytes, text] of rows) {
      const flag = words.at(-1) ?? "";
      for (const length of [bytes, bytes + 1]) {
        const file = join(makeDirectory(), "given.txt");
        writeFileSync(file, "a".repeat(length));
        for (const source of [file, "-"]) {
          const parsed = parseCommand([...words, source], {
            readText: (path, bound) =>
              readFileText(path, bound, () => new Uint8Array(length).fill(0x61)),
          });
          const key = `${command} ${length} from ${source === "-" ? "stdin" : "a file"}`;
          const value = parsed.kind === "call" ? parsed.args[field] : undefined;
          seen[key] =
            parsed.kind === "call"
              ? typeof value === "string"
                ? value.length
                : value
              : parsed.kind === "refused"
                ? parsed.problems.filter(
                    (problem) => problem.includes(flag) && problem.includes(text)
                  ).length
                : parsed.kind;
          expected[key] = length === bytes ? bytes : 1;
        }
      }
    }
    expect(Object.keys(seen)).toHaveLength(12);
    expect(seen).toEqual(expected);
  });
});

const TOKEN = fixtureSecret("dfb");
const BIN = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");
const requests: string[] = [];
const bodies: Buffer[] = [];
let serverPort = 0;
let stopServer = (): void => {};
beforeAll(() => {
  const server = Bun.serve({
    port: 0,
    maxRequestBodySize: API_BYTES * 2,
    fetch: async (request: Request) => {
      const url = new URL(request.url);
      const index = requests.push(`${request.method} ${url.pathname}${url.search}`) - 1;
      bodies[index] = Buffer.from(await request.arrayBuffer());
      if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
      return Response.json(
        { code: "TEST_REFUSED", error: "the test server takes no write" },
        { status: 400 }
      );
    },
  });
  serverPort = server.port ?? 0;
  stopServer = () => server.stop(true);
});
afterAll(() => stopServer());
beforeEach(() => {
  requests.length = 0;
  bodies.length = 0;
});

async function run(argv: readonly string[], stdinPath: string) {
  const home = makeDirectory();
  const stdin = openSync(stdinPath, "r");
  try {
    const child = Bun.spawn([process.execPath, BIN, ...argv], {
      stdin,
      stdout: "pipe",
      stderr: "pipe",
      env: {
        PATH: process.env.PATH ?? "",
        HOME: home,
        DISPATCH_URL: `http://127.0.0.1:${serverPort}`,
        DISPATCH_TOKEN: TOKEN,
        DISPATCH_STATE_DIR: home,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: "ses-1",
        ...bunCacheOff,
      },
      timeout: 30_000,
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { code, stdout, stderr };
  } finally {
    closeSync(stdin);
  }
}

function sha256(bytes: Uint8Array | string): string {
  return createHash("sha256").update(bytes).digest("hex");
}

describe("the command against a server that records every request", () => {
  for (const path of STDIN_PATHS) {
    for (const given of [["--body-file", path], [`--body-file=${path}`]]) {
      test(`comment ${given.join(" ")} with /dev/zero as stdin exits 2 before any request and names the flag and the bound`, async () => {
        const result = await run(["comment", "--issue", "DSP-1", ...given], "/dev/zero");
        expect({
          code: result.code,
          named: result.stdout.includes("- --body-file ") && result.stdout.includes(BOUND_TEXT),
          stderr: result.stderr,
          requests,
        }).toEqual({ code: 2, named: true, stderr: "", requests: [] });
      });
    }
  }

  test("a JSON file twin given /dev/zero exits 2 before any request and names the flag and the bound", async () => {
    const result = await run(
      [
        "ask",
        "--issue",
        "DSP-1",
        "--question",
        "Which?",
        "--option",
        "A",
        "--option",
        "B",
        "--anchor-json-file",
        "/dev/zero",
      ],
      "/dev/null"
    );
    expect(result.code).toBe(2);
    expect(result.stdout).toContain("- --anchor-json-file ");
    expect(result.stdout).toContain(BOUND_TEXT);
    expect(result.stderr).toBe("");
    expect(requests).toEqual([]);
  });

  test("an upload's --content-file given /dev/zero exits 2 before any request and names the flag and the upload bound", async () => {
    const result = await run(
      ["artifact", "--issue", "DSP-1", "--name", "notes.txt", "--content-file", "/dev/zero"],
      "/dev/null"
    );
    expect(result.code).toBe(2);
    expect(result.stdout).toContain("- --content-file ");
    expect(result.stdout).toContain(OBJECT_TEXT);
    expect(result.stderr).toBe("");
    expect(requests).toEqual([]);
  });

  test("api --body-file given /dev/zero exits 2 before any request and names the flag and the bound of the upload routes", async () => {
    const result = await run(
      [
        "api",
        "--method",
        "POST",
        "--path",
        "/api/v1/issues/DSP-1/comments",
        "--body-file",
        "/dev/zero",
      ],
      "/dev/null"
    );
    expect(result.code, result.stdout).toBe(2);
    expect(result.stdout).toContain("- --body-file ");
    expect(result.stdout).toContain(API_TEXT);
    expect(result.stderr).toBe("");
    expect(requests).toEqual([]);
  });

  test("a body file of 1,048,576 bytes is sent whole", async () => {
    const text = `${"a".repeat(BOUND - 1)}z`;
    const whole = join(makeDirectory(), "whole.txt");
    writeFileSync(whole, text);
    const result = await run(["comment", "--issue", "DSP-1", "--body-file", whole], "/dev/null");
    expect(result.stdout).not.toContain(BOUND_TEXT);
    expect(result.stderr).not.toContain(BOUND_TEXT);
    const sent = bodies[requests.indexOf("POST /api/v1/issues/DSP-1/comments")]?.toString() ?? "{}";
    const request: unknown = JSON.parse(sent);
    const body =
      request !== null && typeof request === "object" && "body" in request
        ? request.body
        : undefined;
    expect(typeof body === "string" ? body.length : body).toBe(BOUND);
    expect(body === text).toBe(true);
  });

  for (const [length, holding] of [
    [40, "a NUL"],
    [API_BYTES, "letters"],
  ] as const) {
    test(`api --body-file sends ${length.toLocaleString("en-US")} bytes holding ${holding} as they are, the spaces and the newline at the end included`, async () => {
      const route = "POST /api/v1/issues/DSP-1/artifacts";
      const argv = ["api", "--method", "POST", "--path", "/api/v1/issues/DSP-1/artifacts"];
      const head = '{"name":"notes.txt","content":"';
      const tail = '"}   \n';
      const middle = length - head.length - tail.length;
      const body = `${head}${length === 40 ? "a\u0000".padEnd(middle, "a") : "a".repeat(middle)}${tail}`;
      const file = join(makeDirectory(), "body.json");
      writeFileSync(file, body);
      await run([...argv, "--body-file", file], "/dev/null");
      const received = bodies[requests.indexOf(route)];
      expect(received === undefined ? requests : [received.length, sha256(received)]).toEqual([
        length,
        sha256(body),
      ]);
    });
  }

  test("plans --since-file of 1,048,577 spaces, which the command would trim to no --since, exits 2 before any request and names the flag and the bound", async () => {
    const spaces = join(makeDirectory(), "since.txt");
    writeFileSync(spaces, " ".repeat(BOUND + 1));
    const result = await run(["plans", "--project", "INFRA", "--since-file", spaces], "/dev/null");
    expect({
      code: result.code,
      named: result.stdout.includes("- --since-file ") && result.stdout.includes(BOUND_TEXT),
      stderr: result.stderr,
      requests,
    }).toEqual({ code: 2, named: true, stderr: "", requests: [] });
  });

  test.each(["directory", "missing"] as const)(
    "a %s produces a read refusal only on stdout",
    async (kind) => {
      const path = kind === "directory" ? makeDirectory() : join(makeDirectory(), "missing");
      const result = await run(["comment", "--issue", "DSP-1", "--body-file", path], "/dev/null");
      expect(result.code).toBe(2);
      expect(result.stdout).toContain("- --body-file could not read ");
      expect(result.stderr).toBe("");
      expect(requests).toEqual([]);
    }
  );
});
