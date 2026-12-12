import { createHash } from "node:crypto";
import {
  appendFileSync,
  closeSync,
  existsSync,
  mkdirSync,
  openSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Subprocess } from "bun";
import sessionGrantFixture from "../../contracts/fixtures/session-grant.json";
import { awaitReady, natsdAddresses } from "./envoy-stack";

/**
 * How long the test server waits for a client's authentication, in seconds: a hang guard, which
 * decides no verdict, since no row using these configurations asserts it. nats-server's 2 s
 * default refused a client under CPU load before the reply-grant scenario began. Under the
 * calibrated load (the 96 rung: Job infra-6556-t2-au-5qv7h of the cluster's `builds` namespace,
 * two CPUs, 8 GiB, 109 busy loops, row A 38.4 s, at 1d69eeb2, using native nats-server
 * v2.10.29), a connect to the reply-grant row's server as its session or its requester
 * user, from the dial to the server's answer to the client's CONNECT, took at most
 * 4 769.13 ms over 600 connects. 30 s is 6.29 times that.
 */
const NATS_AUTH_TIMEOUT_SECONDS = 30;

/**
 * A native NATS server of its own, with JetStream and private state. A test file makes it at
 * the scope that uses it, starts it in a `beforeAll` and stops it in an `afterAll`. A failed
 * start leaves its partial state and exact child for `stop` to remove in the teardown hook.
 */
export interface NatsServer {
  /** The instance's unique name, which every start, stop and log error names. */
  readonly name: string;
  /** The actual claimed loopback client URL. Throws until startup reads both native endpoints. */
  readonly url: string;
  /**
   * Resolves the declared executable, writes this instance's configuration, and waits for natsd
   * to report both endpoints and readiness, bounded by `deadline` (`performance.now()`).
   */
  start(deadline: number): Promise<void>;
  /**
   * Reads /connz until no client remains, then stops and reaps only this instance's child and
   * removes its state, whatever startup reached. The client read ends NATS_REMOVAL_MS before
   * `deadline`; shutdown gets the rest, with SIGKILL at that deadline followed by reaping.
   *
   * A first monitor-read failure still cleans up before throwing. A read cut after an earlier
   * answer retains that answer, so leaked clients are named. The monitor is retired before
   * shutdown can free its address, and later stops never read that retired endpoint. Cleanup
   * errors take precedence over monitor-read and client-leak errors.
   */
  stop(deadline: number): Promise<void>;
  /** Reads the native log by `deadline`, including `Publish Violation` and its refused subject. */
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

/** Resolves a direct declared runfile, or an absolute path supplied to a native developer run.
 *  Called only at startup: importing a skipped suite needs no executable or runfiles tree. */
function declaredFile(variable: string): string {
  const value = process.env[variable];
  if (!value) throw new Error(`${variable} must name its declared file`);
  if (path.isAbsolute(value)) return realpathSync(value);
  const { TEST_SRCDIR, RUNFILES_DIR } = process.env;
  const runfiles = TEST_SRCDIR || RUNFILES_DIR;
  if (!runfiles) throw new Error(`${variable} is a runfile but no runfiles directory is set`);
  return realpathSync(path.join(runfiles, value));
}

/**
 * In a Linux Bazel run, record the child's own identity before exec, using the same process
 * primitive and receipt schema as bazel/nats/nats_server.sh. Exec retains this PID/start pair.
 * The log and receipts live outside the state that stop removes. No process scan reconstructs
 * a launch after the test, and no receipt substitutes for native readiness.
 */
const RECORDED_LAUNCH = `
set -euo pipefail
source "$1"
base=$2
receipt=$3
outputs=$4
shift 4
child=$BASHPID
ticks=$(proc_start "$child")
[ -n "$ticks" ]
jq -c --argjson pid "$child" --arg start_ticks "$ticks" \\
  '. + {pid:$pid,start_ticks:$start_ticks,incarnation:(($pid|tostring)+":"+$start_ticks)}' \\
  "$base" >"$receipt"
jq -c '. + {part:"launch",readiness:"pending"}' "$receipt" >>"$outputs/services-lifecycle.jsonl"
jq -c '. + {part:"launch"}' "$receipt" >>"$outputs/services-start.jsonl"
exec "$@"
`;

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
 * {@link natsServer}. One directory holds every server of the file: each has a unique child
 * directory, so two servers started at once do not meet.
 *
 * The call cannot live in this module's body: `temporaryDirectory` registers the `beforeAll`
 * that makes the directory and the `afterAll` that removes it where it is called, and Bun
 * evaluates an imported module once per process, so a hook here would take the scope of
 * whichever test file imported this one first. Module scope rather than the `describe` body
 * that starts the servers, because Bun runs a scope's `afterAll` hooks in the order they were
 * registered, and each native server keeps its state until `stop`.
 */
export function useNatsServerDirectory(): string {
  return temporaryDirectory("nats-server");
}

/**
 * The room a hook keeps after its operations' deadline, for its own steps and for a child killed
 * at the deadline to be reaped and throw, so that an operation fails by its own message
 * rather than as the hook's timeout.
 */
const HOOK_ROOM_MS = 10_000;

/**
 * The deadline, a `performance.now()` reading, of a hook whose bound is `hookMs`, read as the
 * hook starts: the hook's own bound, less its room. Operations take the rest of it, so a slow
 * operation spends the hook's bound and one that runs out fails naming itself.
 */
export function natsHookDeadline(hookMs: number): number {
  return performance.now() + hookMs - HOOK_ROOM_MS;
}

/**
 * The start-hook hang guard allows 500 s for startup and the hook's 10 s room.
 */
export const NATS_START_HOOK_MS = 510_000;

/**
 * The 270 s removal reserve. Client reads must leave this much of the stop deadline
 * for shutdown and state removal, including after partial startup.
 */
const NATS_REMOVAL_MS = 270_000;

/**
 * The bound of a stop's read of the server's clients, a hang guard that no correct close comes
 * near. A client a test closed leaves the server's /connz as soon as the server reads its close;
 * one left open never does, so the read runs to this bound and the stop fails naming it. On the
 * shared development machine, at a one-minute load of 1,091 to 1,114, 600 clients
 * of the measured server, each closed as a test closes it, left its /connz 0.3 ms after the close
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
 * A native NATS server, not started, whose only user is the nkey user `nkeyUser` when given;
 * otherwise it asks for no credential.
 *
 * `directory` is the one the caller reserved with {@link useNatsServerDirectory}; `start` writes
 * the instance's configuration and state below it, and `stop` removes that state.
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
 * A native NATS server as {@link natsServer} makes, whose whole configuration is
 * `configuration`: a row that needs users with grants of their own writes their `authorization`
 * block.
 */
export function natsServerWithConfig(directory: string, configuration: string): NatsServer {
  const name = `legion-nats-test-${crypto.randomUUID()}`;
  const state = path.resolve(directory, name);
  const config = path.join(state, "nats.conf");
  let receipt: string | undefined;
  let child: Subprocess | undefined;
  let url: string | undefined;
  let monitor: string | undefined;
  let log: string | undefined;
  let outputs: string | undefined;
  let pid: number | undefined;
  let stopping: Promise<void> | undefined;

  /** Appends a lifecycle row for this instance's child, whose launch receipt the wrapper wrote
   *  before exec. A stop records nothing when the wrapper ended before writing it. */
  const record = (part: "healthy" | "stop", extra: Record<string, unknown> = {}) => {
    if (
      outputs === undefined ||
      receipt === undefined ||
      (part === "stop" && !existsSync(receipt))
    ) {
      return;
    }
    const identity = JSON.parse(readFileSync(receipt, "utf8")) as Record<string, unknown>;
    if (identity["pid"] !== pid) {
      throw new Error(
        `its launch receipt names pid ${String(identity["pid"])}, not its child ${pid}`
      );
    }
    appendFileSync(
      path.join(outputs, "services-lifecycle.jsonl"),
      `${JSON.stringify({
        ...identity,
        endpoint: url?.slice("nats://".length) ?? null,
        client: url?.slice("nats://".length) ?? null,
        monitor: monitor ?? null,
        part,
        readiness: url !== undefined ? "passed" : "not-ready",
        ...extra,
      })}\n`
    );
  };

  return {
    name,
    get url() {
      if (url === undefined) throw new Error(`NATS server ${name} has not started`);
      return url;
    },
    async start(deadline) {
      try {
        const executable = declaredFile("LEGION_TEST_NATSD");
        const { PATH = "", TEST_TMPDIR, TEST_UNDECLARED_OUTPUTS_DIR } = process.env;
        outputs =
          process.platform === "linux" ? TEST_UNDECLARED_OUTPUTS_DIR || TEST_TMPDIR : undefined;
        receipt = outputs === undefined ? undefined : path.join(outputs, `${name}.receipt.json`);
        const processTree =
          outputs === undefined ? undefined : declaredFile("LEGION_TEST_PROCESS_TREE");
        mkdirSync(state, { mode: 0o700 });
        writeFileSync(config, configuration, { mode: 0o600 });
        const logFile = path.join(outputs ?? state, `${name}.log`);
        log = logFile;
        const command = [
          executable,
          "-c",
          config,
          // -1 is RANDOM_PORT; zero selects the default client port or disables monitoring.
          "-p",
          "-1",
          "-m",
          "-1",
          "-store_dir",
          path.join(state, "store"),
          "-claim-dir",
          path.join(state, "claims"),
        ];
        if (outputs !== undefined && processTree !== undefined && receipt !== undefined) {
          const base = path.join(state, "launch.json");
          writeFileSync(
            base,
            JSON.stringify({
              service: "nats",
              fixture: name,
              mode: "jetstream",
              label: process.env["LEGION_TEST_NATS_OWNER"] ?? process.env["TEST_TARGET"] ?? "",
              executable,
              sha256: createHash("sha256").update(readFileSync(executable)).digest("hex"),
              endpoint: null,
              client: null,
              monitor: null,
              state_root: state,
            })
          );
          command.unshift("bash", "-c", RECORDED_LAUNCH, "--", processTree, base, receipt, outputs);
        }
        const out = openSync(logFile, "w", 0o600);
        try {
          child = Bun.spawn(command, {
            cwd: state,
            env: { PATH },
            stdio: ["ignore", out, out],
          });
          pid = child.pid;
        } finally {
          closeSync(out);
        }
        await awaitReady(
          `NATS server ${name}`,
          child,
          logFile,
          { timeoutMs: deadline - performance.now(), tailLines: 10 },
          async () => natsdAddresses(logFile) !== undefined
        );
        const addresses = natsdAddresses(logFile);
        if (addresses === undefined)
          throw new Error("natsd reported no client and monitor endpoints");
        url = `nats://${addresses.client}`;
        monitor = addresses.monitor;
        record("healthy");
      } catch (error) {
        throw new Error(`NATS server ${name}: its native start failed: ${reason(error)}`);
      }
    },
    async stop(deadline) {
      if (stopping !== undefined) return stopping;
      stopping = (async () => {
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
        // Retire before signalling: normal natsd shutdown releases its claimed address.
        const retiredMonitor = monitor;
        monitor = undefined;
        let exitCode: number | undefined;
        let signal: string | null = null;
        let removalError: unknown;
        try {
          const running = child;
          if (running !== undefined) {
            let timedOut = false;
            const kill = () => {
              if (running.exitCode !== null || running.signalCode !== null) return;
              timedOut = true;
              running.kill("SIGKILL");
            };
            const timer = setTimeout(kill, Math.max(1, Math.ceil(deadline - performance.now())));
            try {
              if (running.exitCode === null && running.signalCode === null) {
                if (performance.now() >= deadline) kill();
                else running.kill("SIGTERM");
              }
              await running.exited;
            } finally {
              clearTimeout(timer);
              // A signalling failure must not leave an unreaped child behind.
              try {
                if (running.exitCode === null && running.signalCode === null) {
                  running.kill("SIGKILL");
                }
              } finally {
                exitCode = await running.exited;
                signal = running.signalCode;
                child = undefined;
              }
            }
            if (timedOut) throw new Error("natsd had not stopped when the removal's time ran out");
          }
        } catch (error) {
          removalError = error;
        }
        try {
          rmSync(state, { recursive: true, force: true });
        } catch (error) {
          removalError ??= error;
        }
        try {
          if (exitCode !== undefined) {
            record("stop", {
              monitor: retiredMonitor ?? null,
              exit_code: exitCode,
              signal,
              wrapper_exit_code:
                removalError === undefined && !(clients instanceof Error) && clients.length === 0
                  ? 0
                  : 1,
            });
          }
        } catch (error) {
          removalError ??= error;
        }
        if (removalError !== undefined) {
          throw new Error(
            `NATS server ${name}: its native removal failed: ${reason(removalError)}`
          );
        }
        if (clients instanceof Error) throw new Error(`NATS server ${name}: ${clients.message}`);
        if (clients.length > 0) {
          throw new Error(
            `NATS server ${name}: the NATS server at ${url} still had ${clients.length} client(s) connected when its test stopped it (${clients.join(", ")}): ` +
              "a client left open keeps reconnecting after its server is gone; close every client before stopping its server"
          );
        }
      })();
      try {
        await stopping;
      } finally {
        stopping = undefined;
      }
    },
    async log(deadline) {
      try {
        if (log === undefined) throw new Error("no native log has been created");
        if (performance.now() >= deadline) throw new Error("the log read's time ran out");
        return await readFile(log, {
          encoding: "utf8",
          signal: AbortSignal.timeout(Math.max(1, Math.ceil(deadline - performance.now()))),
        });
      } catch (error) {
        throw new Error(`NATS server ${name}: its native log read failed: ${reason(error)}`);
      }
    },
  };
}
