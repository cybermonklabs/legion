import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { closeSync, openSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { commandFlags, commandName, parseCommand } from "../dispatch-command";
import { FileTooLongError, REQUEST_BOUND, readFileText } from "../dispatch-file-text";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const BOUND = 1_048_576;
const BOUND_TEXT = "1,048,576";
const UPLOAD_BYTES = 26_214_400;
const UPLOAD_TEXT = "26,214,400";
const UPLOAD_FLAGS = ["artifact --content-file", "api --body-file"];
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
    expect(readFileText("-", REQUEST_BOUND, stdin(BOUND))).toHaveLength(BOUND);
    expect(thrownBy(() => readFileText("-", REQUEST_BOUND, stdin(BOUND + 1)))).toBeInstanceOf(
      FileTooLongError
    );
    expect(asked).toEqual([BOUND + 1, BOUND + 1]);
  });

  test("/dev/zero is refused once it has given 1,048,577 bytes", () => {
    expect(thrownBy(() => readFileText("/dev/zero"))).toBeInstanceOf(FileTooLongError);
  });
});

describe("every -file flag of every command", () => {
  test("refuses one byte past the bound of the request that carries it, with one problem that names the flag and the bound, and takes the bound", () => {
    let flags = 0;
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      for (const flag of commandFlags(spec.name).filter((name) => name.endsWith("-file"))) {
        flags += 1;
        const upload = UPLOAD_FLAGS.includes(`${words.join(" ")} ${flag}`);
        const [bytes, text] = upload ? [UPLOAD_BYTES, UPLOAD_TEXT] : [BOUND, BOUND_TEXT];
        const given = (length: number) =>
          parseCommand([...words, flag, "-"], {
            readText: (path, bound) =>
              readFileText(path, bound, () => new Uint8Array(length).fill(0x61)),
          });
        const over = given(bytes + 1);
        const problems = over.kind === "refused" ? over.problems : [];
        expect(
          problems.filter((problem) => problem.includes(flag) && problem.includes(text)),
          `${words.join(" ")} ${flag}`
        ).toHaveLength(1);
        const whole = given(bytes);
        expect(
          (whole.kind === "refused" ? whole.problems : []).filter((problem) =>
            problem.includes("the most one Dispatch")
          ),
          `${words.join(" ")} ${flag}`
        ).toEqual([]);
      }
    }
    expect(flags).toBeGreaterThan(100);
  });
});

const TOKEN = fixtureSecret("dfb");
const BIN = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");
const requests: string[] = [];
let serverPort = 0;
let stopServer = (): void => {};
beforeAll(() => {
  const server = Bun.serve({
    port: 0,
    fetch: async (request: Request) => {
      const url = new URL(request.url);
      await request.arrayBuffer();
      requests.push(`${request.method} ${url.pathname}`);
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
    return { code, output: stdout + stderr };
  } finally {
    closeSync(stdin);
  }
}

describe("the command against a server that records every request", () => {
  test("each stdin path on --body-file, with /dev/zero as stdin, exits 2 before any request and names the flag and the bound", async () => {
    for (const path of STDIN_PATHS) {
      requests.length = 0;
      const result = await run(["comment", "--issue", "DSP-1", "--body-file", path], "/dev/zero");
      expect(result.code, path).toBe(2);
      expect(result.output, path).toContain("--body-file");
      expect(result.output, path).toContain(BOUND_TEXT);
      expect(requests, path).toEqual([]);
    }
  });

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
    expect(result.output).toContain("--anchor-json-file");
    expect(result.output).toContain(BOUND_TEXT);
    expect(requests).toEqual([]);
  });

  test("an upload's --content-file given /dev/zero exits 2 before any request and names the flag and the upload bound", async () => {
    const result = await run(
      ["artifact", "--issue", "DSP-1", "--name", "notes.txt", "--content-file", "/dev/zero"],
      "/dev/null"
    );
    expect(result.code).toBe(2);
    expect(result.output).toContain("--content-file");
    expect(result.output).toContain(UPLOAD_TEXT);
    expect(requests).toEqual([]);
  });

  test("a body file of 1,048,576 bytes is sent", async () => {
    const whole = join(makeDirectory(), "whole.txt");
    writeFileSync(whole, "a".repeat(BOUND));
    const result = await run(["comment", "--issue", "DSP-1", "--body-file", whole], "/dev/null");
    expect(result.output).not.toContain(BOUND_TEXT);
    expect(requests).toContain("POST /api/v1/issues/DSP-1/comments");
  });
});
