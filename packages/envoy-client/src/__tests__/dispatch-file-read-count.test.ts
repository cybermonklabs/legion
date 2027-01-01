import { describe, expect, test } from "bun:test";
import {
  closeSync,
  constants,
  openSync,
  readFileSync,
  readSync,
  truncateSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { schemaFileFlags } from "./file-flags";

const BOUNDS: Record<string, [bytes: number, text: string]> = {
  "artifact --content-file": [26_214_400, "26,214,400"],
  "api --body-file": [27_262_976, "27,262,976"],
};

function boundOf(label: string): [bytes: number, text: string] {
  return BOUNDS[label] ?? [1_048_576, "1,048,576"];
}

const STDIN_PATHS = ["-", "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"] as const;
const FIFO = "{fifo}";
const DEADLINE_MS = 30_000;
const makeDirectory = temporaryDirectories("dispatch-file-read-count");

const PARSES = `
import { readFileSync, readSync, writeSync } from "node:fs";
import { parseCommand } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-command.ts"))};
import { readFileText } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-file-text.ts"))};
const outcome = (argv) => {
  const parsed = parseCommand(argv, { readText: readFileText });
  if (parsed.kind === "refused") return { problems: parsed.problems };
  if (parsed.kind !== "call") return { kind: parsed.kind };
  const body = String(parsed.args.body);
  return { length: body.length, end: body.slice(-5) };
};
const cases = JSON.parse(readFileSync(process.argv[1], "utf8"));
`;

const ONE_CASE = `${PARSES}
writeSync(1, JSON.stringify(outcome(cases[0])));
`;

const AT_EACH_GO = `${PARSES}
const go = Buffer.alloc(1);
for (const argv of cases) {
  if (readSync(0, go, 0, 1, null) !== 1) break;
  writeSync(1, JSON.stringify(outcome(argv.map((word) => word.replace("${FIFO}", process.argv[2])))) + "\\n");
}
`;

const BY_OFFSET = `${PARSES}
const offset = () => Number(/^pos:\\s+(\\d+)$/m.exec(readFileSync("/proc/self/fdinfo/0", "utf8"))?.[1]);
const start = offset();
const counted = cases.map((argv) => {
  const before = offset();
  const result = outcome(argv);
  return { read: offset() - before, ...result };
});
writeSync(1, JSON.stringify({ start, counted }));
`;

const RUN_FROM_STDIN = `
import { closeSync, openSync, readFileSync, writeSync } from "node:fs";
import { readFileText } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-file-text.ts"))};
const cases = JSON.parse(readFileSync(process.argv[1], "utf8"));
const requests = [];
const pendingFetches = [];
globalThis.fetch = new Proxy(globalThis.fetch, {
  apply(send, receiver, args) {
    const response = Reflect.apply(send, receiver, args);
    pendingFetches.push(response);
    return response;
  },
});
// Dispatch modules must see the tracked fetch even if they retain it during import.
const { runDispatchCli } = await import(${JSON.stringify(join(import.meta.dir, "..", "dispatch-cli.ts"))});
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  fetch(request) {
    requests.push(request.method + " " + new URL(request.url).pathname);
    return Response.json({ code: "TEST_REFUSED", error: "the recorder takes no writes" }, { status: 400 });
  },
});
const env = { ...process.env, DISPATCH_URL: server.url.href };
closeSync(0);
try {
  for (const { argv, file } of cases) {
    const stdin = openSync(file, "r");
    try {
      if (stdin !== 0) throw new Error("the input did not reopen as standard input");
      let stdout = "";
      let stderr = "";
      const before = requests.length;
      const code = await runDispatchCli(argv, env, {
        cwd: env.HOME,
        readText: readFileText,
        stdout: (text) => { stdout += text; },
        stderr: (text) => { stderr += text; },
      });
      let attempts = 0;
      while (pendingFetches.length > 0) {
        const started = pendingFetches.splice(0);
        attempts += started.length;
        await Promise.allSettled(started);
      }
      writeSync(1, JSON.stringify({ argv, code, stdout, stderr, attempts, requests: requests.slice(before) }) + "\\n");
    } finally {
      closeSync(stdin);
    }
  }
  writeSync(1, JSON.stringify(requests) + "\\n");
} finally {
  server.stop(true);
}
`;

interface Counted {
  readonly read: number;
  readonly problems?: readonly string[];
  readonly length?: number;
  readonly end?: string;
}

interface StdinOutcome {
  readonly argv: readonly string[];
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly attempts: number;
  readonly requests: readonly string[];
}

const childEnvironment = { PATH: process.env["PATH"] ?? "", ...bunCacheOff };
const CHUNK = Buffer.alloc(1 << 16, 0x61);

function errorCode(error: unknown): unknown {
  return error instanceof Error && "code" in error ? error.code : undefined;
}

function written(fd: number, bytes: Uint8Array): number {
  let count = 0;
  while (count < bytes.length) {
    try {
      count += writeSync(fd, bytes, count);
    } catch (error) {
      if (errorCode(error) === "EAGAIN") return count;
      throw error;
    }
  }
  return count;
}

function pumped(fd: number): number {
  let count = 0;
  for (;;) {
    try {
      count += writeSync(fd, CHUNK);
    } catch (error) {
      if (errorCode(error) === "EAGAIN") return count;
      throw error;
    }
  }
}

function drained(fd: number): number {
  const sink = Buffer.alloc(1 << 16);
  let count = 0;
  for (;;) {
    try {
      const read = readSync(fd, sink);
      if (read === 0) return count;
      count += read;
    } catch (error) {
      if (errorCode(error) === "EAGAIN") return count;
      throw error;
    }
  }
}

function heldFifo(): { readonly path: string; readonly held: number } {
  const path = join(makeDirectory(), "input");
  const made = Bun.spawnSync(["mkfifo", path]);
  if (made.exitCode !== 0) throw new Error(`mkfifo exited ${made.exitCode}`);
  return { path, held: openSync(path, constants.O_RDWR | constants.O_NONBLOCK) };
}

function casesFile(cases: readonly (readonly string[])[]): string {
  const file = join(makeDirectory(), "cases.json");
  writeFileSync(file, JSON.stringify(cases));
  return file;
}

function turn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setImmediate(resolve);
  return promise;
}

async function pumpedUntil<T>(fd: number, settled: Promise<T>): Promise<[T, number]> {
  const state: { done: boolean; value?: T; error?: unknown } = { done: false };
  settled.then(
    (value) => Object.assign(state, { done: true, value }),
    (error: unknown) => Object.assign(state, { done: true, error })
  );
  const deadline = Date.now() + DEADLINE_MS;
  let count = 0;
  while (!state.done) {
    if (Date.now() > deadline) throw new Error("the reader read on past the deadline");
    count += pumped(fd);
    await turn();
  }
  if (state.error !== undefined) throw state.error;
  return [state.value as T, count];
}

function lines(stream: ReadableStream<Uint8Array>): () => Promise<string> {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let held = "";
  return async () => {
    for (;;) {
      const end = held.indexOf("\n");
      if (end !== -1) {
        const line = held.slice(0, end);
        held = held.slice(end + 1);
        return line;
      }
      const { done, value } = await reader.read();
      if (done) throw new Error(`the child ended without a line after ${JSON.stringify(held)}`);
      held += decoder.decode(value, { stream: true });
    }
  };
}

async function countedThroughStdin(argv: readonly string[]): Promise<Counted> {
  const { path, held } = heldFifo();
  const stdin = openSync(path, "r");
  const child = Bun.spawn([process.execPath, "-e", ONE_CASE, casesFile([argv])], {
    stdin,
    stdout: "pipe",
    stderr: "pipe",
    env: childEnvironment,
  });
  closeSync(stdin);
  const said = new Response(child.stdout).text();
  try {
    const [code, count] = await pumpedUntil(held, child.exited);
    expect(code).toBe(0);
    return { read: count - drained(held), ...JSON.parse(await said) };
  } finally {
    child.kill();
    closeSync(held);
  }
}

function namedFlagAndBound(flag: string, text: string, counted: Counted): boolean {
  const named = (counted.problems ?? []).filter(
    (problem) => problem.includes(flag) && problem.includes(text)
  );
  return named.length === 1;
}

type StdinCase = readonly [argv: readonly string[], flag: string, bytes: number, text: string];

const THROUGH_STDIN: readonly StdinCase[] = [
  ...STDIN_PATHS.flatMap((path) =>
    [["--body-file", path], [`--body-file=${path}`]].map(
      (given): StdinCase => [["comment", ...given], "--body-file", 1_048_576, "1,048,576"]
    )
  ),
  [
    ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "-"],
    "--content-file",
    26_214_400,
    "26,214,400",
  ],
  [
    ["api", "--method", "POST", "--path", "/api/v1/issues/DSP-1/comments", "--body-file", "-"],
    "--body-file",
    27_262_976,
    "27,262,976",
  ],
];

describe("the bytes the real reader takes from a longer input, counted exactly", () => {
  // SLOW(>=2s): one child parses every flag, reading over 340 MiB of a sparse file through stdin.
  test("through -, every -file flag the tool schemas name reads its bound and one byte more of a regular file, by that file's offset", () => {
    const flags = schemaFileFlags();
    const cases = flags.map(({ words, flag }) => [...words, flag, "-"]);
    const total = flags.reduce((sum, { label }) => sum + boundOf(label)[0] + 1, 0);
    const input = join(makeDirectory(), "zeros");
    writeFileSync(input, "");
    truncateSync(input, total + (64 << 20));
    const stdin = openSync(input, "r");
    try {
      const child = Bun.spawnSync([process.execPath, "-e", BY_OFFSET, casesFile(cases)], {
        stdin,
        env: childEnvironment,
        timeout: 120_000,
      });
      expect(child.stderr.toString()).toBe("");
      expect(child.exitCode).toBe(0);
      const { start, counted } = JSON.parse(child.stdout.toString()) as {
        start: number;
        counted: Counted[];
      };
      const shared = Number(
        /^pos:\s+(\d+)$/m.exec(readFileSync(`/proc/self/fdinfo/${stdin}`, "utf8"))?.[1]
      );
      const seen: Record<string, unknown> = {};
      const expected: Record<string, unknown> = {};
      for (const [index, { label, flag }] of flags.entries()) {
        const one = counted[index] ?? { read: -1 };
        const [bytes, text] = boundOf(label);
        seen[label] = { read: one.read, named: namedFlagAndBound(flag, text, one) };
        expected[label] = { read: bytes + 1, named: true };
      }
      expect(seen).toEqual(expected);
      expect(shared - start).toBe(total);
    } finally {
      closeSync(stdin);
    }
  }, 60_000);

  // SLOW(>=2s): one child parses every flag, and the test writes over 340 MiB into the pipe it reads.
  test("through a named path, every -file flag the tool schemas name reads its bound and one byte more of a pipe that never ends, by what the pipe kept", async () => {
    const flags = schemaFileFlags();
    const { path, held } = heldFifo();
    const cases = casesFile(flags.map(({ words, flag }) => [...words, flag, FIFO]));
    const child = Bun.spawn([process.execPath, "-e", AT_EACH_GO, cases, path], {
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      env: childEnvironment,
    });
    const next = lines(child.stdout);
    try {
      for (const { label, flag } of flags) {
        child.stdin.write("g");
        await child.stdin.flush();
        const [line, count] = await pumpedUntil(held, next());
        const one = JSON.parse(line) as Counted;
        const [bytes, text] = boundOf(label);
        expect(
          { read: count - drained(held), named: namedFlagAndBound(flag, text, one) },
          label
        ).toEqual({ read: bytes + 1, named: true });
      }
      await child.stdin.end();
      expect(await child.exited).toBe(0);
    } finally {
      child.kill();
      closeSync(held);
      await child.exited;
    }
  }, 60_000);

  for (const [argv, flag, bytes, text] of THROUGH_STDIN) {
    test(`${argv.join(" ")} reads ${(bytes + 1).toLocaleString("en-US")} bytes of a stdin pipe that never ends, by what the pipe kept, and refuses`, async () => {
      const counted = await countedThroughStdin(argv);
      expect({ read: counted.read, named: namedFlagAndBound(flag, text, counted) }).toEqual({
        read: bytes + 1,
        named: true,
      });
    });
  }

  for (const path of STDIN_PATHS) {
    // SLOW(>=2s): the child runs both argv forms for every flag against an endless input.
    test(`stdin ${path} from /dev/zero refuses every flag in both argv forms before any request`, async () => {
      const home = makeDirectory();
      const argv = [
        "issue",
        "--project",
        "DSP",
        "--title",
        "Alias probe",
        `--components-json-file=${path}`,
      ];
      const fixture = '{"mode":"none","reason":"alias probe"}';
      const short = join(home, "short.json");
      const padded = join(home, "padded.json");
      writeFileSync(short, fixture);
      writeFileSync(padded, fixture.padEnd(1_048_593, " "));
      const rows = [
        { argv, file: padded, flag: "--components-json-file", bound: "1,048,576" },
        ...schemaFileFlags().flatMap(({ words, flag, label }) =>
          [[flag, path], [`${flag}=${path}`]].map((given) => ({
            argv: [...words, ...given],
            file: "/dev/zero",
            flag,
            bound: boundOf(label)[1],
          }))
        ),
      ];
      expect(rows).toHaveLength(515);
      const input = join(home, "cases.json");
      writeFileSync(input, JSON.stringify([{ argv, file: short }, ...rows]));
      const child = Bun.spawn(
        ["prlimit", "--data=1073741824", process.execPath, "-e", RUN_FROM_STDIN, input],
        {
          stdin: "ignore",
          stdout: "pipe",
          stderr: "pipe",
          env: {
            ...childEnvironment,
            HOME: home,
            DISPATCH_TOKEN: fixtureSecret("dfc"),
            DISPATCH_STATE_DIR: home,
            DISPATCH_HOST: "omp",
            DISPATCH_SESSION_ID: "ses-1",
          },
          timeout: DEADLINE_MS,
        }
      );
      const next = lines(child.stdout);
      const errors = new Response(child.stderr).text();
      try {
        const control = JSON.parse(await next()) as StdinOutcome;
        expect(control.argv).toEqual(argv);
        expect(control.attempts).toBeGreaterThan(0);
        expect(control.requests).toContain("POST /api/v2/issues");
        for (const { argv, file, flag, bound } of rows) {
          const outcome = JSON.parse(await next()) as StdinOutcome;
          const label = `${argv.join(" ")} from ${file === padded ? "padded JSON" : file}`;
          expect(outcome.argv, label).toEqual(argv);
          expect(outcome.code, label).toBe(2);
          const problem = outcome.stdout
            .split("\n")
            .find((line) => line.startsWith(`- ${flag} could not read `));
          expect(problem, label).toContain(bound);
          expect(outcome.stderr, label).toBe("");
          expect(outcome.requests, label).toEqual([]);
          expect(outcome.attempts, label).toBe(0);
        }
        expect(JSON.parse(await next())).toEqual(control.requests);
        const [code, stderr] = await Promise.all([child.exited, errors]);
        expect(code, stderr).toBe(0);
        expect(stderr).toBe("");
      } finally {
        child.kill();
        await child.exited;
      }
    }, 45_000);
  }
});

describe("a blocking pipe that gives its bytes in several writes", () => {
  const body = `${"x".repeat(96_000)}TAIL\n`;
  const pieces = [body.slice(0, 40_000), body.slice(40_000, 80_000), body.slice(80_000)];
  for (const path of [...STDIN_PATHS, FIFO]) {
    test(`reaches the parser whole through comment --body-file ${path === FIFO ? "on a named pipe" : path}`, async () => {
      const { path: fifo, held } = heldFifo();
      const stdin = openSync(fifo, "r");
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          ONE_CASE,
          casesFile([["comment", "--body-file", path === FIFO ? fifo : path]]),
        ],
        { stdin, stdout: "pipe", stderr: "pipe", env: childEnvironment, timeout: DEADLINE_MS }
      );
      closeSync(stdin);
      const said = new Response(child.stdout).text();
      try {
        for (const piece of pieces) {
          const bytes = Buffer.from(piece);
          let sent = 0;
          const deadline = Date.now() + DEADLINE_MS;
          while (sent < bytes.length) {
            if (child.exitCode !== null)
              throw new Error("the reader exited before taking all bytes");
            if (Date.now() > deadline) throw new Error("the reader stopped taking bytes");
            sent += written(held, bytes.subarray(sent));
            await turn();
          }
        }
      } finally {
        closeSync(held);
      }
      expect(await child.exited).toBe(0);
      expect(JSON.parse(await said)).toEqual({ length: body.length, end: "TAIL\n" });
    }, 45_000);
  }
});
