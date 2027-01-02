import { afterAll, beforeAll, beforeEach, describe, expect, spyOn, test } from "bun:test";
import { createHash } from "node:crypto";
import * as fs from "node:fs";
import { closeSync, openSync, truncateSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { commandFlags, commandName, parseCommand } from "../dispatch-command";
import { FileTooLongError, readFileText } from "../dispatch-file-text";
import { schemaFileFlags, schemaFlagsWithoutAFile } from "./file-flags";
import { settledFetchAttempts, trackFetch } from "./tracked-fetch";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

trackFetch();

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
    expect(named).toHaveLength(257);
    expect(named).toContain("issue --components-json-file");
    expect([...named].sort()).toEqual([...declared].sort());
  });

  test("JSON string values may equal any standard-input path", () => {
    for (const path of ["/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"]) {
      const json = JSON.stringify(path);
      for (const argv of [["--components-json", json], [`--components-json=${json}`]]) {
        const parsed = parseCommand(["issue", ...argv], {
          readText: () => {
            throw new Error("inline JSON does not read a file");
          },
        });
        expect(parsed, argv.join(" ")).toEqual({
          kind: "call",
          tool: "dispatch_issue",
          args: { components: path },
          dryRun: false,
        });
      }
    }
  });

  test("fields without a file twin refuse the file flag", () => {
    const rows = schemaFlagsWithoutAFile();
    expect(rows.length).toBeGreaterThan(0);
    for (const { words, flag, label } of rows) {
      const parsed = parseCommand([...words, flag, "notes.txt"], {
        readText: () => {
          throw new Error("no file is read");
        },
      });
      expect(parsed.kind === "refused" ? parsed.problems : [], label).toContain(
        `unknown flag ${flag}`
      );
    }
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

  // SLOW(>=2s): the real reader takes over 680 MiB across both sizes.
  test("every flag counts exact bytes and refuses a longer named file before any request", async () => {
    const directory = makeDirectory();
    const over = join(directory, "over");
    const whole = join(directory, "whole");
    writeFileSync(over, "");
    truncateSync(over, API_BYTES + 65_536);
    const read = fs.readSync;
    let counted = 0;
    const counter = spyOn(fs, "readSync").mockImplementation(((
      fd: number,
      buffer: Uint8Array,
      offset: number,
      length: number,
      position: number | null
    ) => {
      const got = read(fd, buffer, offset, length, position);
      const path = fs.readlinkSync(`/proc/self/fd/${fd}`);
      if (path === whole || path === over) counted += got;
      return got;
    }) as typeof fs.readSync);
    try {
      writeFileSync(whole, "");
      let size = 0;
      for (const { words, flag, label } of schemaFileFlags()) {
        const [bytes, text] = boundOf(label);
        if (size !== bytes) {
          truncateSync(whole, bytes);
          size = bytes;
        }
        const requestCount = requests.length;
        counted = 0;
        const refused = await runEntry([...words, flag, over], directory);
        expect(refused.code, label).toBe(2);
        expect(refused.stdout, label).toContain(`- ${flag} could not read `);
        expect(refused.stdout, label).toContain(text);
        expect(refused.stderr, label).toBe("");
        expect(counted, label).toBe(bytes + 1);
        expect({ attempts: refused.attempts, requests: requests.length }, label).toEqual({
          attempts: 0,
          requests: requestCount,
        });

        counted = 0;
        const accepted = await runEntry([...words, flag, whole], directory);
        expect(accepted.stdout, label).not.toContain(text);
        expect(accepted.stderr, label).not.toContain(text);
        expect(counted, label).toBe(bytes);
      }
    } finally {
      counter.mockRestore();
    }
  }, 45_000);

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
const contentTypes: string[] = [];
let serverPort = 0;
let stopServer = (): void => {};
beforeAll(() => {
  const server = Bun.serve({
    port: 0,
    maxRequestBodySize: API_BYTES * 2,
    fetch: async (request: Request) => {
      const url = new URL(request.url);
      const index = requests.push(`${request.method} ${url.pathname}${url.search}`) - 1;
      contentTypes[index] = request.headers.get("content-type") ?? "";
      bodies[index] = Buffer.from(await request.arrayBuffer());
      if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
      if (request.method === "GET" && url.pathname === "/api/v2/limit-set") {
        return Response.json({
          block_units: 32_000,
          item_blocks: 32_768,
          ask_options: 8,
          ask_units: 32_000,
          ask_question_units: 1_000,
          approval_summary_units: 1_000,
          event_body_units: 32_000,
          request_bytes: 1_048_576,
          document_bytes: 1_048_576,
          handoff_bytes: 262_144,
          file_bytes: 26_214_400,
          file_too_large: "the file is too large",
        });
      }
      if (request.method === "GET" && url.pathname.endsWith("/artifacts")) {
        return Response.json([]);
      }
      if (
        request.method === "POST" &&
        url.pathname === "/api/v1/issues/DSP-1/artifacts" &&
        contentTypes[index]?.startsWith("application/json")
      ) {
        return Response.json({ received: true });
      }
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
  contentTypes.length = 0;
});

function environment(home: string): Record<string, string> {
  return {
    PATH: process.env["PATH"] ?? "",
    HOME: home,
    DISPATCH_URL: `http://127.0.0.1:${serverPort}`,
    DISPATCH_TOKEN: TOKEN,
    DISPATCH_STATE_DIR: home,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: "ses-1",
    ...bunCacheOff,
  };
}

async function runEntry(
  argv: readonly string[],
  home: string,
  readText: typeof readFileText = readFileText
) {
  let stdout = "";
  let stderr = "";
  await settledFetchAttempts();
  const code = await runDispatchCli(argv, environment(home), {
    stdout: (text) => {
      stdout += text;
    },
    stderr: (text) => {
      stderr += text;
    },
    readText,
    cwd: home,
  });
  return { code, stdout, stderr, attempts: await settledFetchAttempts() };
}

async function run(argv: readonly string[], stdinPath: string) {
  const home = makeDirectory();
  const stdin = openSync(stdinPath, "r");
  try {
    const child = Bun.spawn([process.execPath, BIN, ...argv], {
      stdin,
      stdout: "pipe",
      stderr: "pipe",
      env: environment(home),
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

const SEND_FROM_FILE = `
import { closeSync, openSync } from "node:fs";
import { runDispatchCli } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-cli.ts"))};
import { readFileText } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-file-text.ts"))};
closeSync(0);
for (const { argv, file } of JSON.parse(process.argv[1])) {
  const stdin = openSync(file, "r");
  try {
    if (stdin !== 0) throw new Error("the input did not reopen as standard input");
    await runDispatchCli(argv, process.env, {
      cwd: process.env.HOME,
      readText: readFileText,
      stdout: () => {},
      stderr: () => {},
    });
  } finally {
    closeSync(stdin);
  }
}
`;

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

  for (const [length, prefix] of [
    [64, "\u0000"],
    [1_048_577, "\uFEFF"],
    [27_262_976, "\uFEFF"],
  ] as const) {
    test(`api --body-file sends all ${length.toLocaleString("en-US")} bytes from either source`, async () => {
      const route = "POST /api/v1/issues/DSP-1/artifacts";
      const argv = ["api", "--method", "POST", "--path", "/api/v1/issues/DSP-1/artifacts"];
      const head = `${prefix}{"name":"notes.txt","content":"é`;
      const tail = '"}   \r\n';
      const body = `${head}${"a".repeat(length - Buffer.byteLength(head + tail))}${tail}`;
      const file = join(makeDirectory(), "body.json");
      writeFileSync(file, body);
      for (const path of [file, "-"]) {
        requests.length = 0;
        const result = await run([...argv, "--body-file", path], file);
        expect(result.code, result.stdout).toBe(0);
        const received = bodies[requests.indexOf(route)];
        expect(received === undefined ? requests : [received.length, sha256(received)]).toEqual([
          length,
          sha256(body),
        ]);
      }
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

describe("boundary and payload checks against the same request recorder", () => {
  const markdown = ["artifact", "--issue", "DSP-1", "--name", "notes.md"];

  test("Markdown at 1 MiB reaches the server and an extra UTF-8 byte refuses on stdout", async () => {
    const home = makeDirectory();
    const file = join(home, "notes.md");
    const atLimit = "é".repeat(524_288);
    for (const [length, input] of [
      [1_048_576, atLimit],
      [1_048_577, `${atLimit}x`],
      [26_214_400, "x".repeat(26_214_400)],
    ] as const) {
      writeFileSync(file, input);
      const forms: (() => Promise<{
        code: number;
        stdout: string;
        stderr: string;
        attempts?: number;
      }>)[] = [
        () => runEntry([...markdown, "--content-file", file], home),
        () => run([...markdown, "--content-file", "-"], file),
      ];
      if (length < 26_214_400) forms.push(() => runEntry([...markdown, "--content", input], home));
      for (const call of forms) {
        requests.length = 0;
        const { attempts, ...result } = await call();
        if (length === 1_048_576) {
          expect(requests).toContain("POST /api/v2/markdown-round-trips");
          expect(result.stdout).not.toContain("CAP_EXCEEDED");
        } else {
          expect(result).toEqual({
            code: 1,
            stdout:
              "CAP_EXCEEDED: a markdown document is at most 1 MiB; a larger file is stored as a binary artifact under another content type\n",
            stderr: "",
          });
          expect({ attempts: attempts ?? 0, requests }).toEqual({ attempts: 0, requests: [] });
        }
      }
    }
  }, 45_000);

  test("dispatch limits prints the same ordinary byte limit named by the refusal", async () => {
    const home = makeDirectory();
    const result = await runEntry(["limits"], home);
    expect(result.code, JSON.stringify({ result, requests })).toBe(0);
    expect(result.stdout).toContain("One request: 1,048,576 bytes");
    expect(requests).toContain("GET /api/v2/limit-set");
    const over = join(home, "over");
    writeFileSync(over, Buffer.alloc(1_048_577, 0x20));
    requests.length = 0;
    const refused = await runEntry(["search", "--query-file", over], home);
    expect(refused.code).toBe(2);
    expect(refused.stdout).toContain("1,048,576");
    expect(refused.stderr).toBe("");
    expect({ attempts: refused.attempts, requests }).toEqual({ attempts: 0, requests: [] });
  });

  test("the upload flags send the same file bytes before and above 1 MiB", async () => {
    const home = makeDirectory();
    const signature = Buffer.from("89504e470d0a1a0a0000000d49484452", "hex");
    for (const [filename, argv] of [
      ["upload.bin", ["artifact", "--issue", "DSP-1", "--name", "upload.bin", "--path"]],
      ["upload.png", ["comment", "--issue", "DSP-1", "--body", "image", "--image"]],
    ] as const) {
      const file = join(home, filename);
      for (const size of [64, 1_048_577]) {
        const bytes = Buffer.alloc(size, 0x61);
        signature.copy(bytes);
        bytes[size - 1] = 0x7a;
        writeFileSync(file, bytes);
        requests.length = 0;
        const result = await runEntry([...argv, file], home);
        const upload = requests.findIndex((route) => /^POST .*\/artifacts$/.test(route));
        expect(upload, JSON.stringify({ result, requests })).toBeGreaterThanOrEqual(0);
        const raw = bodies[upload];
        if (raw === undefined) throw new Error("the multipart request has no captured body");
        const form = await new Response(new Uint8Array(raw), {
          headers: { "content-type": contentTypes[upload] ?? "" },
        }).formData();
        const sent = form.get("file");
        if (!(sent instanceof File)) throw new Error("the multipart request has no file");
        expect(sent.name).toBe(filename);
        expect([sent.size, sha256(new Uint8Array(await sent.arrayBuffer()))]).toEqual([
          size,
          sha256(bytes),
        ]);
      }
    }
    const oversized = join(home, "oversized.png");
    writeFileSync(oversized, signature);
    truncateSync(oversized, 26_214_401);
    requests.length = 0;
    const result = await runEntry(
      ["comment", "--issue", "DSP-1", "--body", "image", "--image", oversized],
      home
    );
    expect(result.code).toBe(2);
    expect({ attempts: result.attempts, requests }).toEqual({ attempts: 0, requests: [] });
  });

  test("accepted text and JSON produce equal payloads as named files and through each stdin spelling", async () => {
    const directory = makeDirectory();
    const comment = ["comment", "--issue", "DSP-1"];
    const issue = ["issue", "--project", "DSP", "--title", "Sample"];
    const text = "First marker\nDistinct end marker\n";
    const components = { mode: "none", reason: "Distinct end marker" };
    const cases = [
      [comment, "--body-file", text, "POST /api/v1/issues/DSP-1/comments", { body: text }],
      [
        issue,
        "--components-json-file",
        JSON.stringify(components),
        "POST /api/v2/issues",
        { components },
      ],
    ] as const;
    const calls = cases.flatMap(([argv, flag, bytes, route, payload], index) => {
      const file = join(directory, `fixture-${index}`);
      writeFileSync(file, bytes);
      return [file, ...STDIN_PATHS].flatMap((path) =>
        [[flag, path], [`${flag}=${path}`]].map((given) => ({
          argv: [...argv, ...given],
          file,
          route,
          payload,
        }))
      );
    });
    const child = Bun.spawn(
      [
        process.execPath,
        "-e",
        SEND_FROM_FILE,
        JSON.stringify(calls.map(({ argv, file }) => ({ argv, file }))),
      ],
      { stdin: "ignore", stderr: "pipe", env: environment(directory), timeout: 15_000 }
    );
    const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    expect(code, stderr).toBe(0);
    const posts = requests.flatMap((route, index) =>
      route.startsWith("POST ") ? [{ route, body: bodies[index] }] : []
    );
    expect(posts.map(({ route }) => route)).toEqual(calls.map(({ route }) => route));
    for (const [index, { argv, payload }] of calls.entries()) {
      expect(JSON.parse(posts[index]?.body?.toString() ?? "{}"), argv.join(" ")).toMatchObject(
        payload
      );
    }
  }, 20_000);
});

test("the raw size refusal precedes bad-byte decoding, and help still takes precedence", async () => {
  const home = makeDirectory();
  const file = join(home, "input");
  const rows = [
    ["comment --body-file", ["comment", "--issue", "DSP-1"], "--body-file"],
    [
      "issue --components-json-file",
      ["issue", "--project", "DSP", "--title", "Example"],
      "--components-json-file",
    ],
    ["result --observed-file", ["result", "--issue", "DSP-1"], "--observed-file"],
    [
      "api --body-file",
      ["api", "--method", "POST", "--path", "/api/v1/issues/DSP-1/artifacts"],
      "--body-file",
    ],
  ] as const;
  for (const [label, words, flag] of rows) {
    const [bound, text] = boundOf(label);
    const bytes = Buffer.alloc(bound + 1, 0x61);
    bytes[1] = 0;
    bytes[2] = 0xff;
    bytes[bound] = 0xfe;
    writeFileSync(file, bytes);
    for (const path of [file, "-"]) {
      const argv = [...words, flag, path];
      const call = await runEntry(argv, home, (source, cap) =>
        readFileText(source, cap, () => bytes)
      );
      expect(call.code, label).toBe(2);
      expect(call.stdout, label).toContain(`- ${flag} could not read `);
      expect(call.stdout, label).toContain(text);
      expect(call.stderr, label).toBe("");
      expect({ attempts: call.attempts, requests }, label).toEqual({ attempts: 0, requests: [] });
    }
  }
  const argv = ["comment", "--issue", "DSP-1", "--body-file"];
  for (const bytes of [undefined, Buffer.of(0), Buffer.of(0xff), Buffer.alloc(1_048_577, 0x61)]) {
    const path = bytes === undefined ? join(home, "missing") : file;
    if (bytes !== undefined) writeFileSync(path, bytes);
    const args = [...argv, path];
    const bad = await runEntry(args, home);
    const help = await runEntry([...args, "--help"], home);
    expect(bad.code).not.toBe(0);
    expect(help.code).toBe(0);
    expect(help.stdout).toContain("--body-file");
    expect(help.stderr).toBe("");
    expect({ attempts: [bad.attempts, help.attempts], requests }).toEqual({
      attempts: [0, 0],
      requests: [],
    });
  }
}, 45_000);

test("the same valid invocation sends short input and refuses its padded input before a request", async () => {
  const home = makeDirectory();
  const file = join(home, "value");
  const attachment = join(home, "data.bin");
  writeFileSync(attachment, "small attachment");
  const rows = [
    [["comment", "--issue", "DSP-1", "--body-file"], "Short comment\n"],
    [
      ["issue", "--project", "DSP", "--title", "Example", "--components-json-file"],
      '{"mode":"none","reason":"fixture"}',
    ],
    [["plans", "--project", "DSP", "--since-file"], "2026-12-31T00:00:00Z"],
    [["issues", "--project-file"], "DSP"],
    [
      ["requirement", "--issue", "DSP-1", "--text", "A requirement", "--under-file"],
      "dispatch://DSP-1/comment/11111111-1111-4111-8111-111111111111",
    ],
    [["issues", "--parent-file"], "DSP-1"],
    [["artifact", "--issue", "DSP-1", "--force", "--path", attachment, "--name-file"], "file.bin"],
    [
      [
        "artifact",
        "--issue",
        "DSP-1",
        "--force",
        "--path",
        attachment,
        "--name",
        "file.bin",
        "--summary-file",
      ],
      "Summary",
    ],
  ] as const;
  for (const [argv, input] of rows) {
    const label = argv.join(" ");
    writeFileSync(file, input);
    requests.length = 0;
    const sent = await runEntry([...argv, file], home);
    expect(
      requests.filter((route) => !route.endsWith("/whoami")).length,
      JSON.stringify({ label, sent })
    ).toBeGreaterThan(0);
    expect(sent.attempts, label).toBeGreaterThan(0);
    writeFileSync(file, input.padEnd(1_048_577, " "));
    requests.length = 0;
    const refused = await runEntry([...argv, file], home);
    expect(refused.code, label).toBe(2);
    expect(refused.stdout, label).toContain(`- ${argv.at(-1)} could not read `);
    expect(refused.stdout, label).toContain("1,048,576");
    expect(refused.stderr, label).toBe("");
    expect({ attempts: refused.attempts, requests }, label).toEqual({ attempts: 0, requests: [] });
  }
}, 45_000);
