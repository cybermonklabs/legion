import { accessSync, constants, mkdirSync, statSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { ownDatabase } from "@legion/test-fixtures/postgres";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SQL, type Subprocess } from "bun";
import { type DispatchIdentity, dispatchServerEnvironment } from "./dispatch-child-environment";
import {
  awaitReady,
  buildGoBinaries,
  type PortChosen,
  prebuiltStackBin,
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

export const dispatchStackEnabled = LEGION_E2E_DISPATCH_STACK === "1";

export interface DispatchStack {
  readonly url: string;
  readonly token: string;
  readDatabase<T>(read: (database: SQL) => Promise<T>): Promise<T>;
  stop(): Promise<void>;
}

export function useDispatchStackDirectory(): string {
  return temporaryDirectory("dispatch-stack");
}

export function useDispatchServerBuild(): () => Promise<string> {
  return async () => path.join(prebuiltStackBin(["dispatch"]), "dispatch");
}

export interface DispatchStackOptions {
  readonly work: string;
  readonly identity?: DispatchIdentity;
  readonly binary?: string;
  readonly checkout?: string;
  readonly server?: string;
  readonly buildEnv?: Readonly<Record<string, string>>;
  readonly signal?: AbortSignal;
  readonly env?: Readonly<Record<string, string>> | undefined;
  readonly portChosen?: PortChosen;
}

const DISPATCH_READY: ReadyBudget = { timeoutMs: 120_000, tailLines: 20 };

export function testDatabaseServer(): string {
  if (DISPATCH_TEST_DATABASE_URL === undefined || DISPATCH_TEST_DATABASE_URL === "") {
    throw new Error(
      "the Dispatch stack needs DISPATCH_TEST_DATABASE_URL, the Postgres it makes its own database on"
    );
  }
  return DISPATCH_TEST_DATABASE_URL;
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

async function buildDispatchServer(
  bin: string,
  module: string,
  options: DispatchStackOptions
): Promise<string> {
  await buildGoBinaries({
    bin,
    packages: ["./cmd/dispatch"],
    stack: "Dispatch",
    binaries: "./cmd/dispatch",
    module,
    ...(options.buildEnv === undefined ? {} : { env: options.buildEnv }),
    ...(options.signal === undefined ? {} : { signal: options.signal }),
  });
  return path.join(bin, "dispatch");
}

export async function startDispatchStack(options: DispatchStackOptions): Promise<DispatchStack> {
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
  const given =
    prebuilt ??
    options.binary ??
    (options.checkout === undefined && options.buildEnv === undefined
      ? path.join(prebuiltStackBin(["dispatch"]), "dispatch")
      : undefined);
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
  let child: Subprocess | undefined;
  const stop = async (): Promise<void> => {
    try {
      if (child !== undefined) {
        const stopping = child;
        child = undefined;
        await stopProcess(stopping, "SIGINT");
      }
    } finally {
      await database.drop();
    }
  };
  try {
    const server = given ?? (await buildDispatchServer(path.join(work, "bin"), module, options));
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
    };
  } catch (error) {
    await stop();
    throw error;
  }
}
