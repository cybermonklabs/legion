import { afterAll } from "bun:test";
import { accessSync, constants, mkdirSync, statSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { closeForCopies, type OwnDatabase, ownDatabase } from "@legion/test-fixtures/postgres";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SQL, type Subprocess } from "bun";
import { type DispatchIdentity, dispatchServerEnvironment } from "./dispatch-child-environment";
import {
  awaitReady,
  buildGoBinaries,
  checkoutBinaries,
  type PortChosen,
  type ReadyBudget,
  startOnHeldPort,
  stopProcess,
  untilStopped,
} from "./envoy-stack";

const {
  LEGION_E2E_DISPATCH_STACK,
  DISPATCH_TEST_DATABASE_URL,
  PATH: SHELL_PATH = "",
} = process.env;

/**
 * Whether the tests that run a real Dispatch server run: they start `./cmd/dispatch`, prebuilt
 * (LEGION_ENVOY_STACK_BIN) or built with Go, and write to the Postgres `DISPATCH_TEST_DATABASE_URL`
 * names, neither of which a Bun-only job has, so they run only where `LEGION_E2E_DISPATCH_STACK=1`
 * says both are there. With it set, a missing `go` where a build is needed, a missing DSN, a failed
 * build and a server that never answers each fail the test instead of skipping it.
 */
export const dispatchStackEnabled = LEGION_E2E_DISPATCH_STACK === "1";

/** A real Dispatch server on a database of its own. */
export interface DispatchStack {
  /** The server's base URL, `http://127.0.0.1:<port>`, as `DISPATCH_URL` takes it. */
  readonly url: string;
  /** The bearer token the server accepts for an agent, as `DISPATCH_TOKEN` takes it. */
  readonly token: string;
  /** Runs a read against this stack's database, then closes that connection. No DSN leaves here. */
  readDatabase<T>(read: (database: SQL) => Promise<T>): Promise<T>;
  /** Stops the server and drops its database. Its scratch directory is the caller's, and goes
   *  with it. */
  stop(): Promise<void>;
}

/**
 * Reserves the directory one stack works in — its Go binary, unless it is given a prebuilt one
 * (`server`), the server's home and its log — and returns its path.
 *
 * Every test file that starts a stack calls this once per stack, at its own module scope, as
 * `const stackDirectory = useDispatchStackDirectory()`, and hands the path to `startDispatchStack`.
 * The call cannot live in this module's body, and the `afterAll` waits for the directory's
 * removal, both for the reasons `useEnvoyStackDirectory` states.
 */
export function useDispatchStackDirectory(): string {
  return temporaryDirectory("dispatch-stack");
}

/**
 * Reserves the directory a file builds its one Dispatch server in, and returns what builds it
 * there: the first call builds `./cmd/dispatch` from this checkout ({@link buildDispatchServer})
 * and every later call answers that same build, so a file that starts several stacks links the
 * server once and hands each stack the binary as `server`, where each stack would otherwise link
 * its own. A build that failed fails every call after it, with the same error.
 *
 * Called once per file, at its own module scope, as `const dispatchServer =
 * useDispatchServerBuild()`, for the reasons `useDispatchStackDirectory` states; the build itself
 * starts at the first call, inside the first row that makes it.
 */
export function useDispatchServerBuild(): () => Promise<string> {
  const bin = temporaryDirectory("dispatch-server");
  let built: Promise<string> | undefined;
  return () => {
    built ??= buildDispatchServer({ bin });
    return built;
  };
}

/**
 * Reserves what a file's Dispatch stacks copy their database from, and returns what makes it: the
 * first call starts one stack of `server`'s on a database of its own, whose boot applies every
 * migration, stops that server, keeps the database and closes it to connections
 * (`closeForCopies`), and answers its name; every later call answers that same name. A stack given
 * it as `template` copies that database rather than template1, so its server's boot finds every
 * migration applied and applies none: a file that starts a stack in each of several rows migrates
 * once rather than in each row. The database holds what that one boot wrote beside its migrations,
 * as a database a server restarted on holds it. A failed start fails every call after it, with the
 * same error. The database is dropped after the file.
 *
 * Called once per file, at its own module scope, as `const dispatchTemplate =
 * useDispatchTemplate(server)`, for the reasons `useDispatchStackDirectory` states; the database is
 * made at the first call, inside the first row that makes it.
 */
export function useDispatchTemplate(server: () => Promise<string>): () => Promise<string> {
  const work = temporaryDirectory("dispatch-template");
  let made: Promise<OwnDatabase> | undefined;
  afterAll(async () => {
    const database = await made?.catch(() => undefined);
    await database?.drop();
  });
  return async () => {
    made ??= server().then(async (binary) => {
      const { stack, database } = await startStack({ work, server: binary }, false);
      try {
        await stack.stop();
        await closeForCopies(database, "DISPATCH_TEST_DATABASE_URL");
      } catch (error) {
        await database.drop();
        throw error;
      }
      return database;
    });
    return (await made).name;
  };
}

/** What a caller may change about the stack it starts. */
export interface DispatchStackOptions {
  /**
   * The directory the stack works in, empty and owned by this caller alone when it starts.
   * Tests reserve it with {@link useDispatchStackDirectory}; scripts may make their own.
   * The caller removes it after the stack stops.
   */
  readonly work: string;
  /** Header identity by default; cookie-dev-signin mints real cookies at the dev sign-in route. */
  readonly identity?: DispatchIdentity;
  /** An existing Dispatch binary, for a negative control; absent, builds the selected checkout. */
  readonly binary?: string;
  /** The source checkout to build and run. Left out, this helper's own checkout. */
  readonly checkout?: string;
  /**
   * The absolute path of a Dispatch server already built from `checkout`
   * ({@link buildDispatchServer}, {@link useDispatchServerBuild}), which the stack starts in place
   * of building its own into `work`. A path that names no executable regular file fails the start,
   * naming the path, before the stack makes its database.
   */
  readonly server?: string;
  /** An isolated build environment for a separately pinned candidate. A stack given a `server`
   *  builds nothing, so it refuses one. */
  readonly buildEnv?: Readonly<Record<string, string>>;
  /** Aborts startup and stops waiting for its database or readiness when its caller stops. */
  readonly signal?: AbortSignal;
  /**
   * Settings the server is given beside the stack's own, for a row that needs a deployment the
   * default stack is not: `DISPATCH_OIDC_ISSUER` and `DISPATCH_OIDC_AUDIENCE` make a server that
   * verifies projected service-account tokens, and an issuer nothing serves makes every such
   * verification answer `503 OIDC_ISSUER_UNAVAILABLE`
   * (`src/__tests__/dispatch-keyed-resend-live.test.ts`); the CI results stack names its secrets
   * broker and its stand-in of GitHub here. A name the stack sets itself is refused, so a row
   * cannot quietly take the server's database, port or token away from it, but for
   * `DISPATCH_SERVER_URL`: a stack whose callers reach the server by another name (the CI results
   * stack's public URL, which only the airlock's proxy reaches) names the URL they reach it at.
   */
  readonly env?: Readonly<Record<string, string>> | undefined;
  /** Called with the port the stack chooses for the server, before the server starts. */
  readonly portChosen?: PortChosen;
  /**
   * The name of a database the stack's own database copies in place of template1 (ownDatabase's
   * `template`): the one {@link useDispatchTemplate} made with this stack's server, whose boot
   * then finds every migration applied. Left out, the boot migrates a copy of template1.
   */
  readonly template?: string;
}

// The server migrates a database of its own as it boots, and a cold `go build` of ./cmd/dispatch
// comes first, so it is given twice the Envoy stack's budget; 20 lines of its log say why a boot
// that never answered stopped.
const DISPATCH_READY: ReadyBudget = { timeoutMs: 120_000, tailLines: 20 };

/** The test server's DSN, or the error that says the run has none: the CI results stack makes its
 *  secrets broker's database on the server the Dispatch stack makes its own on. */
export function testDatabaseServer(): string {
  if (DISPATCH_TEST_DATABASE_URL === undefined || DISPATCH_TEST_DATABASE_URL === "") {
    throw new Error(
      "the Dispatch stack needs DISPATCH_TEST_DATABASE_URL, the Postgres it makes its own database on"
    );
  }
  return DISPATCH_TEST_DATABASE_URL;
}

/** What {@link buildDispatchServer} builds, and where. */
export interface DispatchServerBuild {
  /** The directory the binary goes in, as `dispatch`, when it is built here. */
  readonly bin: string;
  /** The source checkout to build. Left out, this helper's own checkout. */
  readonly checkout?: string;
  /** An explicit build environment. Left out, the caller's environment. */
  readonly buildEnv?: Readonly<Record<string, string>>;
  /** Aborted to stop the build. */
  readonly signal?: AbortSignal;
}

/**
 * The path of `./cmd/dispatch` built from `build.checkout`. This helper's own checkout's is the
 * prebuilt one LEGION_ENVOY_STACK_BIN names, when it is set and no `buildEnv` is given
 * (envoy-stack.ts's `checkoutBinaries`); any other is built into `build.bin`.
 */
export async function buildDispatchServer(build: DispatchServerBuild): Promise<string> {
  const named = {
    bin: build.bin,
    packages: ["./cmd/dispatch"],
    stack: "Dispatch",
    binaries: "./cmd/dispatch",
    ...(build.signal === undefined ? {} : { signal: build.signal }),
  };
  if (build.checkout === undefined && build.buildEnv === undefined) {
    return path.join(await checkoutBinaries(named), "dispatch");
  }
  const root = build.checkout ?? path.resolve(import.meta.dir, "../../..");
  await buildGoBinaries({
    ...named,
    module: path.join(root, "packages", "envoy"),
    ...(build.buildEnv === undefined ? {} : { env: build.buildEnv }),
  });
  return path.join(build.bin, "dispatch");
}

/** `server`, a prebuilt Dispatch server a stack was given, or the error that names why it cannot
 *  start it: it is no absolute path, no regular file, or not executable. */
function prebuiltServer(server: string): string {
  const named = `the Dispatch stack's prebuilt server ${JSON.stringify(server)}`;
  if (!path.isAbsolute(server)) throw new Error(`${named} is no absolute path`);
  if (statSync(server, { throwIfNoEntry: false })?.isFile() !== true) {
    throw new Error(`${named} is no regular file`);
  }
  try {
    accessSync(server, constants.X_OK);
  } catch {
    throw new Error(`${named} is not executable`);
  }
  return server;
}

/**
 * Starts a real Dispatch server ({@link buildDispatchServer}'s, unless `server` or `binary` names a
 * prebuilt one), on a loopback port and a database of its own: a copy of template1, or of
 * `template`, that `@legion/test-fixtures/postgres` makes on `DISPATCH_TEST_DATABASE_URL`'s server.
 * The server migrates that database itself as it boots. It resolves
 * once `GET /api/v1` answers 200, and throws, naming why, when the DSN is missing, a required Go
 * build fails or cannot run, a prebuilt `server` is no executable file, or the server does not
 * come up.
 *
 * The server runs with NATS off and with trusted header identity (`X-Dispatch-User`) by default.
 * `identity: "cookie-dev-signin"` instead enables cookie identity, loopback-only dev sign-in and
 * insecure cookies for the stack's plain HTTP origin. Nothing of the caller's Dispatch, Envoy or
 * NATS environment reaches it: the child receives `dispatchServerEnvironment`'s result, built
 * with that identity choice, and `options.env`. It serves on a socket the stack holds from
 * the choice of its port (`DISPATCH_LISTEN_FD`, {@link startOnHeldPort}),
 * so no other program can take the port before it serves.
 *
 * The stack works in `options.work`; `stop` leaves that directory for the caller to remove.
 * Tests use {@link useDispatchStackDirectory}'s fixture for that removal, and scripts remove
 * their own directory in a `finally` after stopping the stack.
 */
export async function startDispatchStack(options: DispatchStackOptions): Promise<DispatchStack> {
  return (await startStack(options, true)).stack;
}

/** startDispatchStack's stack and its database, which its `stop` drops when `dropOnStop` holds,
 *  and leaves to the caller otherwise (useDispatchTemplate's). A start that fails drops it. */
async function startStack(
  options: DispatchStackOptions,
  dropOnStop: boolean
): Promise<{ stack: DispatchStack; database: OwnDatabase }> {
  const work = options.work;
  const root = options.checkout ?? path.resolve(import.meta.dir, "../../..");
  const module = path.join(root, "packages", "envoy");
  const webDist = path.join(root, "packages", "dispatch", "web", "dist");
  if (options.server !== undefined && options.buildEnv !== undefined) {
    throw new Error(
      "the Dispatch stack builds nothing when it is given a prebuilt server, so it takes no buildEnv"
    );
  }
  const prebuilt = options.server === undefined ? undefined : prebuiltServer(options.server);
  // The server applies its migrations into this database at boot.
  options.signal?.throwIfAborted();
  const acquiring = ownDatabase("dispatch_stack", "DISPATCH_TEST_DATABASE_URL", options.template);
  let database: Awaited<typeof acquiring>;
  try {
    database = await untilStopped(options.signal, () => acquiring);
  } catch (error) {
    if (options.signal?.aborted) {
      // Acquisition still owns a database that arrives after cancellation.
      void acquiring.then((owned) => owned.drop()).catch(() => {});
    }
    throw error;
  }
  let child: Subprocess | undefined;
  const stop = async (): Promise<void> => {
    try {
      if (child !== undefined) {
        const stopping = child;
        child = undefined;
        // SIGINT is the stop the server takes: it closes its listener and its pool on it.
        await stopProcess(stopping, "SIGINT");
      }
    } finally {
      // Force-drop even when process teardown failed: a connection the run left behind must not
      // keep the database on the shared test server.
      if (dropOnStop) await database.drop();
    }
  };
  try {
    const server =
      prebuilt ??
      options.binary ??
      (await buildDispatchServer({
        bin: path.join(work, "bin"),
        ...(options.checkout === undefined ? {} : { checkout: options.checkout }),
        ...(options.buildEnv === undefined ? {} : { buildEnv: options.buildEnv }),
        ...(options.signal === undefined ? {} : { signal: options.signal }),
      }));
    options.signal?.throwIfAborted();
    const token = fixtureSecret("dsp");
    const home = path.join(work, "home");
    mkdirSync(home);
    const log = path.join(work, "dispatch.log");
    const started = await startOnHeldPort(
      "dispatch",
      "DISPATCH_LISTEN_FD",
      options.portChosen,
      (port) => {
        const settings = dispatchServerEnvironment({
          path: SHELL_PATH,
          home,
          databaseUrl: database.url,
          token,
          port,
          webDist,
          identity: options.identity,
        });
        for (const [name, value] of Object.entries(options.env ?? {})) {
          if (name in settings && name !== "DISPATCH_SERVER_URL") {
            throw new Error(
              `the Dispatch stack sets ${name} itself; a caller's env may not replace it`
            );
          }
          settings[name] = value;
        }
        return {
          command: [server],
          cwd: module,
          env: settings,
          log,
        };
      }
    );
    child = started.child;
    const url = `http://127.0.0.1:${started.port}`;
    await untilStopped(options.signal, () =>
      awaitReady("Dispatch", started.child, log, DISPATCH_READY, async (spent) => {
        const response = await fetch(`${url}/api/v1`, {
          signal: AbortSignal.any([
            spent,
            AbortSignal.timeout(2_000),
            ...(options.signal === undefined ? [] : [options.signal]),
          ]),
        });
        return response.ok;
      })
    );
    return {
      database,
      stack: {
        url,
        token,
        async readDatabase<T>(read: (database: SQL) => Promise<T>): Promise<T> {
          const connection = new SQL(database.url);
          try {
            return await read(connection);
          } finally {
            await connection.close();
          }
        },
        stop,
      },
    };
  } catch (error) {
    await stop();
    if (!dropOnStop) await database.drop();
    throw error;
  }
}
