/** Bun owns the external fixtures and the second real Dispatch process for c-effective.
 *  Browser oracles read the original harness server. Registration probes read both processes.
 *  Only the second process enables the merge window. Its real reconcile, attribution, worker
 *  and evaluator store the lending.
 *  No database client, SQL, rank fixture, pass fixture or verdict fixture is used here. */
import { execFile, spawn } from "node:child_process";
import { generateKeyPairSync } from "node:crypto";
import { accessSync, constants, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { connect, type NatsConnection, StringCodec } from "nats";

import { compareTimestamps } from "../web/src/lib/timestamps";
import { baseUrl, userHeaders } from "./api";
import { type StackBus, stackBus } from "./harness-bus";
import { stackValue } from "./harness-ports";
import { stackPassSharedInput, stackPassSigningKey } from "./harness-stack-pass";
import {
  awaitFact,
  databaseUrlRefusal,
  type PipedRunning,
  Supervisor,
  watchOutput,
} from "./local-instance-support";

const exec = promisify(execFile);
const root = fileURLToPath(new URL("../../../", import.meta.url));
const envoy = join(root, "packages/envoy");
const daemon = join(root, "packages/daemon");
const [lower, upper, output] = process.argv.slice(2);
const repository = "acme/widgets";

/** Use the browser lane's binaries without Go; a local run builds the same small commands. */
async function binary(name: string, module: string, pkg: string): Promise<string> {
  const supplied = process.env.DISPATCH_E2E_BROKER_BIN_DIR?.trim();
  if (supplied) {
    const path = resolve(supplied, name);
    accessSync(path, constants.X_OK);
    return path;
  }
  const dir = join(module, "out/dispatch-e2e-rank");
  mkdirSync(dir, { recursive: true });
  const path = join(dir, name);
  await exec("flock", [join(dir, ".build.lock"), "go", "build", "-o", path, pkg], {
    cwd: module,
    maxBuffer: 16 * 1024 * 1024,
  });
  return path;
}

async function unusedPort(): Promise<number> {
  const socket = createServer();
  const opened = Promise.withResolvers<void>();
  socket.once("error", opened.reject);
  socket.listen(0, "127.0.0.1", opened.resolve);
  await opened.promise;
  const address = socket.address();
  if (address === null || typeof address === "string") throw new Error("no worker TCP port");
  const closed = Promise.withResolvers<void>();
  socket.close((error) => (error ? closed.reject(error) : closed.resolve()));
  await closed.promise;
  return address.port;
}

async function main(): Promise<void> {
  if (!lower || !upper || !output)
    throw new Error("supply lower key, upper key and output directory");
  if (process.env.PLAYWRIGHT_BASE_URL || process.env.DISPATCH_E2E_REUSE_SERVERS === "1") {
    throw new Error("the stack pass requires a newly owned local harness");
  }
  const shared = stackValue(process.env, stackPassSharedInput);
  if (!shared) throw new Error("the owned stack supplies no stack-pass signing input");
  const signingKey = stackPassSigningKey(shared);
  const database = stackValue(process.env, "DATABASE_URL");
  if (!database) throw new Error("the harness stack supplies no DATABASE_URL");
  const refusal = databaseUrlRefusal(database);
  if (refusal) throw new Error(refusal);
  mkdirSync(output, { recursive: true });
  const dir = mkdtempSync(join(output, "stack-fixture-"));
  const supervisor = new Supervisor();
  const interrupt = () => supervisor.interrupt();
  process.once("SIGINT", interrupt);
  process.once("SIGTERM", interrupt);
  let bus: StackBus | undefined;
  let dispatch: PipedRunning | undefined;
  let busConnection: NatsConnection | undefined;
  const drains: Promise<void>[] = [];
  const record: Record<string, unknown> = { harness: baseUrl, lower, upper, repository };
  const stopDispatch = async () => {
    if (dispatch === undefined) return;
    const owned = dispatch;
    dispatch = undefined;
    // Signal the actual Dispatch PID, not a wrapper, group, name or listener port. held-port.py
    // execs the binary, so this is the PID that was recorded at start.
    owned.child.kill("SIGTERM");
    const force = setTimeout(() => owned.child.kill("SIGKILL"), 15_000);
    try {
      await owned.exited.catch((error: unknown) => {
        record.stop_error = String(error);
      });
      record.stopped_at = new Date().toISOString();
      record.exit_code = owned.child.exitCode;
      record.exit_signal = owned.child.signalCode;
    } finally {
      clearTimeout(force);
    }
  };
  try {
    const [githubBinary, workerBinary] = await Promise.all([
      binary("rank-window-github", daemon, "./cmd/rank-window-github"),
      binary("merge-window", envoy, "./cmd/merge-window"),
    ]);
    const serverBinary = process.env.DISPATCH_E2E_SERVER_BIN
      ? resolve(fileURLToPath(new URL("../", import.meta.url)), process.env.DISPATCH_E2E_SERVER_BIN)
      : join(envoy, "dispatch-e2e");
    accessSync(serverBinary, constants.X_OK);
    const home = join(dir, "home");
    mkdirSync(home);
    const gitEnv: NodeJS.ProcessEnv = {
      PATH: process.env.PATH,
      HOME: home,
      XDG_CONFIG_HOME: home,
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_ALLOW_PROTOCOL: "file",
      GIT_TERMINAL_PROMPT: "0",
      GIT_AUTHOR_NAME: "Delivery rank",
      GIT_AUTHOR_EMAIL: "rank@example.test",
      GIT_COMMITTER_NAME: "Delivery rank",
      GIT_COMMITTER_EMAIL: "rank@example.test",
    };
    const git = async (cwd: string, ...args: string[]) =>
      (await exec("git", args, { cwd, env: gitEnv })).stdout.trim();
    const originRoot = join(dir, "origin");
    const origin = join(originRoot, `${repository}.git`);
    const work = join(dir, "work");
    mkdirSync(join(originRoot, "acme"), { recursive: true });
    await git(dir, "init", "--bare", "--initial-branch=main", origin);
    await git(origin, "config", "uploadpack.allowFilter", "true");
    await git(origin, "config", "uploadpack.allowAnySHA1InWant", "true");
    await git(dir, "init", "--initial-branch=main", work);
    await git(work, "remote", "add", "origin", `file://${origin}`);
    const commit = async (name: string, file: string, content: string) => {
      writeFileSync(join(work, file), content);
      await git(work, "add", "-A");
      await git(work, "commit", "--quiet", "-m", name);
      const sha = await git(work, "rev-parse", "HEAD");
      await git(work, "push", "--quiet", "origin", `${sha}:refs/fixture/${sha}`);
      return sha;
    };
    const base = await commit("main: the widgets", "s.txt", "base\n");
    await git(work, "push", "--quiet", "origin", `${base}:refs/heads/main`);
    const lowerHead = await commit(`${lower}: lower layer`, "s.txt", "lower\n");
    const upperHead = await commit(`${upper}: upper layer`, "upper.txt", "upper\n");
    const approved = new Date().toISOString();
    const fixture = join(dir, "github.json");
    writeFileSync(
      fixture,
      JSON.stringify([
        {
          Repository: repository,
          Base: base,
          Pulls: [
            {
              Number: 1,
              Head: lowerHead,
              HeadRef: `legion/${lower}`,
              BaseRef: "main",
              Title: `${lower}: lower layer`,
              ApprovedAt: approved,
            },
            {
              Number: 2,
              Head: upperHead,
              HeadRef: `legion/${upper}`,
              BaseRef: `legion/${lower}`,
              Title: `${upper}: upper layer`,
              ApprovedAt: approved,
              Stack: { Number: 1, Trunk: "main" },
            },
          ],
        },
      ])
    );
    let githubURL: string | undefined;
    const github = supervisor.startPiped(
      "rank-window-github",
      [githubBinary, "--fixture", fixture],
      dir,
      gitEnv
    );
    drains.push(
      watchOutput(github, join(output, "rank-window-github.log"), (line) => {
        const match = /rank-window-github listening (http:\/\/127\.0\.0\.1:\d+)/.exec(line);
        if (match) githubURL = match[1];
      }).drained
    );
    await awaitFact({
      fact: "the shared Go GitHub fake reports its listener",
      read: async () => githubURL,
      holds: (url) => url !== undefined,
      show: String,
      intervalMs: 50,
      boundMs: 30_000,
      signal: supervisor.signal,
    });
    const workerURL = `http://127.0.0.1:${await unusedPort()}`;
    const worker = supervisor.startPiped("merge-window", [workerBinary], dir, {
      ...gitEnv,
      MERGE_WINDOW_LISTEN: new URL(workerURL).host,
      MERGE_WINDOW_GIT_DIR: join(dir, "worker-git"),
      MERGE_WINDOW_ORIGIN: `file://${originRoot}`,
      MERGE_WINDOW_PARALLEL: "2",
    });
    drains.push(watchOutput(worker, join(output, "merge-window.log"), () => {}).drained);
    await awaitFact({
      fact: "the real conflict worker answers its live endpoint",
      read: async () =>
        (await fetch(`${workerURL}/livez`, { signal: AbortSignal.timeout(2_000) })).status,
      holds: (status) => status === 200,
      show: String,
      intervalMs: 50,
      boundMs: 30_000,
      signal: supervisor.signal,
    });
    bus = await stackBus({ dir }).start(0, output, supervisor.signal);
    busConnection = await connect({ servers: bus.url });
    const kv = await busConnection.jetstream().views.kv("envoy_ci_state", { ttl: 3_600_000 });
    const codec = StringCodec();
    for (const [number, sha] of [
      [1, lowerHead],
      [2, upperHead],
    ] as const) {
      const now = Date.now();
      await kv.put(
        `acme.widgets.pr${number}.${sha}`,
        codec.encode(
          JSON.stringify({
            owner: "acme",
            repo: "widgets",
            number: String(number),
            sha,
            checks: {
              "ci-ok": {
                name: "ci-ok",
                check_run_id: 9000 + number,
                url: `https://github.com/${repository}/runs/${9000 + number}`,
                status: "completed",
                conclusion: "success",
                observed_at: new Date(now).toISOString(),
              },
            },
            suites: {},
            last_event_at: now,
            generation: 1,
            schema: 1,
            webhook: true,
            webhook_at: now,
          })
        )
      );
    }
    const { privateKey } = generateKeyPairSync("rsa", {
      modulusLength: 2048,
      privateKeyEncoding: { type: "pkcs1", format: "pem" },
      publicKeyEncoding: { type: "spki", format: "pem" },
    });
    // No inherited Dispatch, Envoy, NATS, Home or XDG configuration reaches this process.
    const env: NodeJS.ProcessEnv = {
      PATH: process.env.PATH,
      HOME: home,
      XDG_CONFIG_HOME: home,
      XDG_DATA_HOME: home,
      XDG_CACHE_HOME: home,
      TMPDIR: process.env.TMPDIR,
      DATABASE_URL: database,
      DISPATCH_AGENT_TOKEN: "e2e-token",
      DISPATCH_IDENTITY: "header:X-Dispatch-User",
      DISPATCH_IDENTITY_HEADER_TRUSTED: "1",
      DISPATCH_SIGNING_KEY: signingKey,
      DISPATCH_LISTEN_HOST: "127.0.0.1",
      DISPATCH_WEB_DIST: join(root, "packages/dispatch/web/dist"),
      DISPATCH_APP_CLIENT_ID: "Iv1.scratch",
      DISPATCH_APP_PEM_B64: Buffer.from(privateKey).toString("base64"),
      DISPATCH_GITHUB_API_BASE: githubURL,
      DISPATCH_MERGE_WINDOW_REPOS: repository,
      DISPATCH_MERGE_WINDOW_WORKER_URL: workerURL,
      NATS_URLS: bus.url,
      DISPATCH_TEST_HOOKS: "1",
      DISPATCH_TEST_EMBEDDER_OFF: "1",
    };
    // Measure before spawn: a pass can finish during startup, before the listening line.
    const startedAt = new Date().toISOString();
    record.started_at = startedAt;
    const child = spawn(
      "python3",
      [
        join(root, "scripts/e2e/lib/held-port.py"),
        "exec",
        "--fd-env",
        "DISPATCH_LISTEN_FD",
        "--env",
        "DISPATCH_PORT={port}",
        "--env",
        "DISPATCH_SERVER_URL=http://127.0.0.1:{port}",
        "--",
        serverBinary,
      ],
      { cwd: envoy, env, stdio: ["ignore", "pipe", "pipe"] }
    );
    const ended = Promise.withResolvers<number | null>();
    child.once("exit", ended.resolve);
    child.once("error", ended.reject);
    void ended.promise.catch(() => {});
    dispatch = { child, exited: ended.promise, name: "stack-pass Dispatch" };
    record.pid = child.pid;
    let childURL: string | undefined;
    let instance: string | undefined;
    const watched = watchOutput(dispatch, join(output, "stack-pass-dispatch.log"), (line) => {
      const listener = /msg="dispatch: listening" addr=(127\.0\.0\.1:\d+)/.exec(line);
      if (listener) childURL = `http://${listener[1]}`;
      const registration =
        /msg="dispatch: registered this server process" instance=([a-f0-9-]+)/.exec(line);
      if (registration) instance = registration[1];
    });
    drains.push(watched.drained);
    const sanitizedTail = () => {
      let tail = watched.tail.join("\n");
      for (const value of [
        shared,
        signingKey,
        privateKey,
        env.DISPATCH_APP_PEM_B64!,
        ...privateKey.split(/\r?\n/).filter((line) => line !== "" && !line.startsWith("-----")),
      ]) {
        tail = tail.replaceAll(value, "[redacted]");
      }
      return tail.replace(/\bdsession=[^;\s]+/g, "dsession=[redacted]");
    };
    const unexpectedExit = ended.promise.then(
      async (code): Promise<never> => {
        record.process_exit = { at: new Date().toISOString(), code, signal: child.signalCode };
        await watched.drained;
        throw new Error(
          `stack-pass Dispatch exited ${code ?? child.signalCode} before drain.\n${sanitizedTail()}`
        );
      },
      (error: unknown): never => {
        throw new Error(`stack-pass Dispatch could not start: ${String(error)}`);
      }
    );
    void unexpectedExit.catch(() => {});
    await Promise.race([
      awaitFact({
        fact: "the registered second Dispatch process reports its listener",
        read: async () => childURL !== undefined && instance !== undefined,
        holds: Boolean,
        show: String,
        intervalMs: 50,
        boundMs: 120_000,
        signal: supervisor.signal,
      }),
      unexpectedExit,
    ]);
    const headers: Record<string, string> = await userHeaders("bob");
    const read = async (origin = baseUrl, auth = headers) => {
      const response = await fetch(`${origin}/api/v2/delivery-rank`, {
        method: "POST",
        headers: { ...auth, "Content-Type": "application/json" },
        body: JSON.stringify({ issues: [lower, upper] }),
        signal: AbortSignal.timeout(5_000),
      });
      if (!response.ok) throw new Error(`rank read at ${origin} answered ${response.status}`);
      const answer = (await response.json()) as {
        order?: { issue: string }[];
        stack_lending?: { issue: string; lender: string; pass_at: string }[];
      };
      if (
        JSON.stringify(answer.order?.map((row) => row.issue).sort()) !==
        JSON.stringify([lower, upper].sort())
      ) {
        throw new Error(`rank read at ${origin} did not answer the exact requested keys`);
      }
      return { answer, status: response.status };
    };
    const { value: pass } = await Promise.race([
      awaitFact({
        fact: "this process's completed window pass stores w1's lending",
        read: () => read(),
        holds: ({ answer }) =>
          answer.stack_lending?.some(
            (row) =>
              row.issue === lower &&
              row.lender === upper &&
              compareTimestamps(row.pass_at, startedAt) >= 0 &&
              compareTimestamps(row.pass_at, new Date().toISOString()) <= 0
          ) === true,
        show: ({ answer }) => JSON.stringify(answer),
        intervalMs: 50,
        boundMs: 90_000,
        signal: supervisor.signal,
      }),
      unexpectedExit,
    ]);
    const answer = pass.answer;
    const lending = answer.stack_lending!.find(
      (row) =>
        row.issue === lower &&
        row.lender === upper &&
        compareTimestamps(row.pass_at, startedAt) >= 0
    )!;
    record.pass_at = lending.pass_at;
    record.lending = lending;
    record.pass_observed_at = new Date().toISOString();
    const verdicts = [];
    for (const head of [lowerHead, upperHead]) {
      const response = await fetch(
        `${githubURL}/repos/${repository}/commits/${head}/check-runs?filter=latest`
      );
      if (!response.ok) throw new Error(`fake GitHub run read answered ${response.status}`);
      const runs = (await response.json()) as {
        check_runs: { conclusion: string; completed_at: string }[];
      };
      if (runs.check_runs.length !== 1 || runs.check_runs[0]?.conclusion !== "success") {
        throw new Error(
          `the actual evaluator did not post a successful run at ${head}: ${JSON.stringify(runs)}`
        );
      }
      verdicts.push(runs.check_runs[0]);
    }
    record.verdicts = verdicts;
    // Serving starts only after registry admission (cmd/dispatch/registry.go). Prove both
    // protected paths still serve the intended reader while the child is live, before drain.
    const probe = async (origin: string, auth: Record<string, string>) => {
      const response = await fetch(`${origin}/auth/whoami`, {
        headers: auth,
        signal: AbortSignal.timeout(5_000),
      });
      if (!response.ok) throw new Error(`session probe at ${origin} answered ${response.status}`);
      const actor = (await response.json()) as { kind?: string; login?: string };
      if (actor.kind !== "user" || actor.login !== "bob") {
        throw new Error(`session probe at ${origin} did not identify bob as a user`);
      }
      const rank = await read(origin, auth);
      if (
        !rank.answer.stack_lending?.some(
          (row) => row.issue === lower && row.lender === upper && row.pass_at === lending.pass_at
        )
      ) {
        throw new Error(`rank probe at ${origin} did not return this process's stored pass`);
      }
      return {
        origin,
        session_status: response.status,
        kind: actor.kind,
        login: actor.login,
        rank_status: rank.status,
        issues: [lower, upper],
        pass_at: lending.pass_at,
      };
    };
    const [harnessProbe, bridgeProbe] = await Promise.race([
      Promise.all([probe(baseUrl, headers), probe(childURL!, { "X-Dispatch-User": "bob" })]),
      unexpectedExit,
    ]);
    if (child.exitCode !== null || child.signalCode !== null) await unexpectedExit;
    record.registrations = {
      checked_at: new Date().toISOString(),
      harness: harnessProbe,
      bridge: {
        ...bridgeProbe,
        instance,
        pid: child.pid,
        exit_code: child.exitCode,
        exit_signal: child.signalCode,
      },
    };
    await stopDispatch();
    const stable = await read();
    if (JSON.stringify(stable.answer.stack_lending) !== JSON.stringify(answer.stack_lending)) {
      throw new Error("stored lending changed while stopping the second Dispatch");
    }
    if (
      compareTimestamps(lending.pass_at, String(record.started_at)) < 0 ||
      compareTimestamps(lending.pass_at, String(record.stopped_at)) > 0 ||
      verdicts.some((run) => compareTimestamps(run.completed_at, lending.pass_at) > 0)
    ) {
      throw new Error("the actual pass time lies outside its process and evaluator-post bounds");
    }
  } finally {
    try {
      await stopDispatch();
      await supervisor.stop();
      await busConnection?.close();
      await bus?.stop();
      await Promise.all(drains);
    } finally {
      rmSync(dir, { recursive: true, force: true });
      process.removeListener("SIGINT", interrupt);
      process.removeListener("SIGTERM", interrupt);
      writeFileSync(join(output, "stack-pass.json"), JSON.stringify(record, null, 2));
    }
  }
}

await main();
