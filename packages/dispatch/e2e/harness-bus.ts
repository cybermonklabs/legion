/** Each stack's bus in a bus run: one JetStream server per stack, which `e2e/harness-pool.ts`
 *  starts before that stack's harness, hands the stack as `DISPATCH_E2E_NATS_URLS` and stops after
 *  the harness. A run is a bus run when every project it selected is a bus project (`busRunOf`,
 *  e2e/configurations.ts), which `e2e/global-setup.ts` reads.
 *
 *  Both readers of that variable are the stack's own: e2e/run-server.sh hands it to the Dispatch
 *  server as its `NATS_URLS`, which turns the server's outbox on, and e2e/fake-envoy.ts reads the
 *  frames the outbox publishes on `notifications.agent.>` off it and writes the role claims the
 *  outbox reads. One server per stack, as one Postgres per stack: natsd provisions the
 *  ENVOY_NOTIFICATIONS stream before Dispatch starts, and a stack's fake listener reads every
 *  session's frames, so two stacks on one bus would read each other's.
 *
 *  The server is natsd (packages/envoy/internal/testnats/cmd/natsd): nats-server in one process,
 *  JetStream on, on a loopback address it claims for itself (127.0.0.1 off Linux), so no client of
 *  another stack on the machine reaches it; packages/envoy/scripts/e2e-local.sh and
 *  packages/envoy-client/test/envoy-stack.ts run it as their bus too. Its binary is `natsd` in
 *  `DISPATCH_E2E_BROKER_BIN_DIR` when that is set, the directory of
 *  //packages/envoy:dispatch_e2e_binaries that .github/scripts/dispatch-browser-built-inputs.sh
 *  hands a Bazel browser target, since the containers that run the suite carry no Go; otherwise
 *  this module builds it once per run with the caller's own toolchain, under a lock, as
 *  e2e/run-server.sh builds the server.
 *
 *  It binds a port the kernel chooses (`-p -1`, nats-server's RANDOM_PORT: a `-p 0` would be
 *  the default 4222) and logs it with its address, so the client address is read from its own log
 *  once it says it has provisioned the stream. e2e-local.sh's `wait_for_nats` and envoy-stack.ts's
 *  `natsdAddresses` also read the address from the log: a port chosen here and handed to it would
 *  be any other process's to take first. Its JetStream store is under the stack's own directory
 *  of the run's, which the pool removes. */
import { execFile } from "node:child_process";
import { accessSync, constants, mkdirSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import {
  announceWait,
  Interrupted,
  Supervisor,
  startCheck,
  startRefusal,
  watchOutput,
} from "./local-instance-support";

const execFileAsync = promisify(execFile);

/** The directory whose `natsd` a run starts instead of building one. */
const busBinDirVariable = "DISPATCH_E2E_BROKER_BIN_DIR";

/** The envoy module, which natsd is a command of. */
const envoyDir = fileURLToPath(new URL("../../envoy", import.meta.url));

/** Where a run with no `busBinDirVariable` builds natsd, under the module's ignored `out/`. */
const builtDir = join(envoyDir, "out", "dispatch-e2e-bus");

/** natsd logs this only after the notification stream exists. */
const readyLine = "natsd: provisioned ENVOY_NOTIFICATIONS";

/** The line natsd names its client address on, `<address>:<port>`. */
const clientLine = /Listening for client connections on (\S+:\d+)/;

/** One stack's bus. */
export interface StackBus {
  /** `nats://<address>:<port>`, natsd's client address as its log names it, the stack's
   *  `DISPATCH_E2E_NATS_URLS`. */
  readonly url: string;
  /** SIGTERM to natsd, which shuts the server down, and SIGKILL 10 s later if it has not. */
  stop(): Promise<void>;
}

/** The buses of one run, one per stack. */
export interface StackBusProvider {
  /** What a log line and a refusal call the binary every stack's bus runs. */
  readonly name: string;
  /** Stack `index`'s bus, its output in `logDir` as `natsd.log` or, unset, on this process's
   *  stderr as every listener of a one-stack run writes. `signal` is the pool's stop: a Ctrl-C
   *  while this waits ends the wait as `Interrupted`, with natsd stopped. */
  start(index: number, logDir: string | undefined, signal?: AbortSignal): Promise<StackBus>;
}

/** The natsd a run's stacks start: the one in the directory `busBinDirVariable` names, refused by
 *  name when that directory holds none, else this checkout's, built here. */
async function natsdBinary(env: NodeJS.ProcessEnv, signal?: AbortSignal): Promise<string> {
  const given = (env[busBinDirVariable] ?? "").trim();
  if (given !== "") {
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
    }
    return binary;
  }
  mkdirSync(builtDir, { recursive: true });
  const binary = join(builtDir, "natsd");
  try {
    // Under a lock, so two runs of one checkout starting at once build one binary in turn; Go
    // rewrites it only when the source changed.
    await execFileAsync(
      "flock",
      [join(builtDir, ".build.lock"), "go", "build", "-o", binary, "./internal/testnats/cmd/natsd"],
      { cwd: envoyDir, env, maxBuffer: 16 * 1024 * 1024, signal }
    );
  } catch (error) {
    if (signal?.aborted === true) throw new Interrupted();
    const failure = error as Error & { stderr?: string };
    throw new Error(
      "The Dispatch e2e harness cannot start a bus: `go build ./internal/testnats/cmd/natsd` in " +
        `${envoyDir} failed: ${(failure.stderr ?? "").trim() || failure.message}`
    );
  }
  return binary;
}

/** The buses of a run whose own directory is `dir`: stack `index`'s JetStream store is
 *  `<dir>/worker-<index>/nats-store`, beside the data directory the binaries Postgres provider
 *  gives that stack (e2e/harness-postgres.ts). natsd is resolved once, by the first stack to
 *  start, and every other stack waits for that one binary. */
export function stackBus(options: {
  readonly dir: string;
  readonly env?: NodeJS.ProcessEnv;
  /** Handed what the start read of natsd's provisioned client address each time it read it after
   *  a check of its wait, undefined while natsd has not said `readyLine`. A test reads the start
   *  through it: a start still waiting shows no other sign of having looked again. */
  readonly readAfterCheck?: (address: string | undefined) => void;
}): StackBusProvider {
  const env = options.env ?? process.env;
  const given = (env[busBinDirVariable] ?? "").trim();
  let binary: Promise<string> | undefined;
  return {
    name: given === "" ? `natsd built in ${builtDir}` : `natsd of ${busBinDirVariable}=${given}`,
    start: async (index, logDir, signal) => {
      binary ??= natsdBinary(env, signal);
      const natsd = await binary;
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
      // The wait has no bound of its own, as the harness's waits for its listeners have none
      // (`serving` in e2e/harness-start.ts says why): a JetStream start that a loaded machine
      // holds past a fixed bound is only slow. It ends on natsd's readiness, its exit or its
      // failure to start at all, or the pool's stop, whose Interrupted names this bus
      // (`startCheck`), and it writes when it begins and ends (`announceWait`).
      try {
        const check = startCheck(output, supervisor, what, (reason) =>
          startRefusal(output, `${what} ${reason}`)
        );
        let address = reported();
        if (address === undefined) {
          const waited = announceWait("e2e/harness-bus.ts", `${what} says "${readyLine}"`);
          try {
            while (address === undefined) {
              await check(`said "${readyLine}"`);
              address = reported();
              options.readAfterCheck?.(address);
            }
          } finally {
            waited();
          }
        }
        return { stop, url: `nats://${address}` };
      } catch (error) {
        await stop();
        throw error;
      } finally {
        signal?.removeEventListener("abort", interrupt);
      }
    },
  };
}
