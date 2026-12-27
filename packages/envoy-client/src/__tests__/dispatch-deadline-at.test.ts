import { describe, expect, jest, setSystemTime, spyOn, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { hang, keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { commandFlags, commandHelp, parseCommand } from "../dispatch-command";
import { runDispatchCli } from "../dispatch-cli";
import {
  deadlineAtRefusal,
  dispatchClientFor,
  LONGEST_DEADLINE_MS,
} from "../dispatch-commands/context";
import { DEADLINE_PASSED, REFUSED, USAGE } from "../dispatch-commands/exit-codes";
import { resetAdviceMemory } from "../dispatch-execute";

const makeDirectory = temporaryDirectories("dispatch-deadline-at");
const TOKEN = fixtureSecret("dsp");
const DISPATCH_URL = "http://127.0.0.1:9";
const COMMENT_PATH = "/api/v1/issues/DSP-1/comments";
const ISSUES_PATH = "/api/v1/issues";
const COMMENT = ["comment", "--issue", "DSP-1", "--body", "Over to you."] as const;
const READ = ["api", "--path", ISSUES_PATH] as const;
const AT = 1_798_331_100_000;
const CUT_JSON = '{"issues": [{"key": "DSP-1"';
const WHOAMI = { session: "ses-1", owner: null, project: "DSP" };
const noFiles = {
  readText(): string {
    throw new Error("no file is read");
  },
};

interface Ran {
  readonly code: number;
  readonly stdout: string;
}

function tokenEnvironment(stateDir: string): Record<string, string> {
  return {
    HOME: stateDir,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: "ses-1",
    DISPATCH_URL,
    DISPATCH_TOKEN: TOKEN,
    DISPATCH_STATE_DIR: stateDir,
  };
}

function brokerEnvironment(stateDir: string): Record<string, string> {
  const tokenFile = join(stateDir, "projected-token");
  writeFileSync(tokenFile, fixtureSecret("projected"));
  return {
    HOME: stateDir,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: "ses-1",
    DISPATCH_URL,
    DISPATCH_STATE_DIR: stateDir,
    AGENT_SECRETS_URL: "http://127.0.0.1:9",
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
  };
}

async function run(
  argv: readonly string[],
  stateDir: string,
  env: Readonly<Record<string, string>>,
  fetchImpl: typeof fetch
): Promise<Ran> {
  resetAdviceMemory();
  let stdout = "";
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      stdout += text;
    },
    stderr: () => {},
    readText: (path) => readFileSync(path, "utf-8"),
    cwd: stateDir,
    fetchImpl,
  });
  return { code, stdout };
}

function cutBody(signal: AbortSignal | undefined): ReadableStream<Uint8Array> {
  return new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(new TextEncoder().encode(CUT_JSON));
      signal?.addEventListener("abort", () => controller.error(signal.reason), { once: true });
    },
  });
}

describe("dispatch --deadline-at <unix-ms>", () => {
  test("every command of the specs takes it, and the parse carries it as Unix milliseconds", () => {
    for (const spec of dispatchToolSpecs) {
      expect({ tool: spec.name, flags: commandFlags(spec.name) }).toEqual({
        tool: spec.name,
        flags: expect.arrayContaining(["--deadline-at"]),
      });
    }
    expect(parseCommand([...COMMENT, "--deadline-at", String(AT)], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_comment",
      args: { issue: "DSP-1", body: "Over to you." },
      dryRun: false,
      deadlineAt: AT,
    });
    expect(parseCommand([...COMMENT, `--deadline-at=${AT}`], noFiles)).toMatchObject({
      kind: "call",
      deadlineAt: AT,
    });
    expect(parseCommand([...COMMENT], noFiles)).not.toHaveProperty("deadlineAt");
    expect(commandHelp("dispatch_comment").split("\n")).toContain("  --deadline-at <unix-ms>");
  });

  test.each([
    "soon",
    "0",
    "-5",
    "1.5",
    "1e12",
    "0x10",
    " 1798331100000",
    "",
    "8640000000000001",
    "99999999999999999",
  ])("refuses --deadline-at=%j as a usage error before anything is sent", (value) => {
    expect(parseCommand([...COMMENT, `--deadline-at=${value}`], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_comment",
      problems: [
        `--deadline-at takes a time in milliseconds since the Unix epoch, a whole number above 0, not ${JSON.stringify(value)}`,
      ],
    });
  });

  test("refuses it given twice or with no value", () => {
    expect(
      parseCommand([...COMMENT, "--deadline-at", String(AT), "--deadline-at", String(AT)], noFiles)
    ).toMatchObject({ kind: "refused", problems: ["--deadline-at is given twice"] });
    expect(parseCommand([...COMMENT, "--deadline-at"], noFiles)).toMatchObject({
      kind: "refused",
      problems: ["--deadline-at needs a value"],
    });
  });

  test("less than 1 ms left is a passed deadline with its own status, and 1 ms left is not", () => {
    expect(deadlineAtRefusal("comment", AT + 1, AT)).toBeUndefined();
    expect(deadlineAtRefusal("comment", AT, AT)).toEqual({
      text: "dispatch comment was not called: its deadline, --deadline-at 1798331100000 (2026-12-27T00:25:00.000Z), passed 0 ms before it started, so nothing was sent.",
      code: DEADLINE_PASSED,
    });
    expect(deadlineAtRefusal("comment", AT - 1_500, AT)?.text).toContain(
      "passed 1500 ms before it started"
    );
    expect(DEADLINE_PASSED).not.toBe(REFUSED);
    expect(DEADLINE_PASSED).not.toBe(USAGE);
  });

  test("a deadline past the longest wait a timer holds is a usage error, not an at-once end", () => {
    expect(deadlineAtRefusal("comment", AT + LONGEST_DEADLINE_MS, AT)).toBeUndefined();
    expect(deadlineAtRefusal("comment", AT + LONGEST_DEADLINE_MS + 1, AT)?.code).toBe(USAGE);
  });

  test.each([
    ["a comment", [...COMMENT]],
    ["a comment's dry run", [...COMMENT, "--dry-run"]],
    ["a read", [...READ]],
  ] as const)("a deadline already past refuses %s with its own status, and sends and trades nothing", async (_label, argv) => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch();
    const outside = spyOn(globalThis, "fetch").mockImplementation(async () => {
      throw new Error("no request leaves this test");
    });
    const deadlineAt = Date.now() - 60_000;
    let ran: Ran | undefined;
    try {
      ran = await run(
        [...argv, "--deadline-at", String(deadlineAt)],
        stateDir,
        brokerEnvironment(stateDir),
        dispatch.fetchImpl
      );
      expect(outside).not.toHaveBeenCalled();
    } finally {
      outside.mockRestore();
    }
    expect(ran?.code, ran?.stdout).toBe(DEADLINE_PASSED);
    expect(ran?.stdout).toStartWith(
      `dispatch ${argv[0]} was not called: its deadline, --deadline-at ${deadlineAt} (${new Date(deadlineAt).toISOString()}), passed `
    );
    const past = Number(/passed (\d+) ms before it started/.exec(ran?.stdout ?? "")?.[1]);
    expect(past).toBeGreaterThanOrEqual(60_000);
    expect(dispatch.calls).toEqual([]);
  });

  test("a deadline that ends while a write is on the wire aborts it, and the command reports it unsettled, not posted", async () => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch({
      handler: (call) =>
        call.method === "POST" && call.url.pathname === COMMENT_PATH
          ? hang(call.signal)
          : Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 }),
    });
    const posts = (): FakeDispatchCall[] =>
      dispatch.calls.filter((call) => call.method === "POST");
    let ended: Ran | undefined;
    jest.useFakeTimers();
    try {
      const deadlineAt = Date.now() + 1_000;
      const call = run(
        [...COMMENT, "--deadline-at", String(deadlineAt)],
        stateDir,
        tokenEnvironment(stateDir),
        keyedLayer(dispatch.fetchImpl) as typeof fetch
      ).then((result) => {
        ended = result;
      });
      await turnsUntil("the comment's POST to go out", () => posts().length === 1);
      jest.advanceTimersByTime(999);
      await turn();
      expect(ended).toBeUndefined();
      expect(posts()[0]?.signal?.aborted).toBe(false);
      jest.advanceTimersByTime(1);
      await turnsUntil("the command to end at its deadline", () => ended !== undefined);
      await call;
    } finally {
      jest.useRealTimers();
    }
    expect(ended?.code, ended?.stdout).toBe(REFUSED);
    expect(ended?.stdout).toContain("had no definitive answer when its deadline ended it");
    expect(ended?.stdout).toContain("may or may not have taken effect");
    expect(ended?.stdout).not.toContain("Posted comment");
    expect(posts()).toHaveLength(1);
    expect((posts()[0]?.signal?.reason as Error | undefined)?.name).toBe("TimeoutError");
  });

  test("a body the deadline cuts is not printed as an answer", async () => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch({
      handler: (call) => {
        if (call.url.pathname === "/api/v1/whoami") return Response.json(WHOAMI);
        if (call.method === "GET" && call.url.pathname === ISSUES_PATH) {
          return new Response(cutBody(call.signal), {
            headers: { "Content-Type": "application/json" },
          });
        }
        return Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 });
      },
    });
    const reads = (): FakeDispatchCall[] =>
      dispatch.calls.filter((call) => call.url.pathname === ISSUES_PATH);
    let ended: Ran | undefined;
    jest.useFakeTimers();
    try {
      const deadlineAt = Date.now() + 1_000;
      const call = run(
        [...READ, "--deadline-at", String(deadlineAt)],
        stateDir,
        tokenEnvironment(stateDir),
        dispatch.fetchImpl
      ).then((result) => {
        ended = result;
      });
      await turnsUntil("the read's answer to start", () => reads().length === 1);
      jest.advanceTimersByTime(999);
      await turn();
      expect(ended).toBeUndefined();
      jest.advanceTimersByTime(1);
      await turnsUntil("the command to end at its deadline", () => ended !== undefined);
      await call;
    } finally {
      jest.useRealTimers();
    }
    expect(ended?.code, ended?.stdout).toBe(REFUSED);
    expect(ended?.stdout).not.toContain('"DSP-1"');
    expect(ended?.stdout).not.toContain("the answer's body as it came");
    expect(reads()).toHaveLength(1);
  });

  test("a second client of one command gets only the time the first left, and both end at the one deadline", async () => {
    const signals: AbortSignal[] = [];
    const fetchImpl = (async (_input: string | URL | Request, init?: RequestInit) => {
      const signal = init?.signal ?? undefined;
      if (signal === undefined) throw new Error("a Dispatch request went out with no signal");
      signals.push(signal);
      return signals.length === 1 ? Response.json(WHOAMI) : await hang(signal);
    }) as typeof fetch;
    jest.useFakeTimers();
    const start = Date.now();
    try {
      const input = {
        config: { url: DISPATCH_URL, credential: bearerCredential(TOKEN) },
        fetchImpl,
        deadlineAt: start + 1_000,
      };
      await dispatchClientFor(input).whoami();
      jest.advanceTimersByTime(600);
      setSystemTime(new Date(start + 600));
      const second = dispatchClientFor(input)
        .whoami()
        .then(
          () => undefined,
          (error: unknown) => error
        );
      await turnsUntil("the second client's request to go out", () => signals.length === 2);
      jest.advanceTimersByTime(399);
      await turn();
      expect(signals[1]?.aborted).toBe(false);
      jest.advanceTimersByTime(1);
      await turnsUntil(
        "the second client's request to end at the shared deadline",
        () => signals[1]?.aborted === true
      );
      expect(((await second) as Error | undefined)?.name).toBe("TimeoutError");
      expect(signals[0]?.aborted).toBe(true);
    } finally {
      jest.useRealTimers();
      setSystemTime();
    }
  });

  test("without --deadline-at a client keeps its own bound and is not ended by any command deadline", async () => {
    const signals: AbortSignal[] = [];
    const fetchImpl = (async (_input: string | URL | Request, init?: RequestInit) => {
      const signal = init?.signal ?? undefined;
      if (signal === undefined) throw new Error("a Dispatch request went out with no signal");
      signals.push(signal);
      return Response.json(WHOAMI);
    }) as typeof fetch;
    jest.useFakeTimers();
    try {
      await dispatchClientFor({
        config: { url: DISPATCH_URL, credential: bearerCredential(TOKEN) },
        fetchImpl,
      }).whoami();
      jest.advanceTimersByTime(59_999);
      expect(signals[0]?.aborted).toBe(false);
      jest.advanceTimersByTime(1);
      expect(signals[0]?.aborted).toBe(true);
    } finally {
      jest.useRealTimers();
    }
  });
});
