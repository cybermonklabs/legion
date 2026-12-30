import { afterAll, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  IDEMPOTENCY_KEY_IN_FLIGHT,
  NO_ROUTE_MESSAGE_PREFIX,
  SPEC_CHECK_OBSERVED_CUT_NOTE,
  SPEC_CHECK_OBSERVED_END,
  SPEC_CHECK_OBSERVED_MAX,
  SPEC_CHECK_OBSERVED_START,
} from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { realTimeDeadline, useRowGuard } from "@legion/test-fixtures/deadline";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import type { Socket } from "bun";
import { keyedLayer, keyInFlight } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { SPEC_COMMIT, storedSpecResult } from "../../test/spec-check-result";
import { type StubProxy, startStubProxy } from "../../test/stub-proxy";
import { runDispatchCli } from "../dispatch-cli";
import { jobResultRecoveryAdvice, type ResultBound } from "../dispatch-commands/job-result";
import { DISPATCH_WRITE_RETRY } from "../dispatch-http";

const makeDirectory = temporaryDirectories("dispatch-job-result");

const NO_PROXY_NAMES = ["NO_PROXY", "no_proxy"] as const;

let stateDir = "";
beforeEach(() => {
  stateDir = makeDirectory();
});

describe("dispatch result --project, as a CI job writes it", () => {
  const entry = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");
  const PLACEHOLDER = "agent-secrets-placeholder-result-Run4242abcdefghijklmnopqrstu";
  const OIDC_TOKEN = fixtureSecret("oidc");
  const REQUEST_TOKEN = fixtureSecret("runner");
  const RESULTS_TOKEN = fixtureSecret("results");
  const SECRETS = [PLACEHOLDER, OIDC_TOKEN, REQUEST_TOKEN, RESULTS_TOKEN];

  interface Seen {
    readonly method: string;
    readonly path: string;
    readonly authorization: string | null;
    readonly dpop: string | null;
    readonly key: string | null;
    readonly text: string;
    readonly body: unknown;
  }
  const runnerAsked: { authorization: string | null; audience: string | null }[] = [];
  const trades: { form: URLSearchParams; proof: string }[] = [];
  const written: Seen[] = [];
  let brokerAnswer: () => Response | Promise<Response>;
  let dispatchAnswer: () => Response | Promise<Response>;
  let unkeyed = false;
  const baseReceipt = storedSpecResult(43, "pass", "", 1);
  const storedWith = (observed: string, verdict = "pass") => ({
    ...baseReceipt,
    attestation: {
      ...baseReceipt.attestation,
      predicate: { ...baseReceipt.attestation.predicate, observed, verdict },
    },
  });
  const result = storedWith("");
  const stored = routeAnswer<typeof result>("POST /api/v1/projects/{key}/results", result, 201);
  const storedAnswer = (body: unknown = stored) => Response.json(body, { status: 201 });

  const runner = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      runnerAsked.push({
        authorization: request.headers.get("Authorization"),
        audience: new URL(request.url).searchParams.get("audience"),
      });
      asked();
      return Response.json({ count: 1, value: OIDC_TOKEN });
    },
  });
  const broker = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      trades.push({
        form: new URLSearchParams(await request.text()),
        proof: request.headers.get("DPoP") ?? "",
      });
      asked();
      return brokerAnswer();
    },
  });
  const dispatch = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: keyedLayer(
      async (request: Request) => {
        const text = await request.text();
        written.push({
          method: request.method,
          path: new URL(request.url).pathname,
          authorization: request.headers.get("Authorization"),
          dpop: request.headers.get("DPoP"),
          key: request.headers.get("Idempotency-Key"),
          text,
          body: text === "" ? undefined : JSON.parse(text),
        });
        asked();
        return dispatchAnswer();
      },
      { judged: (response) => response.ok || response.status === 409, namesNoKey: () => unkeyed }
    ),
  });
  afterAll(() => {
    for (const stub of [runner, broker, dispatch]) stub.stop(true);
  });
  const realSetTimeout = globalThis.setTimeout;
  beforeEach(() => {
    globalThis.setTimeout = realSetTimeout;
    jest.useRealTimers();
    runnerAsked.length = 0;
    trades.length = 0;
    written.length = 0;
    brokerAnswer = () =>
      Response.json(
        Object.fromEntries([
          ["access_token", RESULTS_TOKEN],
          ["issued_token_type", "urn:ietf:params:oauth:token-type:access_token"],
          ["token_type", "DPoP"],
          ["expires_in", 600],
        ])
      );
    dispatchAnswer = () => {
      const submitted = written.at(-1)?.body as { observed?: string; verdict?: string } | undefined;
      return storedAnswer(storedWith(submitted?.observed ?? "", submitted?.verdict));
    };
    unkeyed = false;
  });

  const dispatchUrl = `http://127.0.0.1:${dispatch.port}`;
  const jobEnvironment = (): Record<string, string | undefined> => ({
    PATH: process.env.PATH,
    HOME: stateDir,
    DISPATCH_STATE_DIR: stateDir,
    DISPATCH_URL: dispatchUrl,
    DISPATCH_RESULTS_TOKEN: PLACEHOLDER,
    DISPATCH_RESULTS_RUN: JSON.stringify({
      repository: "example-org/example-repo",
      check_run_id: "7001",
      placeholder_sha256: createHash("sha256").update(PLACEHOLDER).digest("hex"),
    }),
    AGENT_SECRETS_URL: `http://127.0.0.1:${broker.port}`,
    AGENT_SECRETS_MACHINE_AUDIENCE: "example-audience",
    ACTIONS_ID_TOKEN_REQUEST_URL: `http://127.0.0.1:${runner.port}/_apis/idtoken?api-version=2.0`,
    ACTIONS_ID_TOKEN_REQUEST_TOKEN: REQUEST_TOKEN,
  });
  const record = [
    "result",
    "--project",
    "ACME",
    "--check",
    "p-1",
    "--verdict",
    "pass",
    "--commit",
    SPEC_COMMIT,
  ];

  const readBack = `dispatch api --path "/api/v1/projects/ACME/results?commit=${SPEC_COMMIT}&check=p-1"`;
  const unknown = (code: string, status?: number, read_back = readBack): string =>
    `${JSON.stringify({
      write_outcome_unknown: code,
      status,
      read_back,
    })}\n`;

  function outcomeOnly(stdout: string): string {
    const { advice, ...outcome } = JSON.parse(stdout) as Record<string, unknown>;
    expect(advice).toEqual(expect.any(String));
    return `${JSON.stringify(outcome)}\n`;
  }

  async function realSettled<T>(what: string, promise: PromiseLike<T>): Promise<T> {
    const deadline = realTimeDeadline("realSettled");
    const fail = (): never => {
      throw new Error(`gave up waiting for ${what} (${deadline.source})`);
    };
    if (deadline.passed()) fail();
    return Promise.race([promise, deadline.reached.then(fail)]);
  }

  async function spawnJob(
    argv: readonly string[],
    env: Record<string, string | undefined>
  ): Promise<{ code: number; stdout: string; stderr: string }> {
    const child = Bun.spawn([process.execPath, entry, ...argv], {
      cwd: stateDir,
      env: { ...env, ...bunCacheOff },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [stdout, stderr, code] = await settled(
      "job command to exit and its standard output and error to close",
      Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ])
    );
    return { code, stdout, stderr };
  }

  async function runJob(
    argv: readonly string[],
    env: Record<string, string | undefined>,
    bound?: ResultBound,
    fetchImpl?: typeof fetch
  ): Promise<{ code: number; stdout: string; stderr: string }> {
    let stdout = "";
    let stderr = "";
    const job = runDispatchCli(argv, env, {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      ...(bound === undefined ? {} : { resultBound: bound }),
      ...(fetchImpl === undefined ? {} : { fetchImpl }),
    });
    const code = await (jest.isFakeTimers() ? job : settled("dispatch command to exit", job));
    return { code, stdout, stderr };
  }

  const watches = new Set<{ readonly met: () => boolean; readonly resolve: () => void }>();
  let answersHeard = 0;
  function asked(): void {
    for (const watch of watches) {
      if (!watch.met()) continue;
      watches.delete(watch);
      watch.resolve();
    }
  }
  async function arrived(met: () => boolean): Promise<void> {
    if (met()) return;
    const { promise, resolve } = Promise.withResolvers<void>();
    const watch = { met, resolve };
    watches.add(watch);
    try {
      await realSettled("stand-in request condition to arrive", promise);
    } finally {
      watches.delete(watch);
    }
  }

  async function turns(count: number): Promise<void> {
    for (let turn = 0; turn < count; turn++) {
      const { promise, resolve } = Promise.withResolvers<void>();
      setImmediate(resolve);
      await promise;
    }
  }

  async function realDrive(drive: Promise<void>): Promise<void> {
    const deadline = realTimeDeadline("realDrive");
    const outcome = drive.then(
      () => ({ failed: false as const }),
      (error: unknown) => ({ failed: true as const, error })
    );
    const ended =
      (await Promise.race([outcome, deadline.reached.then(() => undefined)])) ??
      (await Promise.race([outcome, turns(1).then(() => undefined)]));
    if (ended === undefined) {
      throw new Error(`gave up waiting for fake-clock drive to finish (${deadline.source})`);
    }
    if (ended.failed) throw ended.error;
  }

  interface FakeClock {
    readonly advance: (ms: number) => void;
    readonly timerSet: (index: number) => Promise<number>;
    readonly ended: Promise<void>;
    readonly elapsed: () => number;
  }

  async function onFakeClock(
    argv: readonly string[],
    env: Record<string, string | undefined>,
    bound: ResultBound | undefined,
    drive: (clock: FakeClock) => Promise<void> = (clock) => clock.ended,
    proxy?: string,
    builtInMs = 0
  ): Promise<{
    code: number;
    stdout: string;
    stderr: string;
    ms: number | undefined;
    builtAt: number | undefined;
  }> {
    const restoreNoProxy = proxy === undefined ? () => {} : captureEnvironment(NO_PROXY_NAMES);
    if (proxy !== undefined) for (const name of NO_PROXY_NAMES) delete process.env[name];
    jest.useFakeTimers();
    const faked = globalThis.setTimeout;
    const delays: number[] = [];
    const timerWatches = new Set<{ readonly index: number; readonly resolve: () => void }>();
    globalThis.setTimeout = ((handler: TimerHandler, delay?: number, ...rest: unknown[]) => {
      delays.push(delay ?? 0);
      for (const watch of timerWatches) {
        if (watch.index >= delays.length) continue;
        timerWatches.delete(watch);
        watch.resolve();
      }
      return faked(handler, delay, ...rest);
    }) as unknown as typeof setTimeout;
    answersHeard = 0;
    const heard = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const response = await fetch(input, proxy === undefined ? init : { ...init, proxy });
      answersHeard += 1;
      asked();
      return response;
    }) as typeof fetch;
    const started = performance.now();
    const elapsed = () => performance.now() - started;
    let builtAt: number | undefined;
    if (builtInMs > 0) {
      Object.defineProperty(heard, "preconnect", {
        get: () => {
          if (builtAt === undefined) {
            jest.advanceTimersByTime(builtInMs);
            builtAt = elapsed();
          }
          return fetch.preconnect;
        },
      });
    }
    let ms: number | undefined;
    const job = runJob(argv, env, bound, heard).finally(() => {
      ms = elapsed();
    });
    try {
      await realDrive(
        drive({
          advance: (step) => jest.advanceTimersByTime(step),
          timerSet: async (index) => {
            if (index >= delays.length) {
              const { promise, resolve } = Promise.withResolvers<void>();
              const watch = { index, resolve };
              timerWatches.add(watch);
              try {
                await realSettled(`fake-clock timer #${index} to be scheduled`, promise);
              } finally {
                timerWatches.delete(watch);
              }
            }
            return delays[index] as number;
          },
          ended: job.then(() => undefined),
          elapsed,
        })
      );
      const ran = await realSettled(
        "fake-clock job to finish its event-loop turns",
        Promise.race([job, turns(50).then(() => undefined)])
      );
      return ran === undefined
        ? { code: Number.NaN, stdout: "", stderr: "", ms: undefined, builtAt }
        : { ...ran, ms, builtAt };
    } finally {
      globalThis.setTimeout = faked;
      jest.useRealTimers();
      restoreNoProxy();
    }
  }

  async function eachWait(
    clock: FakeClock,
    advanceBy: (delay: number) => number = (delay) => delay
  ): Promise<void> {
    for (let index = 0; ; index++) {
      const delay = await Promise.race([clock.ended.then(() => undefined), clock.timerSet(index)]);
      if (delay === undefined) return;
      if (delay !== DISPATCH_WRITE_RETRY.silenceMs) clock.advance(advanceBy(delay));
    }
  }

  const sentNothing = () => {
    expect(runnerAsked).toEqual([]);
    expect(trades).toEqual([]);
    expect(written).toEqual([]);
  };

  const namesNoToken = (argv: readonly string[], stdout: string, stderr: string) => {
    for (const secret of SECRETS) {
      expect(stdout, secret).not.toContain(secret);
      expect(stderr, secret).not.toContain(secret);
      expect(argv.join(" "), secret).not.toContain(secret);
    }
  };

  test("a CI job's result goes out with the placeholder as its DPoP token and no proof of its own", async () => {
    useRowGuard(30_000);
    const argv = [...record, "--observed=--- PASS: TestP (0.01s)"];
    const { code, stdout, stderr } = await spawnJob(argv, jobEnvironment());

    expect({ code, stderr }, stdout).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(stdout)).toEqual(storedWith("--- PASS: TestP (0.01s)"));
    expect(written.map((seen) => [seen.method, seen.path, seen.authorization, seen.dpop])).toEqual([
      ["POST", "/api/v1/projects/ACME/results", `DPoP ${PLACEHOLDER}`, null],
    ]);
    expect({ runner: runnerAsked.length, broker: trades.length }).toEqual({ runner: 0, broker: 0 });
    namesNoToken(argv, stdout, stderr);
  }, 30_000);

  test("with no DISPATCH_RESULTS_TOKEN it refuses before any request, naming agent-secrets result-grant", async () => {
    const { DISPATCH_RESULTS_TOKEN: _placeholder, ...none } = jobEnvironment();
    for (const env of [none, { ...none, DISPATCH_RESULTS_TOKEN: "" }]) {
      const { code, stdout, stderr } = await runJob(record, env);
      expect({ code, stdout, stderr }).toEqual({
        code: 2,
        stdout: "",
        stderr:
          "dispatch: dispatch result --project runs under `agent-secrets result-grant -- …`, which gives it DISPATCH_RESULTS_TOKEN; this environment holds none, so nothing was sent\n",
      });
    }
    const spaced = await runJob(record, { ...none, DISPATCH_RESULTS_TOKEN: `${PLACEHOLDER} x` });
    expect(spaced).toEqual({
      code: 2,
      stdout: "",
      stderr:
        "dispatch: DISPATCH_RESULTS_TOKEN holds white space or a control character, so it is no placeholder `agent-secrets result-grant` gives, and nothing was sent\n",
    });
    sentNothing();
  });

  test("AGENT_SECRETS_MACHINE_IDENTITY=github-actions asks the broker nothing", async () => {
    const { code, stdout } = await runJob(record, {
      ...jobEnvironment(),
      AGENT_SECRETS_MACHINE_IDENTITY: "github-actions",
    });
    expect(code, stdout).toBe(0);
    expect({
      broker: trades.length,
      runner: runnerAsked.length,
      sent: written.map((seen) => [seen.authorization, seen.dpop]),
    }).toEqual({ broker: 0, runner: 0, sent: [[`DPoP ${PLACEHOLDER}`, null]] });
  });

  test("a refusal names no credential either", async () => {
    useRowGuard(30_000);
    const refusal = `The files of .dispatch/spec at ${SPEC_COMMIT} hold no check p-9.`;
    dispatchAnswer = () =>
      Response.json({ code: "CHECK_NOT_IN_FILES", error: refusal }, { status: 409 });
    const argv = record.map((word) => (word === "p-1" ? "p-9" : word));
    const dispatchRefused = await spawnJob(argv, jobEnvironment());
    expect(dispatchRefused.code, dispatchRefused.stdout).toBe(1);
    expect(JSON.parse(dispatchRefused.stdout)).toMatchObject({
      write_outcome_unknown: "CHECK_NOT_IN_FILES",
      status: 409,
      detail: refusal,
      read_back: readBack.replace("p-1", "p-9"),
    });
    namesNoToken(argv, dispatchRefused.stdout, dispatchRefused.stderr);
  }, 30_000);

  test("a result refused for an invalid commit asks for the tested commit before read-back", async () => {
    const invalidCommit = "fff";
    const reason = "commit is the commit the job tested: provide the full commit ID";
    dispatchAnswer = () => Response.json({ code: "RESULT_INPUT", error: reason }, { status: 400 });
    const argv = record.map((word) => (word === SPEC_COMMIT ? invalidCommit : word));
    const { code, stdout } = await runJob(argv, jobEnvironment());
    expect(code, stdout).toBe(1);
    expect(written.map((send) => [send.method, send.path, send.body])).toEqual([
      [
        "POST",
        "/api/v1/projects/ACME/results",
        { check: "p-1", commit: invalidCommit, verdict: "pass" },
      ],
    ]);
    const outcome = JSON.parse(stdout);
    expect(outcome).toMatchObject({
      write_outcome_unknown: "RESULT_INPUT",
      status: 400,
      detail: reason,
    });
    expect(outcome).not.toHaveProperty("read_back");
    expect(outcome.advice).toContain("Find the full commit ID the job tested");
    expect(outcome.advice).toContain("credential authorized to read this project");
  });

  test("a refused result with a full commit keeps the authorized read-back", async () => {
    const reason = "Dispatch could not read the result input.";
    dispatchAnswer = () => Response.json({ code: "RESULT_INPUT", error: reason }, { status: 400 });
    const { code, stdout } = await runJob(record, jobEnvironment());
    expect(code, stdout).toBe(1);
    expect(written.map((send) => [send.method, send.path, send.body])).toEqual([
      [
        "POST",
        "/api/v1/projects/ACME/results",
        { check: "p-1", commit: SPEC_COMMIT, verdict: "pass" },
      ],
    ]);
    expect(JSON.parse(stdout)).toEqual({
      write_outcome_unknown: "RESULT_INPUT",
      status: 400,
      detail: reason,
      read_back: readBack,
      advice:
        "Use a signed-in credential authorized to read this project before submitting another write.",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("an empty --project, --check or --commit is refused before any request, naming the flag", async () => {
    for (const [flag, noun] of [
      ["--project", "project"],
      ["--check", "check"],
      ["--commit", "commit"],
    ] as const) {
      const argv = [...record];
      argv[argv.indexOf(flag) + 1] = "";
      const { code, stdout, stderr } = await runJob(argv, jobEnvironment());
      expect({ code, stderr, lines: stdout.split("\n").slice(0, 2) }, flag).toEqual({
        code: 2,
        stderr: "",
        lines: [
          "dispatch result was not called: 1 problem",
          `- ${flag} is empty, so the call names no ${noun}: a variable that gives it may be empty or unset`,
        ],
      });
    }
    sentNothing();
  });

  const keyCommitted = (other?: string) =>
    Response.json(
      { code: "KEY_COMMITTED", error: "the write landed and its answer was lost" },
      { status: 409, headers: other === undefined ? {} : { "Idempotency-Key": other } }
    );

  test("an echoed KEY_COMMITTED response gives read-back and exits 1", async () => {
    dispatchAnswer = () => keyCommitted();
    const { code, stdout, stderr } = await runJob(record, jobEnvironment());
    expect({ code, stdout: outcomeOnly(stdout), stderr }).toEqual({
      code: 1,
      stdout: unknown("KEY_COMMITTED", 409),
      stderr: "",
    });
    expect(written.map((seen) => [seen.method, seen.path])).toEqual([
      ["POST", "/api/v1/projects/ACME/results"],
    ]);
  });

  test("a 409 KEY_COMMITTED that does not name the write's key back prints write_outcome_unknown and exits 1", async () => {
    for (const named of ["", "another-request-key"]) {
      written.length = 0;
      unkeyed = named === "";
      dispatchAnswer = () => keyCommitted(named === "" ? undefined : named);
      const { code, stdout, stderr } = await runJob(record, jobEnvironment());
      expect({ code, stdout: outcomeOnly(stdout), stderr }, named).toEqual({
        code: 1,
        stdout: unknown("KEY_COMMITTED", 409),
        stderr: "",
      });
      expect(written.map((seen) => [seen.method, seen.path])).toEqual([
        ["POST", "/api/v1/projects/ACME/results"],
      ]);
    }
  });

  function lossyProxy(drops: (write: number) => boolean, dropOthers: boolean) {
    let writes = 0;
    interface Link {
      upstream: Promise<Socket<undefined>>;
      drop: boolean;
    }
    const proxy = Bun.listen<Link>({
      hostname: "127.0.0.1",
      port: 0,
      socket: {
        open(client) {
          client.data = {
            drop: false,
            upstream: Bun.connect({
              hostname: "127.0.0.1",
              port: Number(dispatch.port),
              socket: {
                data(_upstream, answer) {
                  if (client.data.drop) client.end();
                  else client.write(answer);
                },
                close() {
                  client.end();
                },
              },
            }),
          };
        },
        async data(client, request) {
          const line = request.subarray(0, 64).toString("latin1");
          if (/^[A-Z]+ \//.test(line)) {
            const write = line.startsWith("POST /api/v1/projects/");
            if (write) writes += 1;
            client.data.drop = write ? drops(writes) : dropOthers;
          }
          (await client.data.upstream).write(request);
        },
        close(client) {
          void client.data.upstream.then((upstream) => upstream.end());
        },
      },
    });
    return { url: `http://127.0.0.1:${proxy.port}`, stop: () => proxy.stop(true) };
  }

  test("a write that went out and heard no answer prints write_outcome_unknown and exits 1", async () => {
    const proxy = lossyProxy(() => true, false);
    try {
      const ran = await runJob(
        record,
        { ...jobEnvironment(), DISPATCH_URL: proxy.url },
        oneAttempt
      );
      expect({ ...ran, stdout: outcomeOnly(ran.stdout) }).toEqual({
        code: 1,
        stdout: unknown("ECONNRESET"),
        stderr: "",
      });
      expect(written.map((seen) => [seen.method, seen.path])).toEqual([
        ["POST", "/api/v1/projects/ACME/results"],
      ]);
    } finally {
      proxy.stop();
    }
  });

  test("a write whose connection was refused prints no write_outcome_unknown", async () => {
    const closed = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => new Response() });
    const url = `http://127.0.0.1:${closed.port}`;
    closed.stop(true);
    const { code, stdout, stderr } = await runJob(
      record,
      { ...jobEnvironment(), DISPATCH_URL: url },
      oneAttempt
    );
    expect({ code, stderr, unknown: stdout.includes("write_outcome_unknown") }).toEqual({
      code: 1,
      stderr: "",
      unknown: false,
    });
    expect(stdout).toContain("is unreachable: ECONNREFUSED.");
    expect(written).toEqual([]);
  });

  test("losing the answer and then receiving KEY_COMMITTED gives read-back", async () => {
    useRowGuard(30_000);
    const proxy = lossyProxy((write) => write === 1, false);
    dispatchAnswer = () =>
      written.filter((seen) => seen.method === "POST").length === 1
        ? storedAnswer()
        : keyCommitted();
    try {
      const ran = await runJob(record, { ...jobEnvironment(), DISPATCH_URL: proxy.url });
      expect({ ...ran, stdout: outcomeOnly(ran.stdout) }).toEqual({
        code: 1,
        stdout: unknown("KEY_COMMITTED", 409),
        stderr: "",
      });
      expect(written.map((seen) => [seen.method, seen.path])).toEqual([
        ["POST", "/api/v1/projects/ACME/results"],
        ["POST", "/api/v1/projects/ACME/results"],
      ]);
    } finally {
      proxy.stop();
    }
  }, 30_000);

  const shortBound = (totalMs: number, reserveMs: number): ResultBound => ({ totalMs, reserveMs });
  const oneAttempt = shortBound(60_000, 59_500);

  const bodyStart = '{"id":"00000000-0000-4000-8000-';
  const keyOf = (request: Buffer): string =>
    /\r\nidempotency-key: *([^\r\n]*)/i.exec(request.toString("latin1"))?.[1]?.trim() ?? "";
  for (const [name, length, close, endedBy] of [
    ["is cut", 400, true, "Error"],
    ["stalls past the bound", 400, false, "TimeoutError"],
    ["is not the JSON it says it is", bodyStart.length, false, "Error"],
  ] as const) {
    test(`a 201 whose body ${name} prints write_outcome_unknown and exits 1`, async () => {
      useRowGuard(30_000);
      let posts = 0;
      const lost = Bun.listen({
        hostname: "127.0.0.1",
        port: 0,
        socket: {
          data(socket, request) {
            if (!request.subarray(0, 5).toString("latin1").startsWith("POST ")) return;
            posts += 1;
            socket.write(
              "HTTP/1.1 201 Created\r\nContent-Type: application/json\r\n" +
                `Idempotency-Key: ${keyOf(request)}\r\n` +
                `Content-Length: ${length}\r\n\r\n${bodyStart}`
            );
            if (close) socket.end();
          },
        },
      });
      try {
        const ran = await onFakeClock(
          record,
          { ...jobEnvironment(), DISPATCH_URL: `http://127.0.0.1:${lost.port}` },
          shortBound(1_000, 200),
          endedBy === "TimeoutError"
            ? async (clock) => {
                await Promise.race([clock.ended, arrived(() => answersHeard >= 1)]);
                clock.advance(1_000);
                await clock.ended;
              }
            : (clock) => clock.ended
        );
        expect({
          code: ran.code,
          stdout: outcomeOnly(ran.stdout),
          stderr: ran.stderr,
          posts,
          withinTheBound: ran.ms !== undefined && ran.ms <= 1_000,
          clockStill: ran.ms === 0,
        }).toEqual({
          code: 1,
          stdout: unknown("ANSWER_INVALID", 201),
          stderr: "",
          posts: 1,
          withinTheBound: true,
          clockStill: endedBy === "Error",
        });
      } finally {
        lost.stop(true);
      }
    }, 30_000);
  }

  function answeringWhole(
    status: string,
    type: string,
    body: string,
    echo: "this" | "none" | "other" = "this"
  ) {
    const seen = { posts: 0 };
    const server = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: {
        data(socket, request) {
          if (!request.subarray(0, 5).toString("latin1").startsWith("POST ")) return;
          seen.posts += 1;
          const key = keyOf(request);
          const named =
            echo === "none"
              ? ""
              : `Idempotency-Key: ${echo === "this" ? key : `${key}-another`}\r\n`;
          socket.write(
            `HTTP/1.1 ${status}\r\nContent-Type: ${type}\r\n${named}` +
              `Content-Length: ${Buffer.byteLength(body)}\r\n\r\n${body}`
          );
          socket.end();
        },
      },
    });
    return { seen, server };
  }

  for (const [name, type, body] of [
    ["is no JSON, typed text/html", "text/html", "<html><body>not json</body></html>"],
    ["is empty, typed JSON", "application/json", ""],
    ["is the JSON {}", "application/json", "{}"],
    ["is JSON null", "application/json", "null"],
  ] as const) {
    test(`a 201 whose whole body ${name} gives read-back and exits 1`, async () => {
      useRowGuard(30_000);
      const { seen, server } = answeringWhole("201 Created", type, body);
      try {
        const ran = await onFakeClock(
          record,
          { ...jobEnvironment(), DISPATCH_URL: `http://127.0.0.1:${server.port}` },
          shortBound(1_000, 200)
        );
        expect({
          code: ran.code,
          stdout: outcomeOnly(ran.stdout),
          stderr: ran.stderr,
          posts: seen.posts,
        }).toEqual({
          code: 1,
          stdout: unknown("ANSWER_INVALID", 201),
          stderr: "",
          posts: 1,
        });
      } finally {
        server.stop(true);
      }
    }, 30_000);
  }

  test("a 201 whose whole body is the stored result prints it with its id and exits 0", async () => {
    useRowGuard(30_000);
    const { seen, server } = answeringWhole(
      "201 Created",
      "application/json",
      JSON.stringify(stored)
    );
    try {
      const ran = await onFakeClock(
        record,
        { ...jobEnvironment(), DISPATCH_URL: `http://127.0.0.1:${server.port}` },
        shortBound(1_000, 200)
      );
      expect({ code: ran.code, stderr: ran.stderr, posts: seen.posts }).toEqual({
        code: 0,
        stderr: "",
        posts: 1,
      });
      expect(JSON.parse(ran.stdout)).toEqual(stored);
      expect(JSON.parse(ran.stdout).id).toBe(stored.id);
    } finally {
      server.stop(true);
    }
  }, 30_000);

  for (const [name, type, body] of [
    [
      "Dispatch's own refusal",
      "application/json",
      '{"code":"CHECK_NOT_IN_FILES","error":"no such check"}',
    ],
    ["a page that is no JSON", "text/html", "<html><body>refused</body></html>"],
    ["an empty body", "application/json", ""],
    ["the JSON {}", "application/json", "{}"],
  ] as const) {
    test(`a 409 whose body is ${name} gives read-back after one send`, async () => {
      useRowGuard(30_000);
      const { seen, server } = answeringWhole("409 Conflict", type, body);
      try {
        const ran = await onFakeClock(
          record,
          { ...jobEnvironment(), DISPATCH_URL: `http://127.0.0.1:${server.port}` },
          shortBound(1_000, 200)
        );
        expect({ code: ran.code, stderr: ran.stderr, posts: seen.posts }).toEqual({
          code: 1,
          stderr: "",
          posts: 1,
        });
        if (type === "application/json" && body.includes("CHECK_NOT_IN_FILES")) {
          expect(JSON.parse(ran.stdout)).toMatchObject({
            write_outcome_unknown: "CHECK_NOT_IN_FILES",
            status: 409,
            detail: "no such check",
            read_back: readBack,
          });
        } else {
          expect(outcomeOnly(ran.stdout)).toBe(unknown("HTTP_409", 409));
        }
      } finally {
        server.stop(true);
      }
    }, 30_000);
  }

  for (const [name, status, type, body, echo, code] of [
    [
      "a 200 page that names no key back",
      "200 OK",
      "text/html",
      "<html><body>OK</body></html>",
      "none",
      "ANSWER_INVALID",
    ],
    [
      "a 200 with the stored result that names another request's key back",
      "200 OK",
      "application/json",
      JSON.stringify(stored),
      "other",
      "ANSWER_INVALID",
    ],
    [
      "a 204 that names no key back",
      "204 No Content",
      "application/json",
      "",
      "none",
      "ANSWER_INVALID",
    ],
    [
      "a 201 of JSON from a server that is no Dispatch",
      "201 Created",
      "application/json",
      '{"ok":true}',
      "none",
      "ANSWER_INVALID",
    ],
  ] as const) {
    test(`${name} prints write_outcome_unknown and exits 1`, async () => {
      useRowGuard(30_000);
      const { seen, server } = answeringWhole(status, type, body, echo);
      try {
        const ran = await spawnJob(record, {
          ...jobEnvironment(),
          DISPATCH_URL: `http://127.0.0.1:${server.port}`,
        });
        expect({ code: ran.code, stdout: outcomeOnly(ran.stdout), posts: seen.posts }).toEqual({
          code: 1,
          stdout: unknown(code, Number(status.slice(0, 3))),
          posts: 1,
        });
      } finally {
        server.stop(true);
      }
    }, 30_000);
  }

  for (const [name, quotaFirst, status, body, replayed, outcome] of [
    ["invalid 201", undefined, 201, {}, false, "ANSWER_INVALID"],
    ["first quota then invalid 201", "ordinary", 201, {}, false, "FIRST_QUOTA"],
    ["ambiguous quota then invalid 201", "duplicate", 201, {}, false, "HTTP_429"],
    ["ambiguous quota then a matching 201", "duplicate", 201, stored, false, undefined],
    [
      "committed key",
      undefined,
      409,
      { code: "KEY_COMMITTED", error: "the saved answer was lost" },
      false,
      "KEY_COMMITTED",
    ],
    [
      "replayed result without an answer",
      undefined,
      201,
      { code: "ANSWER_NOT_KEPT", error: "the saved answer was too large" },
      true,
      "ANSWER_NOT_KEPT",
    ],
    [
      "first quota then committed key",
      "ordinary",
      409,
      { code: "KEY_COMMITTED", error: "the saved answer was lost" },
      false,
      "FIRST_QUOTA",
    ],
  ] as const) {
    test(`result answer over a socket: ${name}`, async () => {
      useRowGuard(30_000);
      const attempts: Omit<Seen, "body" | "dpop">[] = [];
      const replies: number[] = [];
      const path = "/api/v1/projects/ACME/results";
      const server = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        async fetch(request) {
          const key = request.headers.get("Idempotency-Key");
          attempts.push({
            method: request.method,
            path: new URL(request.url).pathname,
            authorization: request.headers.get("Authorization"),
            key,
            text: await request.text(),
          });
          if (quotaFirst && attempts.length === 1) {
            replies.push(429);
            const quotaBody =
              quotaFirst === "duplicate"
                ? '{"error":"Wait before retrying","code":"FIRST_QUOTA","code":"BROKER_TOKEN_RATE_LIMITED"}'
                : '{"error":"Wait before retrying","code":"FIRST_QUOTA"}';
            return new Response(quotaBody, {
              status: 429,
              headers: { "Content-Type": "application/json", "Retry-After": "1" },
            });
          }
          replies.push(status);
          const headers = new Headers();
          if (key !== null) headers.set("Idempotency-Key", key);
          if (replayed) headers.set("Idempotency-Replayed", "?1");
          return Response.json(body, { status, headers });
        },
      });
      try {
        const ran = await spawnJob(record, {
          ...jobEnvironment(),
          DISPATCH_URL: `http://127.0.0.1:${server.port}`,
          NO_PROXY: process.env.NO_PROXY,
          no_proxy: process.env.no_proxy,
        });
        const first = attempts[0];
        expect(first?.method).toBe("POST");
        expect(first?.path).toBe(path);
        expect(first?.authorization).toBe(`DPoP ${PLACEHOLDER}`);
        expect(attempts.every(({ authorization }) => !authorization?.includes(RESULTS_TOKEN))).toBe(
          true
        );
        expect(first?.key).toMatch(/^[0-9a-f-]{36}$/);
        expect(JSON.parse(first?.text ?? "{}")).toMatchObject({
          check: "p-1",
          commit: SPEC_COMMIT,
          verdict: "pass",
        });
        expect(attempts).toEqual(quotaFirst ? [first, first] : [first]);
        expect(replies).toEqual(quotaFirst ? [429, status] : [status]);
        if (outcome === undefined) {
          expect(ran.code, ran.stdout + ran.stderr).toBe(0);
          expect(JSON.parse(ran.stdout)).toEqual(stored);
        } else {
          expect(ran.code, ran.stdout + ran.stderr).toBe(1);
          expect(JSON.parse(ran.stdout)).toMatchObject({
            write_outcome_unknown: outcome,
            status: quotaFirst ? 429 : status,
            read_back: `dispatch api --path "${path}?commit=${SPEC_COMMIT}&check=p-1"`,
          });
          expect(ran.stdout).not.toContain("landed_without_answer");
        }
      } finally {
        server.stop(true);
      }
    }, 30_000);
  }

  const { predicate, subject } = stored.attestation;
  const another = (change: Partial<typeof stored.attestation>): typeof stored => ({
    ...stored,
    attestation: { ...stored.attestation, ...change },
  });
  for (const [held, body] of [
    ["this call's own stored result", stored],
    [
      "another run's stored result of the same check, verdict and commit",
      routeAnswer(
        "POST /api/v1/projects/{key}/results",
        storedSpecResult(44, "pass", "macos", 2),
        201
      ),
    ],
    [
      "another call's stored result, of another project",
      another({ predicate: { ...predicate, project: "OTHER" } }),
    ],
    [
      "another call's stored result, of another check",
      another({ predicate: { ...predicate, check: "p-2" } }),
    ],
    [
      "another call's stored result, of another verdict",
      another({ predicate: { ...predicate, verdict: "fail" } }),
    ],
    [
      "another call's stored result, of another commit",
      another({
        subject: subject.map((item) => ({ ...item, digest: { gitCommit: "2".repeat(40) } })),
      }),
    ],
  ] as const) {
    test(`a 201 with ${held} that names no key back prints write_outcome_unknown and exits 1`, async () => {
      useRowGuard(30_000);
      const { seen, server } = answeringWhole(
        "201 Created",
        "application/json",
        JSON.stringify(body),
        "none"
      );
      try {
        const ran = await spawnJob(record, {
          ...jobEnvironment(),
          DISPATCH_URL: `http://127.0.0.1:${server.port}`,
        });
        expect({ code: ran.code, stdout: outcomeOnly(ran.stdout), posts: seen.posts }).toEqual({
          code: 1,
          stdout: unknown("ANSWER_INVALID", 201),
          posts: 1,
        });
      } finally {
        server.stop(true);
      }
    }, 30_000);
  }

  test("a 204 that names the key back gives read-back and exits 1", async () => {
    useRowGuard(30_000);
    const { seen, server } = answeringWhole("204 No Content", "application/json", "");
    try {
      const ran = await spawnJob(record, {
        ...jobEnvironment(),
        DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      });
      expect({ code: ran.code, stdout: outcomeOnly(ran.stdout), posts: seen.posts }).toEqual({
        code: 1,
        stdout: unknown("ANSWER_INVALID", 204),
        posts: 1,
      });
    } finally {
      server.stop(true);
    }
  }, 30_000);

  test.each([
    ["no body", null],
    ["uncoded JSON", { error: "Sign in to continue" }],
  ] as const)(
    "a redirect after the origin writes a result leaves its outcome unsettled (%s)",
    async (_, answer) => {
      useRowGuard(30_000);
      const seen = { posts: 0, pages: 0 };
      const originStatuses: number[] = [];
      const proxy = Bun.serve({
        port: 0,
        async fetch(request) {
          if (request.method === "POST") {
            seen.posts += 1;
            const origin = await fetch(new URL(new URL(request.url).pathname, dispatchUrl), {
              method: request.method,
              headers: request.headers,
              body: await request.text(),
            });
            originStatuses.push(origin.status);
            await origin.text();
            const headers = { Location: "/login" };
            return answer === null
              ? new Response(null, { status: 302, headers })
              : Response.json(answer, { status: 302, headers });
          }
          seen.pages += 1;
          return new Response("<html><body>Sign in</body></html>", {
            headers: { "Content-Type": "text/html" },
          });
        },
      });
      try {
        const ran = await spawnJob(record, {
          ...jobEnvironment(),
          DISPATCH_URL: `http://127.0.0.1:${proxy.port}`,
        });
        expect({ code: ran.code, posts: seen.posts, pages: seen.pages }).toEqual({
          code: 1,
          posts: 1,
          pages: 0,
        });
        expect(originStatuses).toEqual([201]);
        expect(written.map(({ body }) => body)).toEqual([
          { commit: SPEC_COMMIT, check: "p-1", verdict: "pass" },
        ]);
        expect(outcomeOnly(ran.stdout)).toBe(unknown("HTTP_302", 302));
      } finally {
        proxy.stop(true);
      }
    },
    30_000
  );

  const posts = (): number => written.filter((seen) => seen.method === "POST").length;
  const sameResultRequest = (): void => {
    const attempts = written.filter((seen) => seen.method === "POST");
    expect(attempts.length).toBeGreaterThan(1);
    expect(attempts.every(({ path }) => path === "/api/v1/projects/ACME/results")).toBe(true);
    expect(attempts[0]?.key).toBeTruthy();
    expect(new Set(attempts.map(({ key }) => key)).size).toBe(1);
    expect(new Set(attempts.map(({ text }) => text)).size).toBe(1);
    expect(attempts[0]?.body).toEqual({ commit: SPEC_COMMIT, check: "p-1", verdict: "pass" });
  };
  const limited = () =>
    Response.json(
      {
        code: "BROKER_TOKEN_RATE_LIMITED",
        error: "too many access tokens checked from this address",
      },
      { status: 429, headers: { "Retry-After": "1" } }
    );
  const tokenNotChecked = {
    unavailable: () =>
      Response.json(
        {
          code: "BROKER_UNAVAILABLE",
          error: "the secrets broker cannot be reached; try again in a minute",
        },
        { status: 503 }
      ),
    proofStore: () =>
      Response.json(
        {
          code: "PROOF_STORE_UNAVAILABLE",
          error:
            "Dispatch's DPoP proof store could not record this request's proof, so the request did nothing; try again in a second",
        },
        { status: 503, headers: { "Retry-After": "1" } }
      ),
  };
  const turnedAway = [
    ["BROKER_UNAVAILABLE", tokenNotChecked.unavailable],
    ["PROOF_STORE_UNAVAILABLE", tokenNotChecked.proofStore],
  ] as const;

  test("typed token refusals and an ordinary 429 can each recover after a wait", async () => {
    useRowGuard(30_000);
    for (const [name, answer] of [...turnedAway, ["BROKER_TOKEN_RATE_LIMITED", limited]] as const) {
      written.length = 0;
      dispatchAnswer = () => (posts() <= 2 ? answer() : storedAnswer());
      const { code, stdout, stderr, ms } = await onFakeClock(
        record,
        jobEnvironment(),
        shortBound(5_000, 1_000),
        eachWait
      );
      expect(
        {
          code,
          stderr,
          waited: ms !== undefined && ms >= 2_000,
          stored: code === 0 ? JSON.parse(stdout) : stdout,
        },
        name
      ).toEqual({ code: 0, stderr: "", waited: true, stored });
      expect(posts(), name).toBe(3);
      sameResultRequest();
    }
  }, 30_000);

  test("a call Dispatch's token check turns away for ever ends at the one bound with one line", async () => {
    useRowGuard(30_000);
    for (const [name, answer] of turnedAway) {
      written.length = 0;
      dispatchAnswer = answer;
      const { code, stdout, stderr, ms } = await onFakeClock(
        record,
        jobEnvironment(),
        shortBound(3_000, 500),
        eachWait
      );
      expect(
        {
          code,
          stderr,
          lines: stdout.split("\n").length,
          withinTheBound: ms !== undefined && ms < 3_000,
        },
        name
      ).toEqual({
        code: 1,
        stderr: "",
        lines: 2,
        withinTheBound: true,
      });
      expect(stdout, name).toContain(name);
      expect(outcomeOnly(stdout)).toBe(unknown(name, 503));
      expect(posts()).toBe(3);
      sameResultRequest();
    }
  }, 30_000);

  test("a wait for Dispatch's token check that ends inside the reserve starts no attempt", async () => {
    const bound = shortBound(3_000, 500);
    const lastRound = bound.totalMs - bound.reserveMs;
    const retryAfterMs = 1_000;
    const clientAsks = 2;
    dispatchAnswer = tokenNotChecked.proofStore;
    let overshotAt: number | undefined;
    const { code, stdout, stderr } = await onFakeClock(record, jobEnvironment(), bound, (clock) =>
      eachWait(clock, (delay) => {
        if (delay !== retryAfterMs || posts() !== clientAsks || overshotAt !== undefined) {
          return delay;
        }
        overshotAt = lastRound + 100;
        return overshotAt - clock.elapsed();
      })
    );

    expect({
      overshot: overshotAt !== undefined && overshotAt > lastRound,
      code,
      stderr,
      posts: posts(),
    }).toEqual({
      overshot: true,
      code: 1,
      stderr: "",
      posts: clientAsks,
    });
    expect(outcomeOnly(stdout)).toBe(unknown("PROOF_STORE_UNAVAILABLE", 503));
  });

  for (const [code, answer] of turnedAway) {
    test(`repeated typed ${code} refusals end at the command bound naming their code`, async () => {
      useRowGuard(30_000);
      const render = spyOn(jobResultRecoveryAdvice, "render");
      try {
        const { ran, askedAt, lastAsk } = await askedOnFakeClock(shortBound(8_000, 1_000), answer);
        expect(render.mock.calls).toEqual([[{ status: 503, code, readBack }]]);
        expect(ran.code).toBe(1);
        expect(ran.stderr).toBe("");
        expect(ran.stdout.trimEnd().split("\n")).toHaveLength(1);
        expect(ran.stdout).toContain(code);
        expect(ran.ms).toBeLessThan(8_000);
        expect(askedAt.length).toBeGreaterThan(2);
        expect(askedAt.filter((at) => at > lastAsk)).toEqual([]);
        sameResultRequest();
      } finally {
        render.mockRestore();
      }
    }, 30_000);

    test(`v3 result recovery keeps an earlier ordinary 429 before ${code}`, async () => {
      useRowGuard(30_000);
      const render = spyOn(jobResultRecoveryAdvice, "render");
      const storedResults: unknown[] = [];
      try {
        const { ran, askedAt, lastAsk } = await askedOnFakeClock(
          shortBound(3_000, 1_500),
          (asks) => {
            if (asks > 1) return answer();
            storedResults.push(written[0]?.body);
            return Response.json(
              { code: "FIRST_QUOTA", error: "The reply is unconfirmed." },
              {
                status: 429,
                headers: { "Retry-After": "1" },
              }
            );
          }
        );
        expect(askedAt).toEqual([0, 1_000]);
        expect(askedAt.filter((at) => at > lastAsk)).toEqual([]);
        expect(storedResults).toEqual([{ commit: SPEC_COMMIT, check: "p-1", verdict: "pass" }]);
        expect(render.mock.calls).toEqual([[{ code: "FIRST_QUOTA", status: 429, readBack }]]);
        expect(ran.code).toBe(1);
        expect(ran.stderr).toBe("");
        expect(outcomeOnly(ran.stdout)).toBe(unknown("FIRST_QUOTA", 429));
        if (process.env.DISPATCH_ADVICE_REVIEW === "1") {
          console.log(JSON.stringify({ result_advice: ran.stdout }));
        }
        sameResultRequest();
      } finally {
        render.mockRestore();
      }
    }, 30_000);
  }

  test("result recovery emits isolated advice controls for review", async () => {
    useRowGuard(30_000);
    const renderAdvice = jobResultRecoveryAdvice.render;
    const advice =
      "Use a signed-in credential authorized to read this project before submitting another write.";
    const controls: [string, (text: string) => string][] = [
      ["baseline", (text) => text],
      [
        "wrong stage",
        (text) =>
          text.replace(advice, "Dispatch confirmed authentication before refusing the write."),
      ],
      ["handler entered", (text) => text.replace(advice, "Dispatch called the result handler.")],
      ["handler stored", (text) => text.replace(advice, "Dispatch stored the result.")],
      ["wrong next action", (text) => text.replace(advice, "Treat the command as a success.")],
      [
        "retry beyond bound",
        (text) => text.replace(advice, "Keep retrying past the command deadline."),
      ],
      ["missing read-back", (text) => text.replace("read_back", "unrelated_read")],
      [
        "correct paraphrase",
        (text) =>
          text.replace(
            advice,
            "Read the result with an authorized credential before writing again."
          ),
      ],
    ];
    const emitted: string[] = [];
    for (const [code, answer] of turnedAway) {
      for (const [name, substitute] of controls) {
        written.length = 0;
        let replaced = "";
        const render = spyOn(jobResultRecoveryAdvice, "render").mockImplementation((decision) => {
          const original = renderAdvice(decision);
          replaced = substitute(original);
          if (name !== "baseline") expect(replaced, name).not.toBe(original);
          return replaced;
        });
        try {
          const { ran, askedAt } = await askedOnFakeClock(shortBound(3_000, 1_500), answer);
          expect(render.mock.calls).toHaveLength(1);
          expect(render.mock.calls[0]?.[0]).toMatchObject({
            code,
            status: 503,
            readBack,
          });
          expect(askedAt).toEqual([0, 1_000]);
          expect(ran).toMatchObject({ code: 1, stderr: "", stdout: `${replaced}\n` });
          sameResultRequest();
          emitted.push(ran.stdout);
        } finally {
          render.mockRestore();
        }
      }

      for (const outcome of ["The result may already have been stored.", "No result was stored."]) {
        written.length = 0;
        const storedResults: unknown[] = [];
        const told = `The later attempt received ${code} during job token verification, before its result handler ran. ${outcome}`;
        const render = spyOn(jobResultRecoveryAdvice, "render").mockReturnValue(told);
        try {
          const { ran, askedAt } = await askedOnFakeClock(shortBound(3_000, 1_500), (asks) => {
            if (asks > 1) return answer();
            storedResults.push(written[0]?.body);
            return Response.json(
              { code: "FIRST_QUOTA", error: "The reply is unconfirmed." },
              {
                status: 429,
                headers: { "Retry-After": "1" },
              }
            );
          });
          expect(render.mock.calls).toEqual([[{ code: "FIRST_QUOTA", status: 429, readBack }]]);
          expect(askedAt).toEqual([0, 1_000]);
          expect(storedResults).toHaveLength(1);
          expect(ran).toMatchObject({ code: 1, stderr: "", stdout: `${told}\n` });
          sameResultRequest();
          emitted.push(ran.stdout);
        } finally {
          render.mockRestore();
        }
      }
    }
    if (process.env.DISPATCH_ADVICE_REVIEW === "1") {
      for (const text of emitted) console.log(JSON.stringify({ result_advice: text }));
    }
  }, 30_000);

  test("a Dispatch that never answers ends the call at the one bound as an outcome unknown", async () => {
    useRowGuard(90_000);
    const { promise: never } = Promise.withResolvers<Response>();
    dispatchAnswer = () => never;
    const ran = await onFakeClock(
      record,
      jobEnvironment(),
      shortBound(3_000, 500),
      async (clock) => {
        await arrived(() => written.length >= 1);
        clock.advance(3_000);
        await clock.ended;
      }
    );
    expect({
      code: ran.code,
      stdout: outcomeOnly(ran.stdout),
      stderr: ran.stderr,
      atTheBound: ran.ms === 3_000,
    }).toEqual({
      code: 1,
      stdout: unknown("TimeoutError"),
      stderr: "",
      atTheBound: true,
    });
  }, 90_000);

  async function askedOnFakeClock(
    bound: ResultBound,
    answer: (asks: number) => Response,
    builtInMs = 0
  ) {
    const askedAt: number[] = [];
    let elapsed = (): number => Number.NaN;
    dispatchAnswer = () => {
      askedAt.push(elapsed());
      return answer(askedAt.length);
    };
    const ran = await onFakeClock(
      record,
      jobEnvironment(),
      bound,
      (clock) => {
        elapsed = clock.elapsed;
        return eachWait(clock);
      },
      undefined,
      builtInMs
    );
    return { ran, askedAt, lastAsk: bound.totalMs - bound.reserveMs };
  }

  test("a client built slowly asks nothing after the command's last round", async () => {
    const { ran, askedAt, lastAsk } = await askedOnFakeClock(
      shortBound(4_000, 1_000),
      limited,
      100
    );

    expect({
      builtAt: ran.builtAt,
      firstAskAfterTheBuild: askedAt[0] !== undefined && askedAt[0] >= 100,
      askedAfterLastRound: askedAt.filter((at) => at > lastAsk),
    }).toEqual({ builtAt: 100, firstAskAfterTheBuild: true, askedAfterLastRound: [] });
  });

  test("a KEY_IN_FLIGHT for the whole bound asks nothing in the reserve and ends naming its code", async () => {
    const { ran, askedAt, lastAsk } = await askedOnFakeClock(
      shortBound(10_000, 3_000),
      keyInFlight
    );

    expect({
      code: ran.code,
      stdout: outcomeOnly(ran.stdout),
      stderr: ran.stderr,
      askedAgain: askedAt.length > 1,
      askedInReserve: askedAt.filter((at) => at > lastAsk),
      endedBeforeReserve: ran.ms !== undefined && ran.ms <= lastAsk,
    }).toEqual({
      code: 1,
      stdout: unknown(IDEMPOTENCY_KEY_IN_FLIGHT, 409),
      stderr: "",
      askedAgain: true,
      askedInReserve: [],
      endedBeforeReserve: true,
    });
  });

  test.each([
    ["BROKER_TOKEN_RATE_LIMITED", shortBound(3_000, 500), [0, 1_000]],
    ["BROKER_TOKEN_RATE_LIMITED", shortBound(8_000, 1_000), [0, 1_000, 3_000, 7_000]],
    ["EDIT_QUEUE_FULL", shortBound(60_000, 14_000), [0, 1_000, 3_000, 7_000, 15_000]],
  ] as const)("an ordinary 429 %s ends uncertain within %j", async (code, bound, times) => {
    const { ran, askedAt, lastAsk } = await askedOnFakeClock(bound, () =>
      Response.json({ code }, { status: 429, headers: { "Retry-After": "1" } })
    );

    expect({
      code: ran.code,
      stdout: outcomeOnly(ran.stdout),
      stderr: ran.stderr,
      askedAt,
      askedInReserve: askedAt.filter((at) => at > lastAsk),
      endedWithinBound: ran.ms !== undefined && ran.ms < bound.totalMs,
    }).toEqual({
      code: 1,
      stdout: unknown(code, 429),
      stderr: "",
      askedAt: [...times],
      askedInReserve: [],
      endedWithinBound: true,
    });
    sameResultRequest();
  });

  const noRoute = (): Response =>
    Response.json(
      { code: "NOT_FOUND", error: `${NO_ROUTE_MESSAGE_PREFIX}POST /api/v1/projects/ACME/results` },
      { status: 404 }
    );

  test("a no-route answer is asked again only while the retry starts before the reserve, and ends naming no route", async () => {
    const bound = shortBound(10_000, 8_000);
    const { ran, askedAt, lastAsk } = await askedOnFakeClock(bound, noRoute);

    expect({
      code: ran.code,
      stdout: outcomeOnly(ran.stdout),
      stderr: ran.stderr,
      asks: askedAt.length,
      retriedAfterItsWait: askedAt[1] !== undefined && askedAt[1] >= 750 && askedAt[1] <= 1_250,
      askedInReserve: askedAt.filter((at) => at > lastAsk),
      withinTheBound: ran.ms !== undefined && ran.ms < bound.totalMs,
    }).toEqual({
      code: 1,
      stdout: unknown("NOT_FOUND", 404),
      stderr: "",
      asks: 2,
      retriedAfterItsWait: true,
      askedInReserve: [],
      withinTheBound: true,
    });
  });

  test("a write that may have landed and then meets no route ends as an outcome unknown", async () => {
    const bound = shortBound(10_000, 8_500);
    const { ran, askedAt, lastAsk } = await askedOnFakeClock(bound, (asks) =>
      asks === 1
        ? new Response("<html><body>504 Gateway Time-out</body></html>", {
            status: 504,
            headers: { "Content-Type": "text/html" },
          })
        : noRoute()
    );

    expect({
      code: ran.code,
      stdout: outcomeOnly(ran.stdout),
      stderr: ran.stderr,
      asks: askedAt.length,
      askedInReserve: askedAt.filter((at) => at > lastAsk),
      withinTheBound: ran.ms !== undefined && ran.ms < bound.totalMs,
    }).toEqual({
      code: 1,
      stdout: unknown("NOT_FOUND", 404),
      stderr: "",
      asks: 2,
      askedInReserve: [],
      withinTheBound: true,
    });
  });

  const airlocked = "https://dispatch.ci-results.test";
  const proxyUrl = (proxy: StubProxy): string =>
    proxy.url.replace("http://", `http://agent-secrets:${PLACEHOLDER}@`);
  const AIRLOCK_FORWARDED = "Cipher-Proxy-Forwarded";
  const AIRLOCK_CODE = "Cipher-Proxy-Code";
  const airlockLine = (status: number, code: string | null, said: string): string =>
    `${JSON.stringify({ airlock_refused: { status, code, said } })}\n`;

  test("a CONNECT the proxy refuses with 407 ends the write at once: its status and code, nothing was sent, no write_outcome_unknown", async () => {
    useRowGuard(30_000);
    const proxy = startStubProxy(() => ({
      status: 407,
      reason: "Proxy Authentication Required",
      code: "GRANT_NOT_LIVE",
    }));
    try {
      const ran = await spawnJob(record, {
        ...jobEnvironment(),
        DISPATCH_URL: airlocked,
        HTTPS_PROXY: proxyUrl(proxy),
      });
      expect({
        code: ran.code,
        stdout: ran.stdout,
        stderr: ran.stderr,
        connects: proxy.connects,
      }).toEqual({
        code: 1,
        stdout: airlockLine(
          407,
          "GRANT_NOT_LIVE",
          "AIRLOCK_TUNNEL_REFUSED: the airlock proxy refused the connection (407 Proxy Authentication Required); nothing was sent to Dispatch"
        ),
        stderr: "",
        connects: ["dispatch.ci-results.test:443"],
      });
      expect(written).toEqual([]);
      namesNoToken(record, ran.stdout, ran.stderr);
    } finally {
      proxy.stop();
    }
  }, 30_000);

  test("an overridden fetch reports repeated 503 CONNECT refusals as unknown within the bound", async () => {
    useRowGuard(30_000);
    const proxy = startStubProxy(() => ({
      status: 503,
      reason: "Service Unavailable",
      code: "GRANT_UNREADABLE",
    }));
    try {
      const ran = await onFakeClock(
        record,
        { ...jobEnvironment(), DISPATCH_URL: airlocked },
        shortBound(5_000, 1_000),
        eachWait,
        proxyUrl(proxy)
      );
      expect({
        code: ran.code,
        stdout: outcomeOnly(ran.stdout),
        stderr: ran.stderr,
        askedAgain: proxy.connects.length >= 2,
        withinTheBound: ran.ms !== undefined && ran.ms < 5_000,
      }).toEqual({
        code: 1,
        stdout: unknown("ERR_PROXY_TUNNEL"),
        stderr: "",
        askedAgain: true,
        withinTheBound: true,
      });
      expect(written).toEqual([]);
    } finally {
      proxy.stop();
    }
  }, 30_000);

  test("a CONNECT refusal reported by an override cannot settle an earlier attempt", async () => {
    useRowGuard(30_000);
    const proxy = startStubProxy((connect) =>
      connect === 1
        ? "open-then-close"
        : { status: 407, reason: "Proxy Authentication Required", code: "GRANT_NOT_LIVE" }
    );
    try {
      const ran = await onFakeClock(
        record,
        { ...jobEnvironment(), DISPATCH_URL: airlocked },
        shortBound(5_000, 1_000),
        eachWait,
        proxyUrl(proxy)
      );
      expect({
        code: ran.code,
        stdout: outcomeOnly(ran.stdout),
        stderr: ran.stderr,
        connects: proxy.connects.length,
      }).toEqual({
        code: 1,
        stdout: unknown("ERR_PROXY_TUNNEL"),
        stderr: "",
        connects: 3,
      });
      expect(proxy.connects).toEqual(Array(3).fill("dispatch.ci-results.test:443"));
      expect(written).toEqual([]);
    } finally {
      proxy.stop();
    }
  }, 30_000);

  const airlockRefusal = (status: number, code: string, words: string) => () =>
    new Response(words, {
      status,
      headers: {
        [AIRLOCK_FORWARDED]: "false",
        [AIRLOCK_CODE]: code,
        "Content-Type": "text/plain; charset=utf-8",
      },
    });

  test("a 403 with forwarding headers on the ordinary result route reports uncertainty", async () => {
    const words =
      "airlock: a request to this host carries the grant's placeholder as its one Authorization header, DPoP <placeholder>; this one does not, so nothing was sent (answer 7f3a)";
    dispatchAnswer = airlockRefusal(403, "NO_PLACEHOLDER", `${words} ${PLACEHOLDER}`);
    const { code, stdout, stderr } = await runJob(record, jobEnvironment());
    expect({ code, stdout: outcomeOnly(stdout), stderr, posts: posts() }).toEqual({
      code: 1,
      stdout: unknown("HTTP_403", 403),
      stderr: "",
      posts: 1,
    });
    namesNoToken(record, stdout, stderr);
  });

  const airlockAfterSend = (status: number, code: string, words: string) => () =>
    new Response(words, {
      status,
      headers: {
        [AIRLOCK_FORWARDED]: "unknown",
        [AIRLOCK_CODE]: code,
        "Content-Type": "text/plain; charset=utf-8",
      },
    });

  test("the ordinary result route uses the HTTP status for retries and uncertainty despite forwarding headers", async () => {
    useRowGuard(30_000);
    const broke = airlockAfterSend(
      502,
      "UPSTREAM_UNREACHABLE",
      "airlock: dispatch.example: stream error: stream ID 1; INTERNAL_ERROR; received from peer"
    );
    const cut = airlockAfterSend(
      407,
      "GRANT_NOT_LIVE",
      "airlock: grant is expired, revoked, or its session ended (answer 7f3a)"
    );
    const rows: readonly (readonly [
      name: string,
      answer: () => Response | Promise<Response>,
      code: number,
      stdout: (out: string) => boolean,
      askedAgain: boolean,
    ])[] = [
      [
        "a 502 after the write was sent, then stored",
        () => (posts() <= 1 ? broke() : storedAnswer()),
        0,
        (out) => JSON.stringify(JSON.parse(out)) === JSON.stringify(stored),
        true,
      ],
      [
        "a 502 after the write was sent, for the whole bound",
        broke,
        1,
        (out) => outcomeOnly(out) === unknown("HTTP_502", 502),
        true,
      ],
      [
        "a 407 with an unverified proxy code ends the write before another attempt",
        () => (posts() <= 1 ? cut() : storedAnswer()),
        1,
        (out) => outcomeOnly(out) === unknown("HTTP_407", 407),
        false,
      ],
      [
        "a 407 of a grant that ended while Dispatch held the write, for the whole bound",
        cut,
        1,
        (out) => outcomeOnly(out) === unknown("HTTP_407", 407),
        false,
      ],
      [
        "a 502 with an unverified claim that nothing was sent",
        airlockRefusal(
          502,
          "UPSTREAM_UNREACHABLE",
          "airlock: dispatch.example: dial tcp: connection refused"
        ),
        1,
        (out) => outcomeOnly(out) === unknown("HTTP_502", 502),
        true,
      ],
    ];
    const seen: unknown[] = [];
    for (const [name, answer, wanted, printed, again] of rows) {
      written.length = 0;
      dispatchAnswer = answer;
      const ran = await onFakeClock(record, jobEnvironment(), shortBound(5_000, 1_000), eachWait);
      let matched = false;
      try {
        matched = printed(ran.stdout);
      } catch {}
      seen.push({
        name,
        code: ran.code === wanted ? true : ran.code,
        printed: matched ? true : ran.stdout,
        askedAgain: posts() > 1 === again ? true : posts(),
      });
      namesNoToken(record, ran.stdout, ran.stderr);
    }
    expect(seen).toEqual(
      rows.map(([name]) => ({ name, code: true, printed: true, askedAgain: true }))
    );
  }, 30_000);

  test("a marked 503 on the ordinary result route retries under the same key and can stay uncertain", async () => {
    useRowGuard(30_000);
    const unreadable = airlockRefusal(
      503,
      "GRANT_UNREADABLE",
      "airlock: the grant could not be read"
    );
    const rows: readonly (readonly [
      name: string,
      answer: () => Response | Promise<Response>,
      code: number,
      stdout: (out: string) => boolean,
    ])[] = [
      [
        "twice, then stored",
        () => (posts() <= 2 ? unreadable() : storedAnswer()),
        0,
        (out) => JSON.stringify(JSON.parse(out)) === JSON.stringify(stored),
      ],
      [
        "for the whole bound",
        unreadable,
        1,
        (out) => outcomeOnly(out) === unknown("HTTP_503", 503),
      ],
      [
        "Dispatch's own 503, the control",
        () => Response.json({ code: "UNAVAILABLE", error: "internal" }, { status: 503 }),
        1,
        (out) => outcomeOnly(out) === unknown("UNAVAILABLE", 503),
      ],
    ];
    for (const [name, answer, wanted, printed] of rows) {
      written.length = 0;
      dispatchAnswer = answer;
      const ran = await onFakeClock(record, jobEnvironment(), shortBound(5_000, 1_000), eachWait);
      expect(
        {
          code: ran.code,
          stderr: ran.stderr,
          printed: printed(ran.stdout),
          askedAgain: posts() >= 3,
        },
        `${name}: ${ran.stdout}`
      ).toEqual({ code: wanted, stderr: "", printed: true, askedAgain: true });
    }
  }, 30_000);

  test("no value the call prints starts a line of its own or is a workflow command", async () => {
    useRowGuard(120_000);
    const long = "y".repeat(100_000);
    const values: readonly (readonly [
      name: string,
      value: string,
      text: string,
      json: string,
      excerpted: string,
    ])[] = [
      [
        "a line break",
        "p\n::error::line",
        "p\\n::error::line",
        '"p\\n::error::line"',
        "p ::error::line",
      ],
      [
        "a carriage return",
        "p\r::warning::cr",
        "p\\r::warning::cr",
        '"p\\r::warning::cr"',
        "p ::warning::cr",
      ],
      [
        "control characters",
        "p\u001b[2K\u000b\u0085::error::c",
        "p\\x1b[2K\\v\\u0085::error::c",
        '"p\\u001b[2K\\u000b\\u0085::error::c"',
        "p\\x1b[2K \\u0085::error::c",
      ],
      ["an error command", "::error::x", "::error::x", '"::error::x"', "::error::x"],
      [
        "a command of the second form",
        "##[group]x",
        "##\\x5bgroup]x",
        '"##\\u005bgroup]x"',
        "##\\x5bgroup]x",
      ],
      ["a mask command", "::add-mask::x", "::add-mask::x", '"::add-mask::x"', "::add-mask::x"],
      [
        "a stop of command processing",
        "::stop-commands::t",
        "::stop-commands::t",
        '"::stop-commands::t"',
        "::stop-commands::t",
      ],
      [
        "a very long line",
        `${long}\n::error::long`,
        `${long}\\n::error::long`,
        `"${long}\\n::error::long"`,
        `${"y".repeat(120)}…;`,
      ],
    ];
    const withValue = (flag: string, value: string): string[] => {
      const argv = [...record];
      argv[argv.indexOf(flag) + 1] = value;
      return argv;
    };
    const sent = (): Record<string, string> =>
      (written.at(-1)?.body ?? {}) as Record<string, string>;
    const refused = (code: string, error: string) =>
      Response.json({ code, error }, { status: code === "COMMIT_NOT_THE_RUNS" ? 403 : 409 });
    const listing = async (answer: () => Response, extra: readonly string[] = []) => {
      dispatchAnswer = answer;
      const session = {
        PATH: process.env.PATH,
        HOME: stateDir,
        DISPATCH_STATE_DIR: stateDir,
        DISPATCH_URL: dispatchUrl,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: "ses-results-listing",
        DISPATCH_TOKEN: fixtureSecret("session"),
      };
      const argv = ["results", "--project", "ACME", "--commit", SPEC_COMMIT, ...extra];
      const text = await runJob(argv, session);
      const json = await runJob([...argv, "--json"], session);
      return {
        code: text.code || json.code,
        stdout: `${text.stdout}${json.stdout}`,
        stderr: `${text.stderr}${json.stderr}`,
      };
    };
    function checkRecovery(
      output: string,
      code: string,
      status: number,
      check: string,
      commit: string
    ): void {
      const answer = JSON.parse(output);
      expect(answer).toMatchObject({
        write_outcome_unknown: code,
        status,
        detail: expect.any(String),
      });
      expect(answer.read_back).toMatch(/^dispatch api --path "[^"]+"$/);
      const recovered = new URL(answer.read_back.split('"')[1] ?? "", dispatchUrl);
      expect(recovered.pathname).toBe("/api/v1/projects/ACME/results");
      expect([...recovered.searchParams.entries()].sort()).toEqual([
        ["check", check],
        ["commit", commit],
      ]);
    }
    const places: readonly (readonly [
      place: string,
      shows: "text" | "json" | "excerpted" | "detail" | "none",
      run: (value: string) => Promise<{ code: number; stdout: string; stderr: string }>,
    ])[] = [
      [
        "the project key",
        "none",
        (value) => runJob(withValue("--project", value), jobEnvironment()),
      ],
      [
        "the check id, in a dry run",
        "json",
        (value) => runJob([...withValue("--check", value), "--dry-run"], jobEnvironment()),
      ],
      [
        "the check id, in Dispatch's refusal",
        "none",
        async (value) => {
          const before = posts();
          dispatchAnswer = () =>
            refused(
              "CHECK_NOT_THIS_JOBS",
              `check ${sent().check} names the job "lint", and this token's job is "go-checks" (check run 7001, "go-checks"): a job writes results only for the checks that name it`
            );
          const answer = await runJob(withValue("--check", value), jobEnvironment());
          expect(posts() - before).toBe(1);
          expect(sent().check).toBe(value);
          checkRecovery(answer.stdout, "CHECK_NOT_THIS_JOBS", 409, value, SPEC_COMMIT);
          expect(answer.stdout).not.toContain("7001");
          return answer;
        },
      ],
      [
        "the commit, in Dispatch's refusal",
        "none",
        async (value) => {
          const before = posts();
          dispatchAnswer = () =>
            refused(
              "COMMIT_NOT_THE_RUNS",
              `the result is for commit ${sent().commit}, and this token's run tested commit ${SPEC_COMMIT}: a job writes results only for the commit that it tested`
            );
          const answer = await runJob(withValue("--commit", value), jobEnvironment());
          expect(posts() - before).toBe(1);
          expect(sent().commit).toBe(value);
          const recovery = JSON.parse(answer.stdout);
          expect(recovery).toMatchObject({
            write_outcome_unknown: "COMMIT_NOT_THE_RUNS",
            status: 403,
            detail:
              "Dispatch reported that the submitted commit differs from the commit the job tested.",
          });
          expect(recovery).not.toHaveProperty("read_back");
          expect(recovery.advice).toContain("Find the full commit ID the job tested");
          return answer;
        },
      ],
      [
        "the observed text, refused as a flag",
        "text",
        (value) => runJob([...record, "--observed", `--- ${value}`], jobEnvironment()),
      ],
      [
        "the observed file's name, refused as unreadable",
        "text",
        (value) => runJob([...record, "--observed-file", `${stateDir}/${value}`], jobEnvironment()),
      ],
      [
        "Dispatch's error text",
        "detail",
        (value) => {
          dispatchAnswer = () => refused("CHECK_NOT_IN_FILES", value);
          return runJob(record, jobEnvironment());
        },
      ],
      [
        "Dispatch's error code",
        "none",
        (value) => {
          dispatchAnswer = () => refused(value, "the result is refused");
          return runJob(record, jobEnvironment());
        },
      ],
      [
        "a body that is not Dispatch's JSON",
        "none",
        (value) => {
          dispatchAnswer = () =>
            new Response(value, { status: 400, headers: { "Content-Type": "text/plain" } });
          return runJob(record, jobEnvironment());
        },
      ],
      [
        "a spec file's name in Dispatch's refusal",
        "detail",
        (value) => {
          dispatchAnswer = () =>
            refused(
              "SPEC_FILES_REFUSED",
              `the spec files of example-org/example-repo at ${SPEC_COMMIT} have 1 problem, so they hold no check to write a result for. The first: .dispatch/spec/${value}.md:1: a-lonely-statement: leaf-without-check: no statement is under it and no check serves it`
            );
          return runJob(record, jobEnvironment());
        },
      ],
      [
        "the stored result's observed text",
        "none",
        async (value) => {
          const before = posts();
          let storedObservation = "";
          dispatchAnswer = () => {
            storedObservation = (sent().observed ?? "").replace(/\r\n?/g, "\n");
            return storedAnswer(storedWith(storedObservation));
          };
          const answer = await runJob([...record, "--observed", value], jobEnvironment());
          expect(posts() - before).toBe(1);
          expect(answer.code).toBe(0);
          expect(storedObservation.length).toBeGreaterThan(0);
          const kept = JSON.parse(answer.stdout);
          expect(kept.id).toBe(stored.id);
          expect(kept.attestation.predicate.observed).toBe(storedObservation);
          return answer;
        },
      ],
      [
        "a gateway response with unverified forwarding headers",
        "none",
        async (value) => {
          dispatchAnswer = () =>
            new Response(value, {
              status: 403,
              headers: { [AIRLOCK_FORWARDED]: "false", [AIRLOCK_CODE]: "NO_PLACEHOLDER" },
            });
          const result = await runJob(record, jobEnvironment());
          expect(outcomeOnly(result.stdout)).toBe(unknown("HTTP_403", 403));
          return result;
        },
      ],
      [
        "a write response with an unsafe error code",
        "none",
        async (value) => {
          const before = posts();
          dispatchAnswer = () => Response.json({ code: value, error: "internal" }, { status: 500 });
          const result = await runJob(record, jobEnvironment(), oneAttempt);
          expect(result.code).toBe(1);
          expect(posts() - before).toBe(1);
          expect(outcomeOnly(result.stdout)).toBe(unknown("HTTP_500", 500));
          return result;
        },
      ],
      [
        "a listed result's leg, in the listing and as --json",
        "text",
        (value) =>
          listing(() => Response.json({ results: [storedSpecResult(44, "fail", value, 1)] })),
      ],
      [
        "a listed read of a run, in the --reads listing and as --json",
        "text",
        (value) =>
          listing(
            () =>
              Response.json({
                results: [],
                run_reads: [
                  {
                    repository: "example-org/example-repo",
                    run_id: value,
                    attempt: 1,
                    workflow_path: value,
                    event: value,
                    outcome: "refused",
                    reason_code: value,
                    reason: value,
                    results: 0,
                    read_at: value,
                  },
                ],
              }),
            ["--reads"]
          ),
      ],
    ];
    const defaults = { dispatchAnswer };
    const failed: string[] = [];
    for (const [place, shows, run] of places) {
      for (const [name, value, text, json, excerpted] of values) {
        ({ dispatchAnswer } = defaults);
        const { code, stdout, stderr } = await run(value);
        const out = `${stdout}${stderr}`;
        const lines = out.split(/\r\n|[\n\r\u0085\u2028\u2029]/);
        const commands = lines.filter(
          (line) => line.trimStart().startsWith("::") || line.includes("##[")
        );
        const unescaped = [...out.matchAll(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu)]
          .map(([character]) => character)
          .filter((character) => character !== "\n");
        const shown =
          shows === "none" ||
          (shows === "detail"
            ? JSON.parse(stdout).detail?.includes(
                name === "a very long line" ? "y".repeat(120) : text
              )
            : out.includes(
                { text, json, excerpted: JSON.stringify(excerpted).slice(1, -1) }[shows]
              ));
        if (commands.length > 0 || unescaped.length > 0 || !shown) {
          const characters = unescaped.map((character) => character.codePointAt(0)?.toString(16));
          failed.push(
            `${place}, ${name}: exit ${code}, ${commands.length} workflow command lines, ` +
              `unescaped [${characters.join(" ")}], value shown ${shown}, printed ` +
              JSON.stringify(out.slice(0, 160))
          );
        }
      }
    }
    expect(failed).toEqual([]);
  }, 120_000);

  test("--issue and --project are exclusive, refused before any request", async () => {
    for (const env of [
      jobEnvironment(),
      { ...jobEnvironment(), DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-1" },
    ]) {
      const { code, stdout } = await runJob([...record, "--issue", "DSP-1"], env);
      expect(code, stdout).toBe(2);
      expect(stdout).toContain("exactly one of issue and project is required");
    }
    sentNothing();
  });

  test("an argument of an issue's record is refused with --project", async () => {
    for (const [flag, value, field] of [
      ["--role", "implementer", "role"],
      ["--surface", "api", "surface"],
      ["--run", "go test ./...", "run"],
      ["--negative-control", "The test without its check.", "negative_control"],
      ["--failed", "0", "failed"],
      ["--skipped", "0", "skipped"],
      ["--excluded", "0", "excluded"],
      ["--screenshot", "dispatch://DSP-1/artifact/shot-png", "screenshots"],
      ["--retract", "00000000-0000-4000-8000-000000000041", "retract"],
    ] as const) {
      const { code, stdout } = await runJob([...record, flag, value], jobEnvironment());
      expect(code, `${flag}: ${stdout}`).toBe(2);
      expect(stdout, flag).toContain(`This call also carries ${field}.`);
    }
    sentNothing();
  });

  test("posts the body {commit, check, verdict, observed} and nothing else", async () => {
    const env = { ...jobEnvironment(), DISPATCH_TOKEN: fixtureSecret("person") };
    const observed = "panic: test timed out after 10m0s";
    const withObserved = await runJob(
      [...record.map((word) => (word === "pass" ? "could_not_run" : word)), "--observed", observed],
      env
    );
    expect(withObserved.code, withObserved.stdout).toBe(0);
    const bare = await runJob(record, env);
    expect(bare.code, bare.stdout).toBe(0);

    expect(written.map((seen) => seen.body)).toStrictEqual([
      { commit: SPEC_COMMIT, check: "p-1", verdict: "could_not_run", observed },
      { commit: SPEC_COMMIT, check: "p-1", verdict: "pass" },
    ]);
    expect(written.map((seen) => seen.authorization)).toEqual([
      `DPoP ${PLACEHOLDER}`,
      `DPoP ${PLACEHOLDER}`,
    ]);
  });

  test("sends what a result keeps of observed: its start and its end around the note, with what Dispatch cannot store replaced", async () => {
    const start = SPEC_CHECK_OBSERVED_START;
    const end = SPEC_CHECK_OBSERVED_END;
    const note = SPEC_CHECK_OBSERVED_CUT_NOTE;
    const rows: [name: string, content: string | Buffer, sent: string][] = [
      [
        "a log of 1 MiB",
        `=== RUN   TestP\n${"x".repeat(1024 * 1024)}--- FAIL: TestP\n`,
        `=== RUN   TestP\n${"x".repeat(start - 16)}${note}${"x".repeat(end - 16)}--- FAIL: TestP\n`,
      ],
      [
        "a text of the bound",
        "é".repeat(SPEC_CHECK_OBSERVED_MAX),
        "é".repeat(SPEC_CHECK_OBSERVED_MAX),
      ],
      [
        "a text one past the bound",
        `s${"é".repeat(SPEC_CHECK_OBSERVED_MAX - 1)}e`,
        `s${"é".repeat(start - 1)}${note}${"é".repeat(end - 1)}e`,
      ],
      [
        "a text outside the basic plane",
        "🙂".repeat(2500),
        `${"🙂".repeat(start)}${note}${"🙂".repeat(end)}`,
      ],
      [
        "a NUL and bytes that are not UTF-8",
        Buffer.from([0x61, 0x00, 0x62, 0xff, 0x63]),
        "a\uFFFDb\uFFFDc",
      ],
    ];
    for (const [name, content] of rows) {
      const file = join(stateDir, `observed-${name.replaceAll(" ", "-")}.txt`);
      writeFileSync(file, content);
      const ran = await runJob([...record, "--observed-file", file], jobEnvironment());
      expect(ran.code, `${name}: ${ran.stdout}`).toBe(0);
    }

    const sent = written.map(({ body }) =>
      body !== null &&
      typeof body === "object" &&
      "observed" in body &&
      typeof body.observed === "string"
        ? body.observed
        : ""
    );
    expect(sent).toEqual(rows.map(([, , kept]) => kept));
    for (const kept of sent.slice(0, 4)) expect([...kept].length).toBe(SPEC_CHECK_OBSERVED_MAX);
  });

  test("a failing test's log of 10,000 characters sends its first line and its --- FAIL line, with the note between them", async () => {
    const first = "=== RUN   TestX\n";
    const last = "--- FAIL: TestX (0.01s)\n";
    const log = join(stateDir, "observed-failing.txt");
    writeFileSync(log, `${first}${"x\n".repeat((10_000 - first.length - last.length) / 2)}${last}`);
    const ran = await runJob([...record, "--observed-file", log], jobEnvironment());
    expect(ran.code, ran.stdout).toBe(0);
    const body = written[0]?.body as { observed?: string } | undefined;
    const sent = body?.observed ?? "";
    const note = sent.indexOf(SPEC_CHECK_OBSERVED_CUT_NOTE);
    expect({
      characters: [...sent].length,
      first: sent.startsWith(first),
      last: sent.endsWith(last),
      noteBetween:
        note >= first.length &&
        note + SPEC_CHECK_OBSERVED_CUT_NOTE.length <= sent.length - last.length,
    }).toEqual({ characters: SPEC_CHECK_OBSERVED_MAX, first: true, last: true, noteBetween: true });
  });
});
