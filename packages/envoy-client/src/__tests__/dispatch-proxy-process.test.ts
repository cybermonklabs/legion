import { afterEach, beforeEach, expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import {
  chmodSync,
  existsSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { connect } from "node:net";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { Duplex } from "node:stream";
import { text as streamText } from "node:stream/consumers";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { TEST_MAIN_GUARD_MS } from "../../test/command-guards";
import { brokerStandIns } from "./broker-stand-ins";

interface Spawned {
  readonly child: Bun.Subprocess;
  readonly socket: string;
  readonly done: string;
  readonly stdout: string;
  readonly stderr: string;
}

const spawned = new Set<Spawned>();

afterEach(async () => {
  const runs = [...spawned];
  spawned.clear();
  for (const run of runs) writeFileSync(run.done, "");
  await within(
    Promise.allSettled(runs.map((run) => run.child.exited)),
    3_000,
    "every proxy this row started exited"
  ).catch(() => undefined);
  for (const run of runs) {
    if (run.child.exitCode === null && run.child.signalCode === null) run.child.kill("SIGKILL");
  }
  await Promise.allSettled(runs.map((run) => run.child.exited));
});

const makeDirectory = temporaryDirectories("dpp");

const { podEnvironment, servers, stubBroker, stubDispatch, projectedToken } =
  brokerStandIns("dispatch-proxy-process");

const ENTRY = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");

const SESSION = "ses-1";

const DONE_LOOP = 'while [ ! -e "$0" ]; do sleep 0.02; done';

const BROKER_REFUSAL = "no entry lists the account this token names";

function exitLine(requests: number, trades: number, renewed: number): string {
  return `dispatch proxy: ${requests} requests, ${trades} trades, ${renewed} after BROKER_TOKEN_NOT_ACTIVE`;
}

function lastLine(text: string): string {
  return text.trimEnd().split("\n").at(-1) ?? "";
}

let stateDir = "";
beforeEach(() => {
  stateDir = makeDirectory("state");
});

type Environment = Record<string, string | undefined>;

function podProxyEnvironment(brokerUrl: string, dispatchUrl: string): Environment {
  return {
    PATH: process.env.PATH,
    TMPDIR: process.env.TMPDIR,
    ...podEnvironment(brokerUrl, dispatchUrl),
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: SESSION,
    DISPATCH_TOKEN_BROKER: "1",
    DISPATCH_STATE_DIR: stateDir,
  };
}

async function within<T>(promise: Promise<T>, ms: number, what: string): Promise<T> {
  const late = Promise.withResolvers<never>();
  const timer = setTimeout(() => late.reject(new Error(`not done within ${ms} ms: ${what}`)), ms);
  try {
    return await Promise.race([promise, late.promise]);
  } finally {
    clearTimeout(timer);
  }
}

function socketPath(): string {
  return join(makeDirectory(), "d.sock");
}

function spawnProxy(
  env: Environment,
  command: (done: string) => readonly string[] = (done) => ["bash", "-c", DONE_LOOP, done],
  options: { readonly socket?: string; readonly input?: string } = {}
): Spawned & { readonly stdin: string } {
  const dir = makeDirectory("io");
  const socket = options.socket ?? socketPath();
  const done = join(dir, "done");
  const files = {
    stdin: join(dir, "stdin"),
    stdout: join(dir, "stdout"),
    stderr: join(dir, "stderr"),
  };
  writeFileSync(files.stdin, options.input ?? "");
  const childEnv: Record<string, string> = {};
  for (const [name, value] of Object.entries(env)) {
    if (value !== undefined) childEnv[name] = value;
  }
  const child = Bun.spawn(
    [process.execPath, ENTRY, "proxy", "--socket", socket, "--", ...command(done)],
    {
      cwd: dir,
      env: { ...childEnv, ...bunCacheOff },
      stdin: Bun.file(files.stdin),
      stdout: Bun.file(files.stdout),
      stderr: Bun.file(files.stderr),
    }
  );
  const run = { child, socket, done, ...files };
  spawned.add(run);
  return run;
}

function written(run: Spawned): { stdout: string; stderr: string } {
  const read = (file: string) => (existsSync(file) ? readFileSync(file, "utf-8") : "");
  return { stdout: read(run.stdout), stderr: read(run.stderr) };
}

function accepts(path: string): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  const probe = connect(path);
  probe.once("connect", () => {
    probe.destroy();
    resolve(true);
  });
  probe.once("error", () => {
    probe.destroy();
    resolve(false);
  });
  return promise;
}

async function untilAccepting(run: Spawned): Promise<void> {
  await until(`the proxy's socket ${run.socket} to accept a connection`, () => {
    if (run.child.exitCode !== null || run.child.signalCode !== null) {
      const { stdout, stderr } = written(run);
      throw new Error(
        `dispatch proxy exited ${run.child.exitCode ?? run.child.signalCode} before its socket ${run.socket} accepted a connection; standard output: ${JSON.stringify(stdout)}; standard error: ${JSON.stringify(stderr)}`
      );
    }
    return accepts(run.socket);
  });
}

async function untilMade(path: string, run: Spawned): Promise<void> {
  await until(`${path} to be made`, () => {
    if (run.child.exitCode !== null || run.child.signalCode !== null) {
      throw new Error(
        `dispatch proxy exited ${run.child.exitCode ?? run.child.signalCode} before ${path} was made`
      );
    }
    return existsSync(path);
  });
}

async function exitOf(run: Spawned): Promise<{ code: number; stdout: string; stderr: string }> {
  const code = await settled("dispatch proxy to exit", run.child.exited);
  return { code, ...written(run) };
}

function finish(run: Spawned): Promise<{ code: number; stdout: string; stderr: string }> {
  writeFileSync(run.done, "");
  return exitOf(run);
}

async function viaSocket(socket: string, path: string, init: RequestInit = {}): Promise<number> {
  return settled(
    `the proxy's answer to ${init.method ?? "GET"} ${path}`,
    (async () => {
      const response = await fetch(`http://dispatch${path}`, {
        ...init,
        unix: socket,
        redirect: "manual",
      });
      await response.arrayBuffer();
      return response.status;
    })()
  );
}

function refusingBroker(): { url: string; asked: number[] } {
  const asked: number[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () => {
      asked.push(Date.now());
      return Response.json(
        { error: "invalid_grant", error_description: BROKER_REFUSAL },
        { status: 400 }
      );
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, asked };
}

function socketInodes(pid: number): Set<string> {
  const inodes = new Set<string>();
  for (const fd of readdirSync(`/proc/${pid}/fd`)) {
    let target = "";
    try {
      target = readlinkSync(`/proc/${pid}/fd/${fd}`);
    } catch {
      continue;
    }
    const inode = /^socket:\[(\d+)\]$/.exec(target)?.[1];
    if (inode !== undefined) inodes.add(inode);
  }
  return inodes;
}

function listeningTcpInodes(): { readonly inodes: Set<string>; readonly tables: number } {
  const inodes = new Set<string>();
  let tables = 0;
  for (const table of ["/proc/net/tcp", "/proc/net/tcp6"]) {
    let text: string;
    try {
      text = readFileSync(table, "utf-8");
    } catch {
      continue;
    }
    tables += 1;
    for (const line of text.split("\n").slice(1)) {
      const fields = line.trim().split(/\s+/);
      if (fields[3] === "0A" && fields[9] !== undefined) inodes.add(fields[9]);
    }
  }
  return { inodes, tables };
}

const LISTENING_FLAGS = "00010000";

function unixSocketInode(path: string): string | undefined {
  for (const line of readFileSync("/proc/net/unix", "utf-8").split("\n").slice(1)) {
    const fields = line.trim().split(/\s+/);
    if (fields[7] === path && fields[3] === LISTENING_FLAGS) return fields[6];
  }
  return undefined;
}

function filesUnder(dir: string): string[] {
  return readdirSync(dir, { recursive: true })
    .map((entry) => join(dir, String(entry)))
    .filter((path) => statSync(path).isFile());
}

const SIGNAL_SCRIPT = [
  'import { existsSync, writeFileSync } from "node:fs";',
  "const [signal, ready, marker, answered, done, limit] = process.argv.slice(2);",
  "process.on(signal, async () => {",
  '  writeFileSync(marker, "");',
  '  let status = "";',
  "  try {",
  '    const answer = await fetch("http://dispatch/api/v1/issues", {',
  "      unix: process.env.DISPATCH_PROXY_SOCKET,",
  "    });",
  "    status = String(answer.status);",
  "  } catch (error) {",
  '    status = "no answer: " + String(error);',
  "  }",
  "  writeFileSync(answered, status);",
  "  process.exit(7);",
  "});",
  'writeFileSync(ready, "");',
  "const until = Date.now() + Number(limit);",
  "setInterval(() => {",
  "  if (existsSync(done) || Date.now() > until) process.exit(9);",
  "}, 20);",
  "",
].join("\n");

function bearerFile(): { readonly path: string; readonly bearer: string } {
  const bearer = fixtureSecret("dsp");
  const path = join(makeDirectory(), "dispatch-token");
  writeFileSync(path, `${bearer}\n`, { mode: 0o600 });
  return { path, bearer };
}

const LONG_ROW_GUARD_MS = 120_000;

test(
  "routes native recovery reads through the authenticated Unix proxy",
  async () => {
    useRowGuard(TEST_MAIN_GUARD_MS);
    const broker = stubBroker(3600);
    const asked: { method: string; route: string; authorization: string }[] = [];
    const dispatch = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: (request) => {
        const url = new URL(request.url);
        asked.push({
          method: request.method,
          route: url.pathname + url.search,
          authorization: request.headers.get("Authorization") ?? "",
        });
        return Response.json({});
      },
    });
    servers.push(dispatch);
    const env = podProxyEnvironment(broker.url, `http://127.0.0.1:${dispatch.port}`);
    const routes = [
      "/api/v2/issues/DSP-1/workflow",
      "/api/v2/projects/DSP/issues?limit=100&continuation=true",
    ];
    for (const route of routes) {
      const direct = Bun.spawn([process.execPath, ENTRY, "api", "--path", route, "--dry-run"], {
        env: { ...env, ...bunCacheOff },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [code, stdout, stderr] = await Promise.all([
        direct.exited,
        new Response(direct.stdout).text(),
        new Response(direct.stderr).text(),
      ]);
      expect(code, route).toBe(2);
      expect(stdout + stderr, route).toContain("is no route under /api/v1");
    }
    expect(asked).toEqual([]);

    const viaProxy = spawnProxy(env);
    await untilAccepting(viaProxy);
    for (const route of routes) expect(await viaSocket(viaProxy.socket, route), route).toBe(200);
    expect(asked).toEqual(
      routes.map((route) => ({
        method: "GET",
        route,
        authorization: `DPoP ${broker.trades[0]?.token}`,
      }))
    );
    expect((await finish(viaProxy)).code).toBe(0);
  },
  TEST_MAIN_GUARD_MS
);

interface RecoveryUpdate {
  readonly key: string;
  readonly sequence: number;
  readonly status: "todo" | "backlog";
}

const START_UPDATE = { key: "EXAMPLE-7", sequence: 7, status: "todo" } as const;
const CLEANUP_UPDATE = { key: "EXAMPLE-11", sequence: 11, status: "backlog" } as const;
const INTEREST_PATH = `/v1/interests/${SESSION}`;

async function runStagingObservation(update: RecoveryUpdate, reply: "1" | "0" | null) {
  useRowGuard(TEST_MAIN_GUARD_MS);
  const before = {
    key: update.key,
    project: "EXAMPLE",
    repo: "example/recovery-staging-sandbox",
    title: "Recovery issue in triage",
    status: "triage",
    last_seq: update.sequence,
  };
  const path = `/api/v1/issues/${before.key}`;
  const observationFile = join(stateDir, "observation.json");
  const broker = stubBroker(3600);
  const events: string[] = [];
  const patches: {
    readonly keyed: boolean;
    readonly observation: unknown;
    readonly status: unknown;
    readonly expectedSequence: unknown;
    readonly labels: unknown;
    readonly labelsAdd: unknown;
  }[] = [];
  const dispatch = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const { pathname } = new URL(request.url);
      const authorization = request.headers.get("Authorization");
      const authenticated =
        Boolean(request.headers.get("DPoP")) &&
        broker.trades.some(({ token }) => authorization === `DPoP ${token}`);
      events.push(
        `${authenticated ? "authenticated" : "unauthenticated"} ${request.method} ${pathname}`
      );
      if (!authenticated) return Response.json({ error: "unauthorized" }, { status: 401 });
      if (request.method === "GET" && pathname === INTEREST_PATH) {
        return Response.json({
          session_id: SESSION,
          machine_id: "fixture-machine",
          dir: stateDir,
          topics: [],
        });
      }
      if (pathname !== path) return Response.json({ error: "unknown issue" }, { status: 404 });
      if (request.method === "GET") return Response.json({ ...before, labels: [] });
      if (request.method !== "PATCH")
        return Response.json({ error: "unexpected method" }, { status: 405 });

      const observation: unknown = existsSync(observationFile)
        ? JSON.parse(readFileSync(observationFile, "utf8"))
        : null;
      const key = request.headers.get("Idempotency-Key");
      const body = (await request.json()) as Record<string, unknown>;
      patches.push({
        keyed: Boolean(key?.trim()),
        observation,
        status: body.status,
        expectedSequence: body.expected_sequence,
        labels: body.labels,
        labelsAdd: body.labels_add,
      });
      return Response.json(
        {
          ...before,
          status: update.status,
          last_seq: update.sequence + 1,
          labels: update.status === "todo" ? ["legion"] : [],
        },
        { headers: key === null ? {} : { "Idempotency-Key": key } }
      );
    },
  });
  servers.push(dispatch);

  const child = spawn(
    process.execPath,
    [
      ENTRY,
      "--staging-observe-issue-update-v1",
      "issue-update",
      "--issue",
      update.key,
      "--expected-sequence",
      String(update.sequence),
      "--status",
      update.status,
      ...(update.status === "todo" ? ["--labels-add", "legion"] : []),
    ],
    {
      cwd: stateDir,
      env: {
        ...podEnvironment(broker.url, `http://127.0.0.1:${dispatch.port}`),
        ...bunCacheOff,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: SESSION,
        DISPATCH_STATE_DIR: stateDir,
        DISPATCH_TOKEN_BROKER: "1",
        TMPDIR: stateDir,
      },
      stdio: ["ignore", "pipe", "pipe", reply === null ? "ignore" : "pipe"],
    }
  );
  const exit = Promise.withResolvers<number | null>();
  child.once("close", exit.resolve);
  child.once("error", exit.reject);
  const channel = child.stdio[3];
  const read = `authenticated GET ${path}`;
  async function receiveObservation(): Promise<void> {
    if (reply === null) return;
    if (!(channel instanceof Duplex)) {
      throw new Error("missing observation socket on file descriptor 3");
    }
    const lines = createInterface({ input: channel });
    for await (const line of lines) {
      expect(events).toEqual([read]);
      const received: unknown = JSON.parse(line);
      expect(received).toEqual(before);
      writeFileSync(observationFile, `${line}\n`);
      events.push("recorded observation");
      channel.end(reply);
      events.push(`sent acknowledgement ${reply}`);
    }
  }

  try {
    if (child.stdout === null || child.stderr === null) throw new Error("missing Dispatch output");
    const [code, stdout, stderr] = await settled(
      "the staging observation command to exit",
      Promise.all([
        exit.promise,
        streamText(child.stdout),
        streamText(child.stderr),
        receiveObservation(),
      ])
    );
    return {
      before,
      code,
      stdout,
      stderr,
      events,
      patches,
      read,
      patch: `authenticated PATCH ${path}`,
    };
  } finally {
    if (child.exitCode === null && child.signalCode === null) {
      child.kill("SIGKILL");
      child.stdout?.destroy();
      child.stderr?.destroy();
    }
    channel?.destroy();
    await exit.promise.catch(() => undefined);
  }
}

test.each([
  ["start", START_UPDATE, ["legion"]],
  ["triage cleanup", CLEANUP_UPDATE, undefined],
] as const)(
  "sends the keyed staging %s PATCH after recording and acknowledging the real Dispatch observation",
  async (_action, update, labelsAdd) => {
    const { before, code, events, patches, read, patch } = await runStagingObservation(update, "1");
    expect(events).toEqual([
      read,
      "recorded observation",
      "sent acknowledgement 1",
      patch,
      `authenticated GET ${INTEREST_PATH}`,
    ]);
    expect(patches).toEqual([
      {
        keyed: true,
        observation: before,
        status: update.status,
        expectedSequence: update.sequence,
        labels: undefined,
        labelsAdd,
      },
    ]);
    expect(code).toBe(0);
  },
  TEST_MAIN_GUARD_MS
);

test(
  "refuses the staging start PATCH after a real Dispatch read when the acknowledgement is refused",
  async () => {
    const { code, stdout, stderr, events, patches, read } = await runStagingObservation(
      START_UPDATE,
      "0"
    );
    expect(events).toEqual([read, "recorded observation", "sent acknowledgement 0"]);
    expect(patches).toHaveLength(0);
    expect(code).toBe(1);
    expect(
      (stdout + stderr).includes("staging runner did not store the Dispatch issue observation")
    ).toBe(true);
  },
  TEST_MAIN_GUARD_MS
);

test(
  "refuses a valid fenced staging start before contacting Dispatch without a private channel",
  async () => {
    const { code, stderr, events, patches } = await runStagingObservation(START_UPDATE, null);
    expect(events).toEqual([]);
    expect(patches).toHaveLength(0);
    expect(code).toBe(2);
    expect(
      stderr.includes("staging issue observation needs a fenced update and a private channel")
    ).toBe(true);
  },
  TEST_MAIN_GUARD_MS
);

test(
  "opens no TCP listener",
  async () => {
    useRowGuard(TEST_MAIN_GUARD_MS);
    const broker = stubBroker(3600);
    const dispatch = stubDispatch();
    const run = spawnProxy(podProxyEnvironment(broker.url, dispatch.url));
    await untilAccepting(run);

    const held = socketInodes(run.child.pid);
    const { inodes: listening, tables } = listeningTcpInodes();
    expect(tables).toBeGreaterThan(0);
    expect([...held].filter((inode) => listening.has(inode))).toEqual([]);
    const bound = unixSocketInode(run.socket);
    expect(bound).toBeDefined();
    expect(held.has(bound ?? "")).toBe(true);

    const { code } = await finish(run);
    expect(code).toBe(0);
    expect(existsSync(run.socket)).toBe(false);
  },
  TEST_MAIN_GUARD_MS
);

test(
  "gives its command its own standard input, output and error",
  async () => {
    useRowGuard(TEST_MAIN_GUARD_MS);
    const broker = stubBroker(3600);
    const dispatch = stubDispatch();
    const line = `a line from the test ${randomUUID()}`;
    const run = spawnProxy(
      podProxyEnvironment(broker.url, dispatch.url),
      () => [
        "bash",
        "-c",
        String.raw`read -r line; printf "out:%s\n" "$line"; printf "err-line\n" >&2; for n in 0 1 2; do printf "fd%s=%s\n" "$n" "$(readlink /proc/$$/fd/$n)" >&2; done`,
      ],
      { input: `${line}\n` }
    );

    const { code, stdout, stderr } = await exitOf(run);

    expect({ code, stderr }).toMatchObject({ code: 0 });
    expect(stdout).toBe(`out:${line}\n`);
    const lines = stderr.split("\n");
    expect(lines).toContain("err-line");
    expect(lines).toContain(`fd0=${realpathSync(run.stdin)}`);
    expect(lines).toContain(`fd1=${realpathSync(run.stdout)}`);
    expect(lines).toContain(`fd2=${realpathSync(run.stderr)}`);
    expect(lastLine(stderr)).toBe(exitLine(0, 1, 0));
    expect(existsSync(run.socket)).toBe(false);
  },
  TEST_MAIN_GUARD_MS
);

test(
  "exits with its command's status",
  async () => {
    useRowGuard(TEST_MAIN_GUARD_MS);
    const broker = stubBroker(3600);
    const dispatch = stubDispatch();
    const env = podProxyEnvironment(broker.url, dispatch.url);

    for (const status of [0, 3]) {
      const run = spawnProxy(env, () => ["bash", "-c", `exit ${status}`]);
      const { code, stdout, stderr } = await exitOf(run);
      expect({ status, code, stdout }).toEqual({ status, code: status, stdout: "" });
      expect(lastLine(stderr), `exit ${status}`).toBe(exitLine(0, 1, 0));
      expect(existsSync(run.socket), `exit ${status}`).toBe(false);
    }
  },
  TEST_MAIN_GUARD_MS
);

test("exits with 128 plus the number of a real-time signal, which Bun names by its number, that ended its command", async () => {
  useRowGuard(TEST_MAIN_GUARD_MS);
  const broker = stubBroker(3600);
  const dispatch = stubDispatch();
  const run = spawnProxy(podProxyEnvironment(broker.url, dispatch.url), () => [
    "bash",
    "-c",
    "kill -36 $$",
  ]);
  const { code, stdout, stderr } = await exitOf(run);
  expect({ code, stdout, last: lastLine(stderr) }).toEqual({
    code: 128 + 36,
    stdout: "",
    last: exitLine(0, 1, 0),
  });
  expect(existsSync(run.socket)).toBe(false);
}, 45_000);

test(
  "answers 127 for a command that does not exist and 126 for one that is not executable",
  async () => {
    useRowGuard(TEST_MAIN_GUARD_MS);
    const broker = stubBroker(3600);
    const dispatch = stubDispatch();
    const env = podProxyEnvironment(broker.url, dispatch.url);
    const notExecutable = join(makeDirectory(), "not-executable");
    writeFileSync(notExecutable, "#!/bin/sh\nexit 0\n");
    chmodSync(notExecutable, 0o644);

    for (const [what, command, status] of [
      ["a command that does not exist", "dispatch-proxy-test-no-such-command", 127],
      ["a command that is not executable", notExecutable, 126],
    ] as const) {
      const run = spawnProxy(env, () => [command]);
      const { code, stdout } = await exitOf(run);
      expect({ what, code, stdout }).toEqual({ what, code: status, stdout: "" });
      expect(existsSync(run.socket), what).toBe(false);
    }
  },
  TEST_MAIN_GUARD_MS
);

test(
  "sends SIGTERM and SIGINT to its command, keeps serving until the command ends, and exits with its status",
  async () => {
    useRowGuard(TEST_MAIN_GUARD_MS);
    const broker = stubBroker(3600);
    const dispatch = stubDispatch();
    const env = podProxyEnvironment(broker.url, dispatch.url);
    const script = join(makeDirectory("script"), "signalled.mjs");
    writeFileSync(script, SIGNAL_SCRIPT);

    for (const signal of ["SIGTERM", "SIGINT"] as const) {
      const dir = makeDirectory(signal);
      const ready = join(dir, "ready");
      const marker = join(dir, "marker");
      const answered = join(dir, "answered");
      dispatch.asked.length = 0;
      const run = spawnProxy(env, (done) => [
        process.execPath,
        script,
        signal,
        ready,
        marker,
        answered,
        done,
        String(TEST_MAIN_GUARD_MS),
      ]);
      await untilAccepting(run);
      await untilMade(ready, run);

      run.child.kill(signal);
      const { code, stderr } = await exitOf(run);

      expect({ signal, code }).toEqual({ signal, code: 7 });
      expect(existsSync(marker), signal).toBe(true);
      expect(readFileSync(answered, "utf-8"), signal).toBe("200");
      expect(dispatch.asked, signal).toHaveLength(1);
      expect(lastLine(stderr), signal).toBe(exitLine(1, 1, 0));
      expect(existsSync(run.socket), signal).toBe(false);
    }
  },
  TEST_MAIN_GUARD_MS
);

test(
  "exits with its command's status, removes its socket and ends with its exit line when it is sent SIGHUP",
  async () => {
    useRowGuard(TEST_MAIN_GUARD_MS);
    const broker = stubBroker(3600);
    const dispatch = stubDispatch();
    const dir = makeDirectory("hangup");
    const ready = join(dir, "ready");
    const status = join(dir, "status");
    const run = spawnProxy(podProxyEnvironment(broker.url, dispatch.url), (done) => [
      "bash",
      "-c",
      `trap 'echo 7 > "$2"; exit 7' HUP; touch "$1"; ${DONE_LOOP}; echo 9 > "$2"; exit 9`,
      done,
      ready,
      status,
    ]);
    await untilAccepting(run);
    await untilMade(ready, run);

    run.child.kill("SIGHUP");
    await Promise.race([run.child.exited, Bun.sleep(500)]);
    writeFileSync(run.done, "");
    const { code, stderr } = await exitOf(run);
    await until("the command to record the status it exits with", () => existsSync(status));
    const recorded = readFileSync(status, "utf-8").trim();

    expect({ code: String(code), last: lastLine(stderr) }).toEqual({
      code: recorded,
      last: exitLine(0, 1, 0),
    });
    expect(existsSync(run.socket)).toBe(false);
  },
  TEST_MAIN_GUARD_MS
);

type Exit = (pod: Environment, what: string) => Promise<void>;

async function exitsOnASignal(pod: Environment): Promise<void> {
  const ready = join(makeDirectory("ready"), "ready");
  const signalled = spawnProxy(pod, (done) => [
    "bash",
    "-c",
    `touch "$1"; ${DONE_LOOP}`,
    done,
    ready,
  ]);
  await untilAccepting(signalled);
  await untilMade(ready, signalled);
  signalled.child.kill("SIGTERM");
  const killed = await exitOf(signalled);
  expect({ code: killed.code, last: lastLine(killed.stderr) }).toEqual({
    code: 128 + 15,
    last: exitLine(0, 1, 0),
  });
  expect(existsSync(signalled.socket)).toBe(false);
}

async function exitsWithoutItsCommand(pod: Environment): Promise<void> {
  const cannot = spawnProxy(pod, () => ["dispatch-proxy-test-no-such-command"]);
  const missing = await exitOf(cannot);
  expect({ code: missing.code, last: lastLine(missing.stderr) }).toEqual({
    code: 127,
    last: exitLine(0, 1, 0),
  });
  expect(existsSync(cannot.socket)).toBe(false);
}

function failsToStart(change: (pod: Environment) => Environment, taken?: () => string): Exit {
  return async (pod, what) => {
    const env = change(pod);
    const socket = taken?.();
    const marker = join(makeDirectory(), "ran");
    const run = spawnProxy(env, () => ["touch", marker], socket === undefined ? {} : { socket });
    const { code, stderr } = await exitOf(run);
    expect({ what, code, last: lastLine(stderr) }).toEqual({
      what,
      code: 2,
      last: exitLine(0, 0, 0),
    });
    expect(existsSync(marker), what).toBe(false);
    if (socket === undefined) expect(existsSync(run.socket), what).toBe(false);
    else expect(readFileSync(socket, "utf-8")).toBe("kept\n");
  };
}

function takenSocketPath(): string {
  const taken = socketPath();
  writeFileSync(taken, "kept\n");
  return taken;
}

const EXITS: readonly (readonly [what: string, exits: Exit])[] = [
  ["a signal", exitsOnASignal],
  ["a command that cannot run", exitsWithoutItsCommand],
  [
    "no DISPATCH_TOKEN_BROKER",
    failsToStart((pod) => ({ ...pod, DISPATCH_TOKEN_BROKER: undefined })),
  ],
  ["DISPATCH_TOKEN_BROKER empty", failsToStart((pod) => ({ ...pod, DISPATCH_TOKEN_BROKER: "" }))],
  [
    "a DISPATCH_TOKEN_FILE and no DISPATCH_TOKEN_BROKER",
    failsToStart((pod) => ({
      ...pod,
      DISPATCH_TOKEN_BROKER: undefined,
      DISPATCH_TOKEN_FILE: bearerFile().path,
    })),
  ],
  ["no DISPATCH_HOST", failsToStart((pod) => ({ ...pod, DISPATCH_HOST: undefined }))],
  ["no DISPATCH_SESSION_ID", failsToStart((pod) => ({ ...pod, DISPATCH_SESSION_ID: undefined }))],
  ["no AGENT_SECRETS_URL", failsToStart((pod) => ({ ...pod, AGENT_SECRETS_URL: undefined }))],
  [
    "a first trade the broker refuses for good",
    failsToStart((pod) => ({ ...pod, AGENT_SECRETS_URL: refusingBroker().url })),
  ],
  ["a socket path that exists", failsToStart((pod) => pod, takenSocketPath)],
];

test.each(EXITS)("prints the exit line on every exit of a run: %s", async (what, exits) => {
  const broker = stubBroker(3600);
  const dispatch = stubDispatch();
  await exits(podProxyEnvironment(broker.url, dispatch.url), what);
});

test(
  "prints no credential",
  async () => {
    useRowGuard(LONG_ROW_GUARD_MS);
    const broker = stubBroker(3600);
    const dispatch = stubDispatch();
    const refusing = refusingBroker();
    const pod = podProxyEnvironment(broker.url, dispatch.url);
    const handed = bearerFile();

    const serving = spawnProxy(pod);
    await untilAccepting(serving);
    expect(await viaSocket(serving.socket, "/api/v1/issues")).toBe(200);
    expect(await viaSocket(serving.socket, "/api/v1/issues/DSP-1/events")).toBe(200);
    expect(
      await viaSocket(serving.socket, "/api/v1/issues/DSP-1/comments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Idempotency-Key": randomUUID() },
        body: JSON.stringify({ body: "Shipped." }),
      })
    ).toBe(200);
    expect(await viaSocket(serving.socket, "/api/v1/issues/DSP-1", { method: "DELETE" })).toBe(405);
    expect((await finish(serving)).code).toBe(0);
    expect(existsSync(serving.socket)).toBe(false);

    const refused = spawnProxy(podProxyEnvironment(refusing.url, dispatch.url), () => ["true"]);
    expect((await exitOf(refused)).code).toBe(2);
    const bearer = spawnProxy(
      { ...pod, DISPATCH_TOKEN_BROKER: undefined, DISPATCH_TOKEN_FILE: handed.path },
      () => ["true"]
    );
    expect((await exitOf(bearer)).code).toBe(2);

    const credentials = [
      ...broker.trades.map((trade) => trade.token),
      projectedToken,
      handed.bearer,
    ];
    expect(broker.trades.length).toBeGreaterThan(0);
    const outputs = [serving, refused, bearer].flatMap((run) => [run.stdout, run.stderr]);
    for (const file of [...outputs, ...filesUnder(stateDir)]) {
      const bytes = readFileSync(file);
      for (const credential of credentials) {
        expect(bytes.includes(credential), `${file} holds a credential`).toBe(false);
      }
    }
  },
  LONG_ROW_GUARD_MS
);
