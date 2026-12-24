/** Each stack's bus in a bus run: one JetStream server per stack, which `e2e/harness-pool.ts`
 *  starts before that stack's harness, hands the stack as `DISPATCH_E2E_NATS_URLS` and stops after
 *  the harness. A run is a bus run when every project it selected is a bus project (`busRunOf`,
 *  e2e/configurations.ts), which `e2e/global-setup.ts` reads.
 *
 *  Both readers of that variable are the stack's own: e2e/run-server.sh hands it to the Dispatch
 *  server as its `NATS_URLS`, which turns the server's outbox on, and e2e/fake-envoy.ts reads the
 *  frames the outbox publishes on `notifications.agent.>` off it and writes the role claims the
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
 *  outbox reads. One server per stack, as one Postgres per stack: natsd provisions the
 *  ENVOY_NOTIFICATIONS stream before Dispatch starts, and a stack's fake listener reads every
 *  session's frames, so two stacks on one bus would read each other's.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
 *  outbox reads. One server per stack, as one Postgres per stack: the server creates the
 *  ENVOY_NOTIFICATIONS stream in it at boot, and a stack's fake listener reads every session's
 *  frames, so two stacks on one bus would read each other's.
=======
 *  outbox reads. One server per stack, as one Postgres per stack: a stack's fake listener reads
 *  every session's frames, so two stacks on one bus would read each other's.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
 *
 *  The server is natsd (packages/envoy/internal/testnats/cmd/natsd): nats-server in one process,
 *  JetStream on, on a loopback address it claims for itself (127.0.0.1 off Linux), so no client of
 *  another stack on the machine reaches it; packages/envoy/scripts/e2e-local.sh and
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
 *  packages/envoy-client/test/envoy-stack.ts run it as their bus too. Its binary is `natsd` in
 *  `DISPATCH_E2E_BROKER_BIN_DIR` when that is set, the directory of
 *  //packages/envoy:dispatch_e2e_binaries that .github/scripts/dispatch-browser-built-inputs.sh
 *  hands a Bazel browser target, since the containers that run the suite carry no Go; otherwise
 *  this module builds it once per run with the caller's own toolchain, under a lock, as
 *  e2e/run-server.sh builds the server.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
 *  packages/envoy-client/test/envoy-stack.ts run it as their bus too. Its binary is `natsd` in
 *  `DISPATCH_E2E_BROKER_BIN_DIR` when that is set, the directory the binaries job of
 *  .github/workflows/dispatch-browser.yaml builds it into beside the server and the broker, since
 *  the jobs that run the suite run no Go; otherwise this module builds it once per run with the
 *  caller's own toolchain, under a lock, as e2e/run-server.sh builds the server.
=======
 *  packages/envoy-client/test/envoy-stack.ts run it as their bus too. Its binary and
 *  fixturebuckets (below) are the ones in `DISPATCH_E2E_BROKER_BIN_DIR` when that is set, the
 *  directory the binaries job of .github/workflows/dispatch-browser.yaml builds them into beside
 *  the server and the broker, since the jobs that run the suite run no Go; otherwise this module
 *  builds both once per run with the caller's own toolchain, under a lock, as e2e/run-server.sh
 *  builds the server.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
 *
 *  It binds a port the kernel chooses (`-p -1`, nats-server's RANDOM_PORT: a `-p 0` would be
 *  the default 4222) and logs it with its address, so the client address is read from its own log
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
 *  once it says it has provisioned the stream. e2e-local.sh's `wait_for_nats` and envoy-stack.ts's
 *  `natsdAddresses` also read the address from the log: a port chosen here and handed to it would
 *  be any other process's to take first. Its JetStream store is under the stack's own directory
 *  of the run's, which the pool removes. */
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
 *  once it says it is ready, as e2e-local.sh's `wait_for_nats` and envoy-stack.ts's
 *  `natsdAddresses` read it: a port chosen here and handed to it would be any other process's to
 *  take first. Its JetStream store is under the stack's own directory of the run's, which the pool
 *  removes. */
=======
 *  once it says it is ready, as e2e-local.sh's `wait_for_nats` and envoy-stack.ts's
 *  `natsdAddresses` read it: a port chosen here and handed to it would be any other process's to
 *  take first. Its JetStream store is under the stack's own directory of the run's, which the pool
 *  removes.
 *
 *  The Dispatch server creates no stream, as no serving program does, and exits at boot on a bus
 *  that lacks the ENVOY_NOTIFICATIONS stream. In a deployment the provisioning step (`envoy-infra
 *  topology apply`) makes every stream and bucket of the topology table before any program
 *  connects, so this module applies that table to each stack's bus the same way, once natsd is
 *  ready and before its address is handed to anyone: `fixturebuckets -url <its address>`
 *  (packages/envoy/internal/testnats/cmd/fixturebuckets), the apply envoy-stack.ts makes on its
 *  bus before it starts its listener. */
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
import { execFile } from "node:child_process";
import { accessSync, constants, mkdirSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import {
  Interrupted,
  Supervisor,
  startCheck,
  startRefusal,
  watchOutput,
} from "./local-instance-support";

const execFileAsync = promisify(execFile);

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
/** The directory whose `natsd` a run starts instead of building one. */
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
/** The directory whose `natsd` a run starts instead of building one: the binaries job's. */
=======
/** The directory whose `natsd` and `fixturebuckets` a run starts instead of building them: the
 *  binaries job's. */
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
const busBinDirVariable = "DISPATCH_E2E_BROKER_BIN_DIR";

/** The envoy module, which natsd and fixturebuckets are commands of. */
const envoyDir = fileURLToPath(new URL("../../envoy", import.meta.url));

/** Where a run with no `busBinDirVariable` builds natsd and fixturebuckets, under the module's
 *  ignored `out/`. */
const builtDir = join(envoyDir, "out", "dispatch-e2e-bus");

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
/** How long natsd may take to start JetStream and provision the stream on its empty store. */
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
/** How long natsd may take to say it is ready. A JetStream start reads its store directory, which
 *  is empty here, and the server answers in well under a second on a quiet machine. */
=======
/** The commands a stack's bus runs, each the binary of the envoy module's package
 *  `./internal/testnats/cmd/<name>`: the server, and the apply of the topology table to it. */
const busCommands = ["natsd", "fixturebuckets"] as const;

/** How long natsd may take to say it is ready. A JetStream start reads its store directory, which
 *  is empty here, and the server answers in well under a second on a quiet machine. */
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
const readyMs = 30_000;

/** natsd logs this only after the notification stream exists. */
const readyLine = "natsd: provisioned ENVOY_NOTIFICATIONS";

/** The line natsd names its client address on, `<address>:<port>`. */
const clientLine = /Listening for client connections on (\S+:\d+)/;

/** One stack's bus. */
export interface StackBus {
  /** `nats://<address>:<port>`, natsd's client address as its log names it, the stack's
   *  `DISPATCH_E2E_NATS_URLS`, on a server the topology table has been applied to. */
  readonly url: string;
  /** SIGTERM to natsd, which shuts the server down, and SIGKILL 10 s later if it has not. */
  stop(): Promise<void>;
}

/** The buses of one run, one per stack. */
export interface StackBusProvider {
  /** What a log line and a refusal call the binary every stack's bus runs. */
  readonly name: string;
  /** Stack `index`'s bus with the topology table applied, natsd's output in `logDir` as
   *  `natsd.log` or, unset, on this process's stderr as every listener of a one-stack run writes.
   *  `signal` is the pool's stop: a Ctrl-C while this waits for natsd or applies the table ends
   *  the start as `Interrupted`, with natsd and fixturebuckets stopped. */
  start(index: number, logDir: string | undefined, signal?: AbortSignal): Promise<StackBus>;
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
/** The natsd a run's stacks start: the one in the directory `busBinDirVariable` names, refused by
 *  name when that directory holds none, else this checkout's, built here. */
async function natsdBinary(env: NodeJS.ProcessEnv, signal?: AbortSignal): Promise<string> {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
/** The natsd a run's stacks start: the binaries job's when `busBinDirVariable` names a directory,
 *  refused by name when that directory holds none, else this checkout's, built here. */
async function natsdBinary(env: NodeJS.ProcessEnv, signal?: AbortSignal): Promise<string> {
=======
/** The directory of the natsd and the fixturebuckets a run's stacks start: the binaries job's when
 *  `busBinDirVariable` names one, refused naming the first of the two it holds no executable of,
 *  else this checkout's, both built here. */
async function busBinaries(env: NodeJS.ProcessEnv, signal?: AbortSignal): Promise<string> {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
  const given = (env[busBinDirVariable] ?? "").trim();
  if (given !== "") {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
    const binary = join(given, "natsd");
    try {
      accessSync(binary, constants.X_OK);
    } catch {
      throw new Error(
        `The Dispatch e2e harness cannot start a bus: ${busBinDirVariable}=${given} holds no ` +
          "executable natsd. That variable names the directory of " +
          "//packages/envoy:dispatch_e2e_binaries, which " +
          ".github/scripts/dispatch-browser-built-inputs.sh hands a Bazel browser target; unset " +
          "it to build natsd here."
      );
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
    const binary = join(given, "natsd");
    try {
      accessSync(binary, constants.X_OK);
    } catch {
      throw new Error(
        `The Dispatch e2e harness cannot start a bus: ${busBinDirVariable}=${given} holds no ` +
          "executable natsd. That directory is where the binaries job of " +
          ".github/workflows/dispatch-browser.yaml lands what it built, and that job builds " +
          "./internal/testnats/cmd/natsd beside the server; unset it to build natsd here."
      );
=======
    for (const command of busCommands) {
      try {
        accessSync(join(given, command), constants.X_OK);
      } catch {
        throw new Error(
          `The Dispatch e2e harness cannot start a bus: ${busBinDirVariable}=${given} holds no ` +
            `executable ${command}. That directory is where the binaries job of ` +
            ".github/workflows/dispatch-browser.yaml lands what it built, and that job builds " +
            `./internal/testnats/cmd/${command} beside the server; unset it to build ` +
            `${busCommands.join(" and ")} here.`
        );
      }
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
    }
    return given;
  }
  mkdirSync(builtDir, { recursive: true });
  const packages = busCommands.map((command) => `./internal/testnats/cmd/${command}`);
  try {
    // Under a lock, so two runs of one checkout starting at once build the binaries in turn; Go
    // rewrites each only when its source changed. An -o ending in a separator names a directory,
    // which go writes one binary per package into, named after the package.
    await execFileAsync(
      "flock",
      [join(builtDir, ".build.lock"), "go", "build", "-o", `${builtDir}/`, ...packages],
      { cwd: envoyDir, env, maxBuffer: 16 * 1024 * 1024, signal }
    );
  } catch (error) {
    if (signal?.aborted === true) throw new Interrupted();
    const failure = error as Error & { stderr?: string };
    throw new Error(
      `The Dispatch e2e harness cannot start a bus: \`go build ${packages.join(" ")}\` in ` +
        `${envoyDir} failed: ${(failure.stderr ?? "").trim() || failure.message}`
    );
  }
  return builtDir;
}

/** Applies the topology table to the bus at `url` with the binary `fixturebuckets`, given the
 *  arguments envoy-stack.ts gives it: no -replicas, so one copy on this lone server, and no
 *  -max-bytes-cap, since natsd gives its file store a limit that holds every row's byte limit. Its
 *  environment is PATH alone, as there, so no FIXTUREBUCKETS_MAX_BYTES_CAP of the caller's shell
 *  caps a row. fixturebuckets bounds its own apply (two minutes). A non-zero exit throws the
 *  refusal for `what` with its stderr; `supervisor`'s stop kills it and throws `Interrupted`. */
async function applyTopology(
  fixturebuckets: string,
  url: string,
  supervisor: Supervisor,
  what: string
): Promise<void> {
  const argv = ["-url", url];
  try {
    await execFileAsync(fixturebuckets, argv, {
      env: { PATH: process.env.PATH },
      signal: supervisor.signal,
    });
  } catch (error) {
    if (supervisor.signal.aborted) throw new Interrupted();
    const failure = error as Error & { code?: number | string; signal?: string; stderr?: string };
    throw new Error(
      `The Dispatch e2e harness cannot start: ${what}: \`${fixturebuckets} ${argv.join(" ")}\` ` +
        `exited ${failure.code ?? failure.signal}: ${(failure.stderr ?? "").trim() || failure.message}`
    );
  }
}

/** The buses of a run whose own directory is `dir`: stack `index`'s JetStream store is
 *  `<dir>/worker-<index>/nats-store`, beside the data directory the binaries Postgres provider
 *  gives that stack (e2e/harness-postgres.ts). natsd and fixturebuckets are resolved once, by the
 *  first stack to start, and every other stack waits for those binaries. */
export function stackBus(options: {
  readonly dir: string;
  readonly env?: NodeJS.ProcessEnv;
  /** Overrides the startup bound for a test; a stack normally gives natsd 30 s. */
  readonly readyMs?: number;
}): StackBusProvider {
  const env = options.env ?? process.env;
  const given = (env[busBinDirVariable] ?? "").trim();
  let binaries: Promise<string> | undefined;
  return {
    name: given === "" ? `natsd built in ${builtDir}` : `natsd of ${busBinDirVariable}=${given}`,
    start: async (index, logDir, signal) => {
      binaries ??= busBinaries(env, signal);
      const binDir = await binaries;
      const natsd = join(binDir, "natsd");
      const stackDir = join(options.dir, `worker-${index}`);
      const store = join(stackDir, "nats-store");
      mkdirSync(store, { recursive: true });
      const what = `stack ${index}'s bus (${natsd})`;
      const supervisor = new Supervisor();
      const interrupt = () => supervisor.interrupt();
      signal?.addEventListener("abort", interrupt, { once: true });
      if (signal?.aborted === true) interrupt();
      const running = supervisor.startPiped(
        "natsd",
        [natsd, "-envoy-stream", "-p", "-1", "-store_dir", store],
        stackDir,
        process.env
      );
      const log = logDir === undefined ? undefined : join(logDir, "natsd.log");
      if (logDir !== undefined) mkdirSync(logDir, { recursive: true });
      let clientAddress: string | undefined;
      let ready = false;
      const output = watchOutput(running, log, (line) => {
        const match = clientAddress === undefined ? clientLine.exec(line) : null;
        if (match !== null) clientAddress = match[1];
        if (line.includes(readyLine)) ready = true;
      });
      // The client address once natsd has provisioned the stream. The watcher sets both while the
      // wait below sleeps.
      const reported = () => (ready ? clientAddress : undefined);
      const stop = async () => {
        await supervisor.stop();
        await output.drained;
      };
      try {
        const check = startCheck(output, supervisor, options.readyMs ?? readyMs, (reason) =>
          startRefusal(output, `${what} ${reason}`)
        );
        let address = reported();
        while (address === undefined) {
          await check(`before it could say "${readyLine}"`, `say "${readyLine}"`);
          address = reported();
        }
        const url = `nats://${address}`;
        // Before the address is handed to anyone: the stack's Dispatch server exits on a bus with
        // no ENVOY_NOTIFICATIONS stream.
        await applyTopology(join(binDir, "fixturebuckets"), url, supervisor, what);
        return { stop, url };
      } catch (error) {
        await stop();
        throw error;
      } finally {
        signal?.removeEventListener("abort", interrupt);
      }
    },
  };
}
