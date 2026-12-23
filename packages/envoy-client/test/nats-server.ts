import { closeSync, openSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import sessionGrantFixture from "../../contracts/fixtures/session-grant.json";

/**
 * The NATS server image the tests run. A test-arm64 leg of ci.yaml pulls it before its tests (its
 * step "Pull the test container images" names it); where nothing pulled it, the start's
 * `docker create` pulls it, within the start's deadline.
 * ghcr.io/cybermonklabs/legion/ci, the copy of nats:2.10 (.github/ci-images.yaml).
 */
const NATS_IMAGE_DIGEST =
  "ghcr.io/cybermonklabs/legion/ci@sha256:5498ba57b9471840be3d15b033a4eec554d1c02fa6c2cc0ca2d888637f6c6e2f";

/**
 * The tag a requires-docker Bazel target's Docker holds the image under: a loaded tarball records
 * no registry digest, so {@link NATS_IMAGE_DIGEST} would make that Docker pull, which it cannot.
 */
const NATS_IMAGE_ENV = "LEGION_TEST_NATS_IMAGE";

/**
 * `start` copies the configuration in with `docker cp` rather than a bind mount: the daemon
 * resolves a mount's source on its own host, where a sandboxed test's TMPDIR is not.
 */
const NATS_CONFIG_PATH = "/legion-test.conf";

/**
 * A loaded tag ends in the first eight hex of its row's digest (bazel/images/tags.bzl). One that
 * does not end in {@link NATS_IMAGE_DIGEST}'s means the target loads another image than the digest,
 * so its cached pass says nothing of the image the other packages' runs of this helper start.
 */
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

/**
 * How long the test server waits for a client's authentication, in seconds: a hang guard, which
 * decides no verdict, since no row using these configurations asserts it. nats-server's 2 s
 * default refused a client under CPU load before the reply-grant scenario began. Under the
 * calibrated load (the 96 rung: Job infra-6556-t2-au-5qv7h of the cluster's `builds` namespace,
 * two CPUs, 8 GiB, 109 busy loops, row A 38.4 s, at 1d69eeb2, with the native nats-server
 * v2.10.29 in the image's place), a connect to the reply-grant row's server as its session or its
 * requester user, from the dial to the server's answer to the client's CONNECT, took at most
 * 4 769.13 ms over 600 connects. 30 s is 6.29 times that.
 */
const NATS_AUTH_TIMEOUT_SECONDS = 30;

/**
 * A NATS server container of its own, uniquely named, with JetStream. A test file makes it at
 * the scope that uses it, starts it in a `beforeAll` and stops it in an `afterAll`, so a start
 * that fails leaves whatever it got to for the `afterAll` to remove, rather than spending its
 * own hook's time on the removal. Each docker call either one makes is bounded by the deadline
 * its hook hands it ({@link natsHookDeadline}): no fixed span of this module decides how long the
 * Docker daemon may take.
 */
export interface NatsServer {
  /** The container's name, which every error of `start` and `stop` names. */
  readonly name: string;
  /** The server's client URL, `nats://<address>:<port>`, on the server's own loopback address. It
   *  throws until `start` has read both of the server's ports from its log and reached its monitor. */
  readonly url: string;
  /**
   * Writes the server's configuration file, runs the container, waits until the server logs that
   * it is ready, and reads its client and monitor ports. Each docker call is killed at `deadline`
   * (a `performance.now()` reading); a start that fails throws naming the container and the step it
   * was in, with the error it wraps, which says whether docker failed or the time ran out.
   */
  start(deadline: number): Promise<void>;
  /**
   * Reads the server's own clients (its monitor's /connz) until none is left, then removes the
   * container with its volume and the configuration file, whatever `start` got to. The read ends
   * {@link NATS_REMOVAL_MS} before `deadline`, so the removal keeps its own bound, and the removal
   * is killed at `deadline`. A removal that exits non-zero, with what docker printed, or is killed
   * throws naming the container. After the removal, a stop whose server still had a client when
   * the read ended throws naming the container and each client: a client a test left open would
   * keep reconnecting to the server's address after the container is gone, and the kernel can give
   * that port to another listener there. Every client a test opens is closed before its server
   * stops.
   *
   * If the first monitor response cannot be read, cleanup still runs before the stop throws.
   * Once the first stop's read settles, it retires the monitor address before removal can release
   * its port. Later stops still remove the container by its unique name and the configuration
   * file, without reading the retired address. A removal error takes precedence over a read or
   * leak error.
   */
  stop(deadline: number): Promise<void>;
  /**
   * The server's own log so far (nats-server writes it to stderr), where it names every publish
   * it refused: `Publish Violation`, then the subject. The `docker logs` call is killed at
   * `deadline` (a `performance.now()` reading), and one that fails throws naming the container.
   */
  log(deadline: number): Promise<string>;
}

/**
 * The authorization of a server whose one requester may do anything, as the listener and Dispatch
 * may, and whose session user holds the grant the NATS auth service gives one session. That grant
 * is `natsgrant.Session` itself: packages/envoy/natsgrant's TestTheSessionGrantFixtureIsNatsgrantSession
 * writes it to packages/contracts/fixtures/session-grant.json for a placeholder id and fails when
 * the two drift, and this reads the fixture with the placeholder swapped, token by token, for
 * `sessionID`. Each user is the nkey whose public key is named. A row's requester asks the
 * session on a reply subject {@link sessionReplySubject} makes, and the session answers on
 * whatever reply subject it is handed.
 */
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
  // The fixture writes a deny list only where natsgrant.Session sets one.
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

/** The 32 letters and digits of Go's crypto/rand.Text, which the listener's and Dispatch's
 *  reply tokens are written in. */
const TOKEN_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";

/**
 * A reply subject a listener or Dispatch asks session `sessionID` on: `inbox`, then the session's
 * id, then 26 random characters, as `bus.SessionReplySubject` makes it.
 */
export function sessionReplySubject(inbox: string, sessionID: string): string {
  const token = Array.from(
    crypto.getRandomValues(new Uint8Array(26)),
    (byte) => TOKEN_ALPHABET[byte % TOKEN_ALPHABET.length]
  ).join("");
  return `${inbox}.${sessionID}.${token}`;
}

/** Runs `docker args…` and returns its stdout and stderr, trimmed. It throws on a non-zero exit,
 *  naming the exit and what docker printed on stderr, and kills the call once `deadline` (a
 *  `performance.now()` reading) has passed, naming what it ran and that `whose` time ran out. */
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

/** What a failed step's error says, for the message that wraps it. */
function reason(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/**
 * Reserves the directory the servers of one test file keep their configuration files in, and
 * returns its path.
 *
 * Every test file that starts a server calls this once, at its own module scope, as
 * `const serverDirectory = useNatsServerDirectory()`, and hands the path to
 * {@link natsServer}. One directory holds every server of the file: each writes a file named
 * after its own container, so two servers started at once do not meet.
 *
 * The call cannot live in this module's body: `temporaryDirectory` registers the `beforeAll`
 * that makes the directory and the `afterAll` that removes it where it is called, and Bun
 * evaluates an imported module once per process, so a hook here would take the scope of
 * whichever test file imported this one first. Module scope rather than the `describe` body
 * that starts the servers, because Bun runs a scope's `afterAll` hooks in the order they were
 * registered, and each server keeps its configuration file there until its `stop` removes it.
 */
export function useNatsServerDirectory(): string {
  return temporaryDirectory("nats-server");
}

/**
 * The room a hook keeps after its docker calls' deadline, for its own steps and for a call killed
 * at the deadline to return and throw, so that a call that runs out fails by its own message
 * rather than as the hook's timeout.
 */
const HOOK_ROOM_MS = 10_000;

/**
 * The deadline, a `performance.now()` reading, of the docker calls of a hook whose bound is
 * `hookMs`, read as the hook starts: the hook's own bound, less its room. The calls take all the
 * rest of it, so a slow call spends the hook's bound and one that runs out fails naming itself.
 */
export function natsHookDeadline(hookMs: number): number {
  return performance.now() + hookMs - HOOK_ROOM_MS;
}

/**
 * The bound of a hook that starts a file's servers, side by side, and the starts' only bound. It
 * is a hang guard, which no correct start comes near: on the shared development machine on
 * 2026-11-21, at a one-minute load of 1,531 to 1,620, `docker run -d` of this image took 113.4 s,
 * 81.5 s and 6.3 s, and each server was ready at the first `docker logs` after it (0.12 s to
 * 0.16 s later), so the time is the Docker daemon's, not the server's. A start has 500 s of it,
 * 4.4 times the slowest.
 */
export const NATS_START_HOOK_MS = 510_000;

/**
 * The bound of a removal: a hang guard. `docker rm -f -v` took 133.1 s, 26.1 s and 8.9 s after
 * those same three starts, and a removal has 270 s, twice the slowest.
 */
const NATS_REMOVAL_MS = 270_000;

/**
 * The bound of a stop's read of the server's clients, a hang guard that no correct close comes
 * near. A client a test closed leaves the server's /connz as soon as the server reads its close;
 * one left open never does, so the read runs to this bound and the stop fails naming it. On the
 * shared development machine, at a one-minute load of 1,091 to 1,114, 600 clients
 * of this image's server, each closed as a test closes it, left its /connz 0.3 ms after the close
 * returned at the median and 10.8 ms at the slowest; the read has 30 s, over 2,700 times that.
 */
const NATS_CLIENTS_READ_MS = 30_000;

/**
 * The bound of a hook that stops a file's servers, side by side, and the stops' only bound: the
 * read of each server's clients, then its removal, then the hook's room.
 */
export const NATS_STOP_HOOK_MS = NATS_CLIENTS_READ_MS + NATS_REMOVAL_MS + HOOK_ROOM_MS;

/**
 * The names of the clients still connected to the server whose monitor is at `monitor`
 * (`host:port`), read from its /connz once none is left or once `window` aborts. A client's close
 * is asynchronous, so one closed a moment ago can still be counted: the read polls the server's own
 * count, which no fake clock advances, until none is left or the window ends. A client with no name
 * is named by its connection id. `stop` passes a window that ends {@link NATS_REMOVAL_MS} before its
 * deadline.
 *
 * Each poll's request is cut when `window` aborts. A poll the window cuts after an earlier poll
 * answered gives that earlier answer, so a client left open is named rather than lost to "could not
 * be read"; a first poll that fails throws.
 */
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

/**
 * The `host:port` that container `name`'s server logged after `line` in `log`, as nats-server
 * names each port it binds ("Listening for client connections on 127.9.8.7:44149", "Starting
 * http monitor on 127.9.8.7:40495"). `line` is literal text: it is escaped before it goes into the
 * pattern, as packages/cipher-client/src/refusal-text.ts escapes a Go format's words. It throws
 * naming the container and the line when the log holds no such line, or names an address other
 * than `host`, the one the start gave the server.
 */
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

/**
 * A NATS server container, not started, whose only user is the nkey user `nkeyUser` when given;
 * otherwise it asks for no credential.
 *
 * `directory` is the one the caller reserved with {@link useNatsServerDirectory}; `start` writes
 * the server's configuration file there, and `stop` removes that file.
 */
export function natsServer(directory: string, nkeyUser?: string): NatsServer {
  return natsServerWithConfig(
    directory,
    nkeyUser === undefined
      ? "jetstream {}\n"
      : `jetstream {}\nauthorization {\n  timeout: ${NATS_AUTH_TIMEOUT_SECONDS}\n  users = [ { nkey: ${JSON.stringify(nkeyUser)} } ]\n}\n`
  );
}

/**
 * A NATS server container as {@link natsServer} makes, whose whole configuration is
 * `configuration`: a row that needs users with grants of their own writes their `authorization`
 * block.
 *
 * The container runs on the network of the machine its Docker daemon runs on (`--network host`),
 * and nats-server binds its client and monitor ports itself, on a loopback address of the
 * server's own ({@link loopbackHost}) and on a port the kernel chooses there (`-p -1`, `-m -1`); the
 * start reads both from the server's log. The kernel never gives out a port another socket holds.
 * A port Docker publishes (`-p 127.0.0.1::4222`) is one Docker picks from its own record of what
 * it has published, not every port the machine's other processes hold, so a publish could fail
 * "failed to listen on TCP socket: address already in use" when another test or program held that
 * port: train run 50563199863 failed //packages/envoy-client:bun_test that way. So `configuration`
 * opens no other listener (cluster, leafnodes, websocket): on that network it would be the
 * machine's port. And the test must run in the network namespace of the daemon, which the start
 * checks: CI's test Docker (bazel/sh/defs.bzl), whose rules let a test reach the loopback ports of
 * the local port range, where the kernel binds a port-0 listener
 * (.github/actions/setup-bazel/test-docker.sh), the job's own Docker, or a rootful Docker on the
 * same Linux machine. A rootless Docker or Docker Desktop runs its containers on a network of its
 * own.
 */
export function natsServerWithConfig(directory: string, configuration: string): NatsServer {
  const native = process.env["TESTNATS_SERVER_2_10_29"];
  if (native) return nativeServerWithConfig(native, directory, configuration);
  const name = `legion-nats-test-${crypto.randomUUID()}`;
  const config = path.join(directory, `${name}.conf`);
  const host = loopbackHost();
  let url: string | undefined;
  // The server's monitor, `host:port`, which the first `stop` reads its clients from; set once
  // `start` read it. That stop retires it as soon as its read has ended, before its removal can
  // release the port to another server, so a later stop reads no retired address.
  let monitor: string | undefined;
  return {
    name,
    get url() {
      if (url === undefined) throw new Error(`NATS container ${name} has not started`);
      return url;
    },
    async start(deadline) {
      writeFileSync(config, configuration, { mode: 0o644 });
      // Each step's failure names the container and the step; the error it wraps says whether
      // the step's docker call failed or the start's time ran out. A container a later step
      // fails on is left for `stop`, whose removal takes a created container too.
      await docker(
        deadline,
        "the start's",
        "create",
        // A container that dies on its own is gone with it, so the readiness loop's `docker logs`
        // fails at once instead of spinning to its deadline (docs/testing/bun-tests.md).
        "--rm",
        "--name",
        name,
        // Capped, as every container the repository's tests start is on a shared host: a test
        // server holds a few small streams.
        "--cpus",
        "1",
        "--memory",
        "512m",
        // The machine's own network, so the ports below are the kernel's choice where the test
        // dials them, not a publish of Docker's.
        "--network",
        "host",
        natsImage(),
        "-c",
        NATS_CONFIG_PATH,
        // The server's own address, and a port the kernel chooses there for its clients and one
        // for its monitor, which `stop` reads. The monitor binds the same address unless the
        // configuration names an `http` host, which `boundAddress` refuses.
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
      // nats-server logs to stderr: the two ports it bound, then that it is ready.
      let log: string;
      for (let logs = 1; ; logs += 1) {
        const read = await docker(deadline, "the start's", "logs", name).catch((error: unknown) => {
          throw new Error(
            `NATS container ${name} was not ready after ${logs} reads of its logs: ${reason(error)}`
          );
        });
        if (read.stderr.includes("Server is ready")) {
          log = read.stderr;
          break;
        }
        await Bun.sleep(100);
      }
      const client = boundAddress(name, log, "Listening for client connections on", host);
      const bound = boundAddress(name, log, "Starting http monitor on", host);
      // The server listens where the daemon runs it, so a process on another network (a rootless
      // Docker's, Docker Desktop's machine) fails here, naming why, rather than in each row.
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
      // The read ends before the removal's own bound, and the removal runs whatever the read gave.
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
      // The read has ended; the removal below can release the monitor's port.
      monitor = undefined;
      try {
        // With -v, so the removal takes any anonymous volume of the container with it. With -f, a
        // container that is not there, one a start never made or `--rm` already removed, is no
        // error: docker exits 0 for it.
        await docker(deadline, "the removal's", "rm", "-f", "-v", name);
      } catch (error) {
        throw new Error(`NATS container ${name}: its docker rm failed: ${reason(error)}`);
      } finally {
        rmSync(config, { force: true });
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
