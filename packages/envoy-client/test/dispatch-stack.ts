import { accessSync, constants, mkdirSync, statSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { ownDatabase } from "@legion/test-fixtures/postgres";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { timeLeft } from "@legion/test-fixtures/wait";
import { SQL, type Subprocess } from "bun";
import { type DispatchIdentity, dispatchServerEnvironment } from "./dispatch-child-environment";
import {
  buildGoBinaries,
  checkoutBinaries,
  type PortChosen,
  reportStartFailure,
  type StartFailureReporter,
  startOnHeldPort,
  stopProcess,
  untilServing,
  untilStopped,
} from "./envoy-stack";

const {
  LEGION_E2E_DISPATCH_STACK,
  DISPATCH_TEST_DATABASE_URL,
  PATH: SHELL_PATH = "",
} = process.env;

export const dispatchStackEnabled = LEGION_E2E_DISPATCH_STACK === "1";

export interface DispatchStack {
  readonly url: string;
  readonly token: string;
  readonly log: string;
  readDatabase<T>(read: (database: SQL) => Promise<T>): Promise<T>;
  // Stops the first server and starts the one that checkout builds on the same database, home and
  // token, as a deploy does: the new server migrates the database as it starts. url, log and
  // stopFirst then name the new server.
  upgrade(checkout: string): Promise<void>;
  startProcess(process: DispatchProcessOptions): Promise<DispatchProcess>;
  stopFirst(): Promise<void>;
  stop(): Promise<void>;
}

export interface DispatchProcessOptions {
  readonly binary: string;
  readonly identity?: DispatchIdentity;
  readonly env?: Readonly<Record<string, string>>;
}

export interface DispatchProcess {
  readonly url: string;
  readonly log: string;
  stop(): Promise<void>;
}

export function useDispatchStackDirectory(): string {
  return temporaryDirectory("dispatch-stack");
}

export function useDispatchServerBuild(): () => Promise<string> {
  const bin = temporaryDirectory("dispatch-server");
  let built: Promise<string> | undefined;
  return () => {
    built ??= buildDispatchServer({ bin });
    return built;
  };
}

export interface DispatchStackOptions {
  readonly work: string;
  readonly identity?: DispatchIdentity;
  readonly binary?: string;
  readonly webDist?: string;
  readonly checkout?: string;
  readonly server?: string;
  readonly buildEnv?: Readonly<Record<string, string>>;
  readonly signal?: AbortSignal;
  readonly env?: Readonly<Record<string, string>> | undefined;
  readonly natsUrl?: string;
  readonly portChosen?: PortChosen;
  readonly reportStartFailure?: StartFailureReporter;
}

export function testDatabaseServer(): string {
  if (DISPATCH_TEST_DATABASE_URL === undefined || DISPATCH_TEST_DATABASE_URL === "") {
    throw new Error(
      "the Dispatch stack needs DISPATCH_TEST_DATABASE_URL, the Postgres it makes its own database on"
    );
  }
  return DISPATCH_TEST_DATABASE_URL;
}

export interface DispatchServerBuild {
  readonly bin: string;
  readonly checkout?: string;
  readonly buildEnv?: Readonly<Record<string, string>>;
  readonly signal?: AbortSignal;
}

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

export async function startDispatchStack(options: DispatchStackOptions): Promise<DispatchStack> {
  const work = options.work;
  const root = options.checkout ?? path.resolve(import.meta.dir, "../../..");
  const module = path.join(root, "packages", "envoy");
  const webDist = options.webDist ?? path.join(root, "packages", "dispatch", "web", "dist");
  if (options.server !== undefined && options.buildEnv !== undefined) {
    throw new Error(
      "the Dispatch stack builds nothing when it is given a prebuilt server, so it takes no buildEnv"
    );
  }
  const prebuilt = options.server === undefined ? undefined : prebuiltServer(options.server);
  timeLeft();
  options.signal?.throwIfAborted();
  const acquiring = ownDatabase("dispatch_stack", "DISPATCH_TEST_DATABASE_URL");
  let database: Awaited<typeof acquiring>;
  try {
    database = await untilStopped(options.signal, () => acquiring);
  } catch (error) {
    if (options.signal?.aborted) {
      void acquiring.then((owned) => owned.drop()).catch(() => {});
    }
    throw error;
  }
  const token = fixtureSecret("dsp");
  const children: Subprocess[] = [];
  const stopChild = async (child: Subprocess): Promise<void> => {
    const at = children.indexOf(child);
    if (at === -1) return;
    children.splice(at, 1);
    await stopProcess(child, "SIGINT");
  };
  const stop = async (): Promise<void> => {
    try {
      for (const child of [...children].reverse()) await stopChild(child);
    } finally {
      await database.drop();
    }
  };
  const serve = async (
    server: string,
    directory: string,
    identity: DispatchIdentity | undefined,
    env: Readonly<Record<string, string>>,
    // upgraded names the checkout that built server, where that is not root, and the file name
    // of its log.
    upgraded?: { readonly checkout: string; readonly log: string }
  ): Promise<{ readonly child: Subprocess; readonly url: string; readonly log: string }> => {
    const home = path.join(directory, "home");
    mkdirSync(home, { recursive: true });
    const log = path.join(directory, upgraded?.log ?? "dispatch.log");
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
          webDist:
            upgraded === undefined
              ? webDist
              : path.join(upgraded.checkout, "packages", "dispatch", "web", "dist"),
          identity,
          natsUrl: options.natsUrl,
        });
        for (const [name, value] of Object.entries(env)) {
          if (name in settings && name !== "DISPATCH_SERVER_URL") {
            throw new Error(
              `the Dispatch stack sets ${name} itself; a caller's env may not replace it`
            );
          }
          settings[name] = value;
        }
        return {
          command: [
            "bash",
            path.resolve(import.meta.dir, "../../envoy/scripts/serve-dispatch.sh"),
            server,
          ],
          cwd: upgraded === undefined ? module : path.join(upgraded.checkout, "packages", "envoy"),
          env: settings,
          log,
        };
      }
    );
    children.push(started.child);
    const url = `http://127.0.0.1:${started.port}`;
    await untilStopped(options.signal, () =>
      untilServing("Dispatch", started.child, log, options.signal, async (signal) => {
        const response = await fetch(`${url}/healthz`, {
          signal: AbortSignal.any([signal, AbortSignal.timeout(2_000)]),
        });
        return response.ok;
      })
    );
    return { child: started.child, url, log };
  };
  const withDatabase = async <T>(use: (connection: SQL) => Promise<T>): Promise<T> => {
    const connection = new SQL(database.url);
    try {
      return await use(connection);
    } finally {
      await connection.close();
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
    let first = await serve(server, work, options.identity, options.env ?? {});
    let processes = 0;
    let upgrades = 0;
    return {
      get url() {
        return first.url;
      },
      token,
      get log() {
        return first.log;
      },
      readDatabase: withDatabase,
      async upgrade(checkout: string): Promise<void> {
        upgrades += 1;
        const next = await buildDispatchServer({
          bin: path.join(work, `bin-${upgrades}`),
          checkout,
          ...(options.signal === undefined ? {} : { signal: options.signal }),
        });
        await stopChild(first.child);
        first = await serve(next, work, options.identity, options.env ?? {}, {
          checkout,
          log: `dispatch-${upgrades}.log`,
        });
      },
      async startProcess(added: DispatchProcessOptions): Promise<DispatchProcess> {
        processes += 1;
        const started = await serve(
          prebuiltServer(added.binary),
          path.join(work, `process-${processes}`),
          added.identity ?? options.identity,
          { ...options.env, ...added.env }
        );
        return { url: started.url, log: started.log, stop: () => stopChild(started.child) };
      },
      stopFirst: () => stopChild(first.child),
      stop,
    };
  } catch (error) {
    reportStartFailure("Dispatch stack", error, options.reportStartFailure);
    throw await failureAfterStop(error, stop);
  }
}

const STOP_FAILED = "Stopping the Dispatch stack failed after its start failed";

export async function failureAfterStop(
  failure: unknown,
  stop: () => Promise<void>
): Promise<unknown> {
  try {
    await stop();
  } catch (stopError) {
    return new AggregateError(
      [failure, new Error(STOP_FAILED, { cause: stopError })],
      STOP_FAILED,
      {
        cause: failure,
      }
    );
  }
  return failure;
}
