import { rmSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import sessionGrantFixture from "../../contracts/fixtures/session-grant.json";

const { TESTNATS_SERVER_2_10_29: native } = process.env;

const NATS_IMAGE_DIGEST =
  "ghcr.io/cybermonklabs/legion/ci@sha256:5498ba57b9471840be3d15b033a4eec554d1c02fa6c2cc0ca2d888637f6c6e2f";

const NATS_IMAGE_ENV = "LEGION_TEST_NATS_IMAGE";

const NATS_CONFIG_PATH = "/legion-test.conf";

function natsImage(): string {
  const loaded = process.env[NATS_IMAGE_ENV];
  if (!loaded) return NATS_IMAGE_DIGEST;
  const digest = NATS_IMAGE_DIGEST.slice(NATS_IMAGE_DIGEST.lastIndexOf(":") + 1);
  const want = `-${digest.slice(0, 8)}`;
  if (!loaded.endsWith(want)) {
    throw new Error(
      `${NATS_IMAGE_ENV} is ${loaded}, which does not end in ${want}, the start of NATS_IMAGE_DIGEST's digest: the target loads another image than ${NATS_IMAGE_DIGEST}`
    );
  }
  return loaded;
}

const NATS_AUTH_TIMEOUT_SECONDS = 30;

export interface NatsServer {
  readonly name: string;
  readonly url: string;
  start(deadline: number): Promise<void>;
  stop(deadline: number): Promise<void>;
  waitForLog(what: string, matches: (line: string) => boolean, signal: AbortSignal): Promise<void>;
}

export function sessionGrantConfig(options: {
  readonly sessionID: string;
  readonly sessionKey: string;
  readonly requesterKey: string;
}): string {
  const { sessionID, sessionKey, requesterKey } = options;
  const placeholder = sessionGrantFixture.session_id;
  const list = (subjects: readonly string[]) =>
    subjects
      .map((subject) =>
        JSON.stringify(
          subject
            .split(".")
            .map((token) => (token === placeholder ? sessionID : token))
            .join(".")
        )
      )
      .join(", ");
  const fixture: {
    readonly publish: readonly string[];
    readonly subscribe: readonly string[];
    readonly publish_deny?: readonly string[];
    readonly subscribe_deny?: readonly string[];
  } = sessionGrantFixture;
  const rules = (allow: readonly string[], deny: readonly string[] | undefined) =>
    deny === undefined || deny.length === 0
      ? `{ allow: [${list(allow)}] }`
      : `{ allow: [${list(allow)}], deny: [${list(deny)}] }`;
  const publish = rules(fixture.publish, fixture.publish_deny);
  const subscribe = rules(fixture.subscribe, fixture.subscribe_deny);
  return `jetstream {}
authorization {
  timeout: ${NATS_AUTH_TIMEOUT_SECONDS}
  users = [
    { nkey: ${JSON.stringify(requesterKey)} }
    { nkey: ${JSON.stringify(sessionKey)}, permissions: { publish: ${publish}, subscribe: ${subscribe} } }
  ]
}
`;
}

const TOKEN_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";

export function sessionReplySubject(inbox: string, sessionID: string): string {
  const token = Array.from(
    crypto.getRandomValues(new Uint8Array(26)),
    (byte) => TOKEN_ALPHABET[byte % TOKEN_ALPHABET.length]
  ).join("");
  return `${inbox}.${sessionID}.${token}`;
}

async function docker(
  deadline: number,
  whose: string,
  ...args: string[]
): Promise<{ stdout: string; stderr: string }> {
  const run = Bun.spawn(["docker", ...args], {
    stdout: "pipe",
    stderr: "pipe",
    timeout: Math.max(1, Math.ceil(deadline - performance.now())),
    killSignal: "SIGKILL",
  });
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(run.stdout).text(),
    new Response(run.stderr).text(),
    run.exited,
  ]);
  if (run.signalCode !== null) {
    throw new Error(`docker ${args.join(" ")} had not returned when ${whose} time ran out`);
  }
  if (exitCode !== 0) {
    throw new Error(`docker ${args.join(" ")} exited ${exitCode}: ${stderr.trim()}`);
  }
  return { stdout: stdout.trim(), stderr: stderr.trim() };
}

function reason(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export function useNatsServerDirectory(): string {
  return temporaryDirectory("nats-server");
}

function readNatsLog(
  name: string,
  output: ReadableStream<Uint8Array>,
  onLine: (line: string) => void
) {
  const ready = Promise.withResolvers<string>();
  const decoder = new TextDecoder();
  let starting: string | undefined = "";
  let partial = "";
  const drained = (async () => {
    for await (const bytes of output) {
      const text = decoder.decode(bytes, { stream: true });
      if (starting !== undefined) {
        starting += text;
        if (starting.includes("Server is ready")) {
          ready.resolve(starting);
          starting = undefined;
        }
      }
      const lines = (partial + text).split("\n");
      partial = lines.pop() ?? "";
      for (const line of lines) onLine(line);
    }
    partial += decoder.decode();
    if (partial !== "") onLine(partial);
    if (starting !== undefined) {
      ready.reject(new Error(`NATS ${name} did not become ready: ${starting}`));
    }
  })();
  void drained.catch(ready.reject);
  return { drained, ready: ready.promise };
}

async function beforeNatsDeadline(name: string, ready: Promise<string>, deadline: number) {
  const expired = Promise.withResolvers<never>();
  const timer = setTimeout(
    () => expired.reject(new Error(`NATS ${name} did not become ready before its deadline`)),
    Math.max(1, Math.ceil(deadline - performance.now()))
  );
  try {
    return await Promise.race([ready, expired.promise]);
  } finally {
    clearTimeout(timer);
  }
}

const HOOK_ROOM_MS = native === undefined ? 10_000 : 2_000;

export function natsHookDeadline(hookMs: number): number {
  return performance.now() + hookMs - HOOK_ROOM_MS;
}

export const NATS_START_HOOK_MS = native === undefined ? 510_000 : 12_000;

const NATS_REMOVAL_MS = native === undefined ? 270_000 : 3_000;

const NATS_CLIENTS_READ_MS = native === undefined ? 30_000 : 5_000;

export const NATS_STOP_HOOK_MS = NATS_CLIENTS_READ_MS + NATS_REMOVAL_MS + HOOK_ROOM_MS;

async function connectedClients(monitor: string, window: AbortSignal): Promise<string[]> {
  let last: string[] | undefined;
  for (;;) {
    let open: string[];
    try {
      const response = await fetch(`http://${monitor}/connz`, { signal: window });
      if (!response.ok) throw new Error(`http://${monitor}/connz answered ${response.status}`);
      const connz = (await response.json()) as { connections?: { cid: number; name?: string }[] };
      open = (connz.connections ?? []).map((c) => c.name || `connection ${c.cid}`);
    } catch (error) {
      if (last !== undefined && window.aborted) return last;
      throw error;
    }
    if (open.length === 0 || window.aborted) return open;
    last = open;
    await Bun.sleep(100);
  }
}

function boundAddress(name: string, log: string, line: string, host: string): string {
  const literal = line.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const bound = new RegExp(`${literal} (\\S+):(\\d+)$`, "m").exec(log);
  if (bound === null || bound[1] !== host) {
    throw new Error(
      `NATS container ${name}: its log names no port on ${host} after "${line}": ${log}`
    );
  }
  return `${host}:${bound[2]}`;
}

export function natsServer(directory: string, nkeyUser?: string): NatsServer {
  return natsServerWithConfig(
    directory,
    nkeyUser === undefined
      ? "jetstream {}\n"
      : `jetstream {}\nauthorization {\n  timeout: ${NATS_AUTH_TIMEOUT_SECONDS}\n  users = [ { nkey: ${JSON.stringify(nkeyUser)} } ]\n}\n`
  );
}

export function natsServerWithConfig(directory: string, configuration: string): NatsServer {
  const name = `legion-nats-test-${crypto.randomUUID()}`;
  const config = path.join(directory, `${name}.conf`);
  const host = loopbackHost();
  const store = path.join(directory, `${name}-store`);
  let processUnderTest: Bun.Subprocess | undefined;
  let url: string | undefined;
  let monitor: string | undefined;
  let processLog: Promise<void> | undefined;
  let dockerLog: Bun.Subprocess | undefined;
  const listeners = new Set<(line: string) => void>();
  const onLine = (line: string) => {
    for (const listen of listeners) listen(line);
  };
  return {
    name,
    get url() {
      if (url === undefined) throw new Error(`NATS container ${name} has not started`);
      return url;
    },
    async start(deadline) {
      writeFileSync(config, configuration, { mode: 0o644 });
      let log: string;
      if (native) {
        const child = Bun.spawn(
          [native, "-c", config, "-a", host, "-p", "-1", "-m", "-1", "-sd", store],
          { stdout: "ignore", stderr: "pipe" }
        );
        processUnderTest = child;
        const output = readNatsLog(name, child.stderr, onLine);
        processLog = output.drained;
        log = await beforeNatsDeadline(name, output.ready, deadline);
      } else {
        await docker(
          deadline,
          "the start's",
          "create",
          "--rm",
          "--name",
          name,
          "--cpus",
          "1",
          "--memory",
          "512m",
          "--network",
          "host",
          natsImage(),
          "-c",
          NATS_CONFIG_PATH,
          "-a",
          host,
          "-p",
          "-1",
          "-m",
          "-1"
        ).catch((error: unknown) => {
          throw new Error(`NATS container ${name}: its docker create failed: ${reason(error)}`);
        });
        await docker(deadline, "the start's", "cp", config, `${name}:${NATS_CONFIG_PATH}`).catch(
          (error: unknown) => {
            throw new Error(
              `NATS container ${name}: its docker cp of the configuration failed: ${reason(error)}`
            );
          }
        );
        await docker(deadline, "the start's", "start", name).catch((error: unknown) => {
          throw new Error(`NATS container ${name}: its docker start failed: ${reason(error)}`);
        });
        const logs = Bun.spawn(["docker", "logs", "--follow", name], {
          stdout: "ignore",
          stderr: "pipe",
        });
        dockerLog = logs;
        const output = readNatsLog(name, logs.stderr, onLine);
        processLog = output.drained;
        log = await beforeNatsDeadline(name, output.ready, deadline);
      }
      const client = boundAddress(name, log, "Listening for client connections on", host);
      const bound = boundAddress(name, log, "Starting http monitor on", host);
      const varz = await fetch(`http://${bound}/varz`, {
        signal: AbortSignal.timeout(Math.max(1, Math.ceil(deadline - performance.now()))),
      }).catch((error: unknown) => {
        throw new Error(
          `NATS container ${name}: its server's monitor at ${bound} could not be reached from this process (${reason(error)}): ` +
            "the container runs on its Docker daemon's network (--network host), so the test must run in that network namespace, " +
            "as with CI's test Docker or a rootful Docker on this Linux machine"
        );
      });
      await varz.body?.cancel();
      if (!varz.ok)
        throw new Error(`NATS container ${name}: http://${bound}/varz answered ${varz.status}`);
      url = `nats://${client}`;
      monitor = bound;
    },
    async stop(deadline) {
      const clients =
        monitor === undefined
          ? []
          : await connectedClients(
              monitor,
              AbortSignal.timeout(
                Math.max(1, Math.ceil(deadline - NATS_REMOVAL_MS - performance.now()))
              )
            ).catch(
              (error: unknown) => new Error(`its clients could not be read: ${reason(error)}`)
            );
      monitor = undefined;
      try {
        if (native) {
          if (processUnderTest) {
            processUnderTest.kill("SIGKILL");
            await processUnderTest.exited;
            processUnderTest = undefined;
          }
        } else {
          await docker(deadline, "the removal's", "rm", "-f", "-v", name);
        }
      } catch (error) {
        throw new Error(`NATS container ${name}: its docker rm failed: ${reason(error)}`);
      } finally {
        if (dockerLog !== undefined) {
          if (dockerLog.exitCode === null && dockerLog.signalCode === null) {
            dockerLog.kill("SIGKILL");
          }
          await dockerLog.exited;
          dockerLog = undefined;
        }
        rmSync(config, { force: true });
        if (native) {
          rmSync(store, { recursive: true, force: true });
        }
        await processLog;
        processLog = undefined;
      }
      if (clients instanceof Error) throw new Error(`NATS container ${name}: ${clients.message}`);
      if (clients.length > 0) {
        throw new Error(
          `NATS container ${name}: the NATS server at ${url} still had ${clients.length} client(s) connected when its test stopped it (${clients.join(", ")}): ` +
            "a client left open keeps reconnecting to that address after the container is gone, and the kernel can give " +
            "that port to another listener there; close every client before stopping its server"
        );
      }
    },
    async waitForLog(what, matches, signal) {
      signal.throwIfAborted();
      if (processLog === undefined) throw new Error(`NATS ${name}'s log has not started`);
      const matched = Promise.withResolvers<void>();
      const listen = (line: string) => {
        try {
          if (matches(line)) matched.resolve();
        } catch (error) {
          matched.reject(error);
        }
      };
      const abort = () => matched.reject(signal.reason);
      listeners.add(listen);
      signal.addEventListener("abort", abort, { once: true });
      try {
        await Promise.race([
          matched.promise,
          processLog.then(() => {
            throw new Error(`NATS ${name}'s log closed before ${what}`);
          }),
        ]);
      } finally {
        signal.removeEventListener("abort", abort);
        listeners.delete(listen);
      }
    },
  };
}
