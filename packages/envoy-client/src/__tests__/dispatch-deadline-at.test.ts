import { describe, expect, jest, setSystemTime, spyOn, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { hang, keyedLayer } from "../../test/keyed-layer";
import { SPEC_COMMIT } from "../../test/spec-check-result";
import { bearerCredential } from "../bearer";
import { forgetBrokerClients } from "../broker-credential";
import { runDispatchCli } from "../dispatch-cli";
import { commandFlags, commandHelp, parseCommand } from "../dispatch-command";
import {
  askOnceWithinDryRun,
  deadlineAtRefusal,
  dispatchClientFor,
  LONGEST_DEADLINE_MS,
} from "../dispatch-commands/context";
import { DEADLINE_PASSED, OK, REFUSED, USAGE } from "../dispatch-commands/exit-codes";
import { resetAdviceMemory } from "../dispatch-execute";

const makeDirectory = temporaryDirectories("dispatch-deadline-at");
const TOKEN = fixtureSecret("dsp");
const DISPATCH_URL = "http://dispatch.test";
const RESULT_REFUSAL =
  "dispatch result was not called: --deadline-at does not reach a result for a project, set by --project or --project-file; a result of --project keeps its own bound.\n";
const COMMENT_PATH = "/api/v1/issues/DSP-1/comments";
const ISSUES_PATH = "/api/v1/issues";
const COMMENT = ["comment", "--issue", "DSP-1", "--body", "Over to you."] as const;
const READ = ["api", "--path", ISSUES_PATH] as const;
const ROUND_TRIP = "/api/v1/markdown/round-trip";
const UPLOAD = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--content-file"] as const;
const NOTES = "# Notes\n\n* one\n";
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
  readonly stderr: string;
}

function notFound(call: FakeDispatchCall): Response {
  return Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 });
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

function hostlessEnvironment(stateDir: string): Record<string, string> {
  return {
    HOME: stateDir,
    DISPATCH_SESSION_ID: "ses-1",
    DISPATCH_URL,
    DISPATCH_TOKEN: TOKEN,
  };
}

function brokerEnvironment(stateDir: string): Record<string, string> {
  const tokenFile = join(stateDir, "projected-token");
  writeFileSync(tokenFile, fixtureSecret("proj"));
  return {
    HOME: stateDir,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: "ses-1",
    DISPATCH_URL,
    DISPATCH_STATE_DIR: stateDir,
    AGENT_SECRETS_URL: "https://broker.test",
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
  };
}

function hostlessBrokerEnvironment(stateDir: string): Record<string, string> {
  const tokenFile = join(stateDir, "projected-token");
  writeFileSync(tokenFile, fixtureSecret("proj"));
  return {
    HOME: stateDir,
    DISPATCH_SESSION_ID: "ses-1",
    DISPATCH_URL,
    DISPATCH_TOKEN_BROKER: "1",
    AGENT_SECRETS_URL: "https://broker.test",
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
  };
}

async function run(
  argv: readonly string[],
  stateDir: string,
  env: Readonly<Record<string, string>>,
  fetchImpl: typeof fetch,
  readText: (path: string) => string = (path) => readFileSync(path, "utf-8")
): Promise<Ran> {
  resetAdviceMemory();
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      stdout += text;
    },
    stderr: (text) => {
      stderr += text;
    },
    readText,
    cwd: stateDir,
    fetchImpl,
  });
  return { code, stdout, stderr };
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
    const pending = parseCommand([...COMMENT, "--deadline-at", String(AT)]);
    expect(pending).toMatchObject({ kind: "pending", tool: "dispatch_comment", deadlineAt: AT });
    if (pending.kind !== "pending") throw new Error(`the parse answered ${pending.kind}`);
    expect(pending.read(noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_comment",
      args: { issue: "DSP-1", body: "Over to you." },
      dryRun: false,
      deadlineAt: AT,
    });
    expect(parseCommand([...COMMENT, `--deadline-at=${AT}`])).toMatchObject({
      kind: "pending",
      deadlineAt: AT,
    });
    expect(parseCommand([...COMMENT])).not.toHaveProperty("deadlineAt");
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
    expect(parseCommand([...COMMENT, `--deadline-at=${value}`])).toEqual({
      kind: "refused",
      tool: "dispatch_comment",
      problems: [
        `--deadline-at takes a time in milliseconds since the Unix epoch, a whole number above 0, not ${JSON.stringify(value)}`,
      ],
    });
  });

  test("refuses it given twice or with no value", () => {
    expect(
      parseCommand([...COMMENT, "--deadline-at", String(AT), "--deadline-at", String(AT)])
    ).toMatchObject({ kind: "refused", problems: ["--deadline-at is given twice"] });
    expect(parseCommand([...COMMENT, "--deadline-at"])).toMatchObject({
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
  ] as const)(
    "a deadline already past refuses %s with its own status, and sends and trades nothing",
    async (_label, argv) => {
      const stateDir = makeDirectory();
      const dispatch = fakeDispatchFetch();
      const outside = spyOn(globalThis, "fetch").mockImplementation((async (
        _input: string | URL | Request
      ): Promise<Response> => {
        throw new Error("no request leaves this test");
      }) as typeof fetch);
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
    }
  );

  test.each([
    ["stdin", "-"],
    ["a file", "body.md"],
  ] as const)(
    "a deadline already past is refused before the command reads %s for a flag",
    async (_label, path) => {
      const stateDir = makeDirectory();
      const dispatch = fakeDispatchFetch();
      const read: string[] = [];
      const ran = await run(
        [
          "comment",
          "--issue",
          "DSP-1",
          "--body-file",
          path,
          "--deadline-at",
          String(Date.now() - 60_000),
        ],
        stateDir,
        tokenEnvironment(stateDir),
        dispatch.fetchImpl,
        (named) => {
          read.push(named);
          return "Over to you.";
        }
      );
      expect(ran.code, ran.stdout).toBe(DEADLINE_PASSED);
      expect(ran.stdout).toStartWith(
        "dispatch comment was not called: its deadline, --deadline-at "
      );
      expect(read).toEqual([]);
      expect(dispatch.calls).toEqual([]);
    }
  );

  test("a malformed --deadline-at stays the parse's usage refusal", async () => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch();
    const ran = await run(
      [...COMMENT, "--deadline-at", "soon"],
      stateDir,
      tokenEnvironment(stateDir),
      dispatch.fetchImpl
    );
    expect(ran.code, ran.stdout).toBe(USAGE);
    expect(ran.stdout).toContain(
      '--deadline-at takes a time in milliseconds since the Unix epoch, a whole number above 0, not "soon"'
    );
    expect(dispatch.calls).toEqual([]);
  });

  test.each([
    ["given twice", ["--deadline-at", "1", "--deadline-at", "2"], "--deadline-at is given twice"],
    [
      "missing its second value",
      ["--deadline-at", "1", "--deadline-at"],
      "--deadline-at needs a value",
    ],
    ["beside --help=x", ["--deadline-at", "1", "--help=x"], "--help takes no value"],
  ] as const)(
    "a passed deadline %s stays the parse's usage refusal, and stdin is not read",
    async (_label, flags, problem) => {
      const stateDir = makeDirectory();
      const dispatch = fakeDispatchFetch();
      const read: string[] = [];
      const ran = await run(
        ["comment", "--issue", "DSP-1", "--body-file", "-", ...flags],
        stateDir,
        tokenEnvironment(stateDir),
        dispatch.fetchImpl,
        (named) => {
          read.push(named);
          return "Over to you.";
        }
      );
      expect(ran.code, ran.stdout).toBe(USAGE);
      expect(ran.stdout).toContain(`\n- ${problem}\n`);
      expect(read).toEqual([]);
      expect(dispatch.calls).toEqual([]);
    }
  );

  test.each([
    [
      "--project and a passed deadline, with --observed-file -",
      ["--project", "DSP", "--observed-file", "-"],
      "1",
    ],
    ["--project=", ["--project=DSP", "--observed-file", "observed.txt"], "live"],
    ["--project-file", ["--project-file", "project.txt"], "live"],
    ["--project-file and a passed deadline", ["--project-file", "project.txt"], "1"],
  ] as const)(
    "a result of %s refuses --deadline-at before it reads any file or stdin a flag names",
    async (_label, flags, deadline) => {
      const stateDir = makeDirectory();
      const dispatch = fakeDispatchFetch();
      const read: string[] = [];
      const ran = await run(
        [
          "result",
          ...flags,
          "--deadline-at",
          deadline === "live" ? String(Date.now() + 3_600_000) : deadline,
        ],
        stateDir,
        tokenEnvironment(stateDir),
        dispatch.fetchImpl,
        (named) => {
          read.push(named);
          return "DSP";
        }
      );
      expect(ran.code, ran.stdout).toBe(USAGE);
      expect(ran.stdout).toBe(RESULT_REFUSAL);
      expect(read).toEqual([]);
      expect(dispatch.calls).toEqual([]);
    }
  );

  test("without --deadline-at, a result's route follows how its project is spelled: --project takes the job's, --project-file the session's", async () => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch();
    const read: string[] = [];
    const dryRun = async (project: readonly string[]): Promise<Ran> => {
      resetAdviceMemory();
      let stdout = "";
      let stderr = "";
      const code = await runDispatchCli(
        [
          "result",
          ...project,
          "--check",
          "p-1",
          "--verdict",
          "pass",
          "--commit",
          SPEC_COMMIT,
          "--dry-run",
        ],
        hostlessEnvironment(stateDir),
        {
          stdout: (text) => {
            stdout += text;
          },
          stderr: (text) => {
            stderr += text;
          },
          readText: (path) => {
            read.push(path);
            return "DSP";
          },
          cwd: stateDir,
          fetchImpl: dispatch.fetchImpl,
        }
      );
      return { code, stdout, stderr };
    };

    const job = await dryRun(["--project", "DSP"]);
    expect(job.code, job.stdout).toBe(OK);
    expect(JSON.parse(job.stdout)).toEqual({
      project: "DSP",
      check: "p-1",
      verdict: "pass",
      commit: SPEC_COMMIT,
    });

    const session = await dryRun(["--project-file", "project.txt"]);
    expect(session.code, session.stdout).toBe(USAGE);
    expect(session.stdout).toContain("DISPATCH_HOST is not set");
    expect(read).toEqual(["project.txt"]);
    expect(dispatch.calls).toEqual([]);
  });

  test("the client of dispatch api with no host ends at the command's deadline", async () => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch({
      handler: (call) => (call.url.pathname === ISSUES_PATH ? hang(call.signal) : notFound(call)),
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
        hostlessEnvironment(stateDir),
        dispatch.fetchImpl
      ).then((result) => {
        ended = result;
      });
      await turnsUntil("the read to go out", () => reads().length === 1);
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
    expect(reads()).toHaveLength(1);
    expect((reads()[0]?.signal?.reason as Error | undefined)?.name).toBe("TimeoutError");
  });

  test("the dry run's own client ends at the command's deadline, before the dry run's 5 s bound", async () => {
    const stateDir = makeDirectory();
    const notes = join(stateDir, "notes.md");
    writeFileSync(notes, NOTES);
    const dispatch = fakeDispatchFetch({
      handler: (call) => {
        if (call.url.pathname === "/api/v1/whoami") return Response.json(WHOAMI);
        if (call.method === "POST" && call.url.pathname === ROUND_TRIP) return hang(call.signal);
        return notFound(call);
      },
    });
    const roundTrips = (): FakeDispatchCall[] =>
      dispatch.calls.filter((call) => call.url.pathname === ROUND_TRIP);
    let ended: Ran | undefined;
    jest.useFakeTimers();
    try {
      const deadlineAt = Date.now() + 1_000;
      const call = run(
        [...UPLOAD, notes, "--dry-run", "--deadline-at", String(deadlineAt)],
        stateDir,
        tokenEnvironment(stateDir),
        dispatch.fetchImpl
      ).then((result) => {
        ended = result;
      });
      await turnsUntil("the dry run's question to Dispatch", () => roundTrips().length === 1);
      jest.advanceTimersByTime(999);
      await turn();
      expect(ended).toBeUndefined();
      jest.advanceTimersByTime(1);
      await turnsUntil("the dry run to end at the command's deadline", () => ended !== undefined);
      await call;
    } finally {
      jest.useRealTimers();
    }
    expect(ended?.code, ended?.stdout).toBe(OK);
    expect(ended?.stdout).toBe(
      `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content: NOTES }, null, 2)}\n`
    );
    expect(ended?.stderr).toContain("the dry run could not ask Dispatch about the text");
    expect(roundTrips()).toHaveLength(1);
    expect((roundTrips()[0]?.signal?.reason as Error | undefined)?.name).toBe("TimeoutError");
  });

  test("a client's own smaller bound stays under the deadline, and a larger one is cut to the time left", async () => {
    const sooner: AbortSignal[] = [];
    const later: AbortSignal[] = [];
    const hanging = (signals: AbortSignal[]): typeof fetch =>
      (async (_input: string | URL | Request, init?: RequestInit) => {
        const signal = init?.signal ?? undefined;
        if (signal === undefined) throw new Error("a Dispatch request went out with no signal");
        signals.push(signal);
        return await hang(signal);
      }) as typeof fetch;
    const config = { url: DISPATCH_URL, credential: bearerCredential(TOKEN) };
    jest.useFakeTimers();
    try {
      const own = dispatchClientFor(
        { config, fetchImpl: hanging(sooner), deadlineAt: Date.now() + 10_000 },
        askOnceWithinDryRun(2_000)
      )
        .whoami()
        .catch(() => undefined);
      const cut = dispatchClientFor(
        { config, fetchImpl: hanging(later), deadlineAt: Date.now() + 1_000 },
        askOnceWithinDryRun(20_000)
      )
        .whoami()
        .catch(() => undefined);
      await turnsUntil("both requests to go out", () => sooner.length + later.length === 2);
      jest.advanceTimersByTime(999);
      expect([sooner[0]?.aborted, later[0]?.aborted]).toEqual([false, false]);
      jest.advanceTimersByTime(1);
      expect([sooner[0]?.aborted, later[0]?.aborted]).toEqual([false, true]);
      jest.advanceTimersByTime(999);
      expect(sooner[0]?.aborted).toBe(false);
      jest.advanceTimersByTime(1);
      expect(sooner[0]?.aborted).toBe(true);
      await Promise.all([own, cut]);
    } finally {
      jest.useRealTimers();
    }
  });

  test("a deadline that ends while a write is on the wire aborts it, and the command reports it unsettled, not posted", async () => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch({
      handler: (call) =>
        call.method === "POST" && call.url.pathname === COMMENT_PATH
          ? hang(call.signal)
          : Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 }),
    });
    const posts = (): FakeDispatchCall[] => dispatch.calls.filter((call) => call.method === "POST");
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
    expect(ended?.stdout).toContain("a new command sends it under a new key");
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

  test("a command whose deadline ends a broker trade stays pending until that trade has settled", async () => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch();
    const windDown = Promise.withResolvers<void>();
    const order: string[] = [];
    let trades = 0;
    let stopped = false;
    const broker = spyOn(globalThis, "fetch").mockImplementation((async (
      _input: string | URL | Request,
      init?: RequestInit
    ) => {
      trades += 1;
      await new Response(init?.body).arrayBuffer();
      const signal = init?.signal ?? undefined;
      const { promise, reject } = Promise.withResolvers<Response>();
      signal?.addEventListener(
        "abort",
        () => {
          stopped = true;
          void windDown.promise.then(() => {
            order.push("the trade ended");
            reject(signal.reason);
          });
        },
        { once: true }
      );
      return await promise;
    }) as typeof fetch);
    let ended: number | undefined;
    let stdout = "";
    jest.useFakeTimers();
    try {
      resetAdviceMemory();
      const call = runDispatchCli(
        [...READ, "--deadline-at", String(Date.now() + 1_000)],
        hostlessBrokerEnvironment(stateDir),
        {
          stdout: (text) => {
            stdout += text;
          },
          stderr: () => {},
          readText: (path) => readFileSync(path, "utf-8"),
          cwd: stateDir,
          fetchImpl: dispatch.fetchImpl,
        }
      ).then((code) => {
        order.push("the command ended");
        ended = code;
      });
      await turnsUntil("the trade to reach the broker", () => trades === 1);
      jest.advanceTimersByTime(1_000);
      await turnsUntil("the deadline to stop the trade", () => stopped);
      await turnsUntil("the command to print its refusal", () => stdout !== "");
      await turn();
      expect(ended).toBeUndefined();
      expect(order).not.toContain("the command ended");
      windDown.resolve();
      await call;
    } finally {
      windDown.resolve();
      jest.useRealTimers();
      broker.mockRestore();
      forgetBrokerClients();
    }
    expect(order).toEqual(["the trade ended", "the command ended"]);
    expect(trades).toBe(1);
    expect(ended, stdout).toBe(REFUSED);
    expect(dispatch.calls).toEqual([]);
  });
});
