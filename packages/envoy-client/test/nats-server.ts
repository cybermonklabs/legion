import { closeSync, openSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import sessionGrantFixture from "../../contracts/fixtures/session-grant.json";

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
  log(deadline: number): Promise<string>;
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

const HOOK_ROOM_MS = 10_000;

export function natsHookDeadline(hookMs: number): number {
  return performance.now() + hookMs - HOOK_ROOM_MS;
}

export const NATS_START_HOOK_MS = 510_000;

const NATS_REMOVAL_MS = 270_000;

const NATS_CLIENTS_READ_MS = 30_000;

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
  const native = process.env["TESTNATS_SERVER_2_10_29"];
  if (native) return nativeServerWithConfig(native, directory, configuration);
  const name = `legion-nats-test-${crypto.randomUUID()}`;
  const config = path.join(directory, `${name}.conf`);
  const host = loopbackHost();
  const native = process.env["TESTNATS_SERVER_2_10_29"];
  const journal = path.join(directory, `${name}.log`);
  const store = path.join(directory, `${name}-store`);
  let processUnderTest: Bun.Subprocess | undefined;
  let url: string | undefined;
  let monitor: string | undefined;
  return {
    name,
    get url() {
      if (url === undefined) throw new Error(`NATS container ${name} has not started`);
      return url;
    },
    async start(deadline) {
      writeFileSync(config, configuration, { mode: 0o644 });
      if (native) {
        const fd = openSync(journal, "w");
        try {
          processUnderTest = Bun.spawn(
            [native, "-c", config, "-a", host, "-p", "-1", "-m", "-1", "-sd", store],
            { stdout: fd, stderr: fd }
          );
        } finally {
          closeSync(fd);
        }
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
      }
      // nats-server logs to stderr: the two ports it bound, then that it is ready.
      let log: string;
      for (let logs = 1; ; logs += 1) {
        log = native
          ? readFileSync(journal, "utf-8")
          : (
              await docker(deadline, "the start's", "logs", name).catch((error: unknown) => {
                throw new Error(
                  `NATS container ${name} was not ready after ${logs} reads of its logs: ${reason(error)}`
                );
              })
            ).stderr;
        if (log.includes("Server is ready")) break;
        if (native && (processUnderTest?.exitCode !== null || performance.now() >= deadline)) {
          throw new Error(`NATS process ${name} did not become ready: ${log}`);
        }
        await Bun.sleep(100);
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
        // With -v, so the removal takes any anonymous volume of the container with it. With -f, a
        // container that is not there, one a start never made or `--rm` already removed, is no
        // error: docker exits 0 for it.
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
        rmSync(config, { force: true });
        if (native) {
          rmSync(store, { recursive: true, force: true });
          rmSync(journal, { force: true });
        }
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
    async log(deadline) {
      if (native) return readFileSync(journal, "utf-8");
      // `docker logs` splits the container's output into the two streams it was written to.
      const { stdout, stderr } = await docker(deadline, "the log read's", "logs", name).catch(
        (error: unknown) => {
          throw new Error(`NATS container ${name}: its docker logs failed: ${reason(error)}`);
        }
      );
      return `${stdout}\n${stderr}`;
    },
  };
}

function nativeServerWithConfig(
  binary: string,
  directory: string,
  configuration: string
): NatsServer {
  const name = `legion-nats-test-${crypto.randomUUID()}`;
  const config = path.join(directory, `${name}.conf`);
  const journal = path.join(directory, `${name}.log`);
  const store = path.join(directory, `${name}-store`);
  const host = loopbackHost();
  let server: Bun.Subprocess | undefined;
  let url: string | undefined;
  let monitor: string | undefined;
  return {
    name,
    get url() {
      if (url === undefined) throw new Error(`NATS server ${name} has not started`);
      return url;
    },
    async start(deadline) {
      writeFileSync(config, configuration, { mode: 0o644 });
      const fd = openSync(journal, "w");
      try {
        server = Bun.spawn(
          [binary, "-c", config, "-a", host, "-p", "-1", "-m", "-1", "-sd", store],
          { stdout: fd, stderr: fd }
        );
      } finally {
        closeSync(fd);
      }
      let log = readFileSync(journal, "utf8");
      while (!log.includes("Server is ready")) {
        if (server.exitCode !== null || performance.now() >= deadline) {
          throw new Error(`NATS server ${name} did not become ready: ${log}`);
        }
        await Bun.sleep(50);
        log = readFileSync(journal, "utf8");
      }
      url = `nats://${boundAddress(name, log, "Listening for client connections on", host)}`;
      monitor = boundAddress(name, log, "Starting http monitor on", host);
    },
    async stop(deadline) {
      const clients =
        monitor === undefined
          ? []
          : await connectedClients(
              monitor,
              AbortSignal.timeout(Math.max(1, Math.ceil(deadline - performance.now())))
            ).catch(
              (error: unknown) => new Error(`its clients could not be read: ${reason(error)}`)
            );
      monitor = undefined;
      server?.kill("SIGKILL");
      await server?.exited;
      server = undefined;
      rmSync(config, { force: true });
      rmSync(store, { recursive: true, force: true });
      rmSync(journal, { force: true });
      if (clients instanceof Error) throw new Error(`NATS server ${name}: ${clients.message}`);
      if (clients.length > 0) {
        throw new Error(
          `NATS server ${name} at ${url} still had ${clients.length} client(s) connected when its test stopped it (${clients.join(", ")})`
        );
      }
    },
    async log() {
      return readFileSync(journal, "utf8");
    },
  };
}
