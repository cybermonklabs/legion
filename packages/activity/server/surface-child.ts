import { existsSync, readFileSync } from "node:fs";
import { constants } from "node:os";
import { fileURLToPath } from "node:url";
import { parentPort } from "node:worker_threads";
import { selfCommand } from "./self-command";
import type { SurfaceChild } from "./surface-modules";

type Launch = {
  type: "launch";
  cmd: string[];
  env: NodeJS.ProcessEnv;
  stopped: Int32Array<SharedArrayBuffer>;
};
type Command = { type: "send"; message: unknown } | { type: "kill"; signal: number };
type Update =
  | { type: "started"; pid: number }
  | { type: "message"; message: unknown }
  | { type: "exited"; code: number }
  | { type: "failed"; name: string };

/** The resident memory of a process, from Linux's /proc; undefined once the process is gone. */
export function residentBytes(pid: number): number | undefined {
  try {
    const kilobytes = /^VmRSS:\s+(\d+) kB$/m.exec(readFileSync(`/proc/${pid}/status`, "utf8"))?.[1];
    return kilobytes === undefined ? undefined : Number(kilobytes) * 1024;
  } catch {
    return undefined;
  }
}

/**
 * The script of the launcher's worker thread, beside this module: `surface-launcher.ts` beside the
 * source, and `surface-launcher.js` beside a build's `activity-server.js` (`server/build.ts`) or
 * inside an executable compiled from both. Bun's build leaves this URL as it is.
 */
const launcherScript = new URL(
  `./surface-launcher.${import.meta.path.endsWith(".ts") ? "ts" : "js"}`,
  import.meta.url
);

/**
 * Throws when the launcher's worker script is not where the worker will load it, so that the
 * service refuses to start instead of failing each surface child with an error that names no file.
 */
export function checkSurfaceLauncher() {
  if (!existsSync(launcherScript))
    throw new Error(
      `The surface launcher's script ${fileURLToPath(launcherScript)} is missing. Keep it beside the server's script: the service runs it in a worker thread to start each surface child.`
    );
}

/**
 * Keeps the blocking process launch and its IPC off the service's request thread. The launch runs
 * in a worker thread whose script loads only this file's launcher, not the service's modules. The
 * child runs `entry`.
 */
export function spawnSurfaceChild(
  entry: string,
  env: NodeJS.ProcessEnv,
  name: string,
  receive: (message: unknown) => void
): SurfaceChild {
  const worker = new Worker(launcherScript, { smol: true, ref: true });
  const started = Promise.withResolvers<number>();
  const exited = Promise.withResolvers<number>();
  const stopped = new Int32Array(new SharedArrayBuffer(4));
  let pid: number | undefined;
  let exitCode = 1;
  let done = false;
  void started.promise.catch(() => undefined);

  worker.addEventListener("message", ({ data }: MessageEvent<Update>) => {
    switch (data.type) {
      case "started":
        pid = data.pid;
        started.resolve(pid);
        break;
      case "message":
        if (Atomics.load(stopped, 0) === 0) receive(data.message);
        break;
      case "exited":
        exitCode = data.code;
        done = true;
        worker.terminate();
        break;
      case "failed": {
        const cause = new Error("The surface process could not start.");
        cause.name = data.name;
        started.reject(cause);
        done = true;
        worker.terminate();
        break;
      }
    }
  });
  worker.addEventListener("error", (event) => {
    event.preventDefault();
    let cause: unknown = event.error;
    // A script that does not load gives the event no error, only a message.
    if (cause === null || cause === undefined) {
      const script = fileURLToPath(launcherScript);
      console.error(
        "The surface launcher's worker could not run its script",
        script,
        event.message
      );
      cause = new Error(`The surface launcher's worker could not run its script ${script}.`);
    }
    started.reject(cause);
    if (pid === undefined) {
      done = true;
      worker.terminate();
    }
  });
  worker.addEventListener("close", () => {
    done = true;
    started.reject(new Error("The surface launcher stopped before it started a process."));
    exited.resolve(exitCode);
  });
  let handoffFailure: SurfaceChild["handoffFailure"];
  try {
    worker.postMessage({
      type: "launch",
      cmd: selfCommand(entry, "--surface", name),
      env: { ...env },
      stopped,
    } satisfies Launch);
  } catch (cause) {
    handoffFailure = { cause };
    done = true;
    Atomics.store(stopped, 0, constants.signals.SIGKILL);
    started.reject(cause);
    worker.terminate();
  }

  return {
    started: started.promise,
    exited: exited.promise,
    handoffFailure,
    send: (message) => {
      if (!done && Atomics.load(stopped, 0) === 0)
        worker.postMessage({ type: "send", message } satisfies Command);
    },
    kill: (signal = "SIGTERM") => {
      const value = constants.signals[signal];
      Atomics.store(stopped, 0, value);
      if (!done) worker.postMessage({ type: "kill", signal: value } satisfies Command);
    },
    residentBytes: () => (pid === undefined || done ? undefined : residentBytes(pid)),
  };
}

/** Runs inside a worker thread of the same service process. The subprocess keeps its IPC exit
 * handling and remains a direct child of that process. */
export function runSurfaceLauncher() {
  const port = parentPort;
  if (!port) throw new Error("Start an Activity surface launcher in a worker thread.");
  let child: Bun.Subprocess<"ignore", "inherit", "inherit"> | undefined;
  let stopSignal: Launch["stopped"] | undefined;

  const launch = ({ cmd, env, stopped }: Launch) => {
    if (Atomics.load(stopped, 0) !== 0) {
      port.postMessage({ type: "exited", code: 0 } satisfies Update);
      return;
    }
    stopSignal = stopped;
    try {
      child = Bun.spawn({
        cmd,
        env,
        serialization: "advanced",
        stdio: ["ignore", "inherit", "inherit"],
        ipc: (message) => port.postMessage({ type: "message", message } satisfies Update),
      });
    } catch (cause) {
      port.postMessage({
        type: "failed",
        name: cause instanceof Error ? cause.name : "Error",
      } satisfies Update);
      return;
    }
    port.postMessage({ type: "started", pid: child.pid } satisfies Update);
    const signal = Atomics.load(stopped, 0);
    if (signal !== 0) child.kill(signal);
    void child.exited.then((code) => port.postMessage({ type: "exited", code } satisfies Update));
  };

  port.on("message", (command: Launch | Command) => {
    if (command.type === "launch") launch(command);
    else if (child && stopSignal) {
      if (command.type === "kill") child.kill(command.signal);
      else if (Atomics.load(stopSignal, 0) === 0) {
        try {
          child.send(command.message);
        } catch {
          child.kill("SIGKILL");
        }
      }
    }
  });
  port.ref();
}
