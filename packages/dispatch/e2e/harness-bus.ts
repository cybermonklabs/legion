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
import { tearDown } from "./teardown-errors";

const execFileAsync = promisify(execFile);

const busBinDirVariable = "DISPATCH_E2E_BROKER_BIN_DIR";

const envoyDir = fileURLToPath(new URL("../../envoy", import.meta.url));

const builtDir = join(envoyDir, "out", "dispatch-e2e-bus");

const readyLine = "natsd: provisioned ENVOY_NOTIFICATIONS";

const clientLine = /Listening for client connections on (\S+:\d+)/;

export interface StackBus {
  readonly url: string;
  stop(): Promise<void>;
}

export interface StackBusProvider {
  readonly name: string;
  start(index: number, logDir: string | undefined, signal?: AbortSignal): Promise<StackBus>;
}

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
          "packages/dispatch/e2e/tools/dispatch-browser-built-inputs.sh hands a Bazel browser target; unset " +
          "it to build natsd here."
      );
    }
    return binary;
  }
  mkdirSync(builtDir, { recursive: true });
  const binary = join(builtDir, "natsd");
  try {
    const { stdout: stamp } = await execFileAsync(
      join(envoyDir, "scripts", "nats-server-stamp.sh"),
      [],
      {
        signal,
      }
    );
    await execFileAsync(
      "flock",
      [
        join(builtDir, ".build.lock"),
        "go",
        "build",
        ...stamp.trim().split("\n"),
        "-o",
        binary,
        "./internal/testnats/cmd/natsd",
      ],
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

export function stackBus(options: {
  readonly dir: string;
  readonly env?: NodeJS.ProcessEnv;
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
      if (logDir !== undefined) mkdirSync(logDir, { recursive: true });
      const what = `stack ${index}'s bus (${natsd})`;
      const supervisor = new Supervisor();
      const interrupt = () => supervisor.interrupt();
      signal?.addEventListener("abort", interrupt, { once: true });
      if (signal?.aborted === true) interrupt();
      const running = supervisor.startPiped(
        "natsd",
        [
          natsd,
          "-envoy-stream",
          "-clickhouse-durable",
          "-private-projects",
          "-p",
          "-1",
          "-store_dir",
          store,
        ],
        stackDir,
        process.env
      );
      const log = logDir === undefined ? undefined : join(logDir, "natsd.log");
      let clientAddress: string | undefined;
      let ready = false;
      const output = watchOutput(running, log, (line) => {
        const match = clientAddress === undefined ? clientLine.exec(line) : null;
        if (match !== null) clientAddress = match[1];
        if (line.includes(readyLine)) ready = true;
      });
      const reported = () => (ready ? clientAddress : undefined);
      const stop = async () => {
        await supervisor.stop();
        await output.drained;
      };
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
            }
          } finally {
            waited();
          }
        }
        return { stop, url: `nats://${address}` };
      } catch (error) {
        return await tearDown(
          { error },
          [[`the stop of ${what}, which did not start`, stop]],
          what
        );
      } finally {
        signal?.removeEventListener("abort", interrupt);
      }
    },
  };
}
