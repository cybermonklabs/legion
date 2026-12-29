import { execFile, spawn } from "node:child_process";
import { promisify } from "node:util";
import { type EndedChild, endedHow } from "@legion/test-fixtures/child-ending";

export interface FileOutput {
  readonly stdout: string;
  readonly stderr: string;
}

export interface FileOptions {
  readonly cwd?: string;
  readonly env?: NodeJS.ProcessEnv;
  readonly maxBuffer?: number;
  readonly signal?: AbortSignal;
}

export type FileRun = Promise<FileOutput> & { readonly pid: number | undefined };

const execFileAsync = promisify(execFile);
const defaultMaxBuffer = 1024 * 1024;

export interface StartedChild {
  readonly pid: number | undefined;
  readonly ended: Promise<EndedChild>;
  kill(signal: NodeJS.Signals): void;
}

export function startWithOutput(
  file: string,
  args: readonly string[],
  output: number,
  env?: NodeJS.ProcessEnv
): StartedChild {
  if (typeof Bun === "undefined") {
    const child = spawn(file, [...args], { env, stdio: ["ignore", output, output] });
    const ended = Promise.withResolvers<EndedChild>();
    child.once("error", ended.reject);
    child.once("exit", (exitCode, signalCode) => ended.resolve({ exitCode, signalCode }));
    return { ended: ended.promise, kill: (signal) => child.kill(signal), pid: child.pid };
  }
  const child = Bun.spawn([file, ...args], {
    env: { ...(env ?? process.env) },
    stdio: ["ignore", output, output],
  });
  return {
    ended: child.exited.then(() => child),
    kill: (signal) => child.kill(signal),
    pid: child.pid,
  };
}

export function runFile(file: string, args: readonly string[], options: FileOptions = {}): FileRun {
  if (typeof Bun === "undefined") {
    const running = execFileAsync(file, [...args], options);
    return Object.assign(running, { pid: running.child.pid });
  }
  const cmd = [file, ...args].join(" ");
  const { signal } = options;
  const refused = (error: Error) =>
    Object.assign(Promise.reject(Object.assign(error, { cmd, stderr: "", stdout: "" })), {
      pid: undefined,
    });
  if (signal?.aborted === true) return refused(abortError(signal));
  let child: Bun.Subprocess<"ignore", "pipe", "pipe">;
  try {
    child = Bun.spawn([file, ...args], {
      cwd: options.cwd,
      env: { ...(options.env ?? process.env) },
      stderr: "pipe",
      stdin: "ignore",
      stdout: "pipe",
    });
  } catch (error) {
    return refused(error instanceof Error ? error : new Error(String(error)));
  }
  const limit = options.maxBuffer ?? defaultMaxBuffer;
  const readers = { stderr: child.stderr.getReader(), stdout: child.stdout.getReader() };
  const kept: Record<keyof typeof readers, Uint8Array[]> = { stderr: [], stdout: [] };
  const text = (stream: keyof typeof readers) => Buffer.concat(kept[stream]).toString("utf8");
  const answer = Promise.withResolvers<FileOutput>();
  let settled = false;
  const fail = (error: Error) => {
    if (settled) return;
    settled = true;
    answer.reject(Object.assign(error, { cmd, stderr: text("stderr"), stdout: text("stdout") }));
  };
  const stop = (error: Error) => {
    if (settled) return;
    fail(error);
    child.kill("SIGTERM");
    for (const reader of Object.values(readers)) void reader.cancel().catch(() => undefined);
  };
  const aborted = () => stop(abortError(signal as AbortSignal));
  signal?.addEventListener("abort", aborted, { once: true });
  const collect = async (stream: keyof typeof readers) => {
    let length = 0;
    for (let read = await readers[stream].read(); !read.done; read = await readers[stream].read()) {
      kept[stream].push(read.value.subarray(0, Math.max(0, limit - length)));
      length += read.value.byteLength;
      if (length > limit) {
        stop(
          Object.assign(new RangeError(`${stream} maxBuffer length exceeded`), {
            code: "ERR_CHILD_PROCESS_STDIO_MAXBUFFER",
          })
        );
        return;
      }
    }
  };
  Promise.all([collect("stdout"), collect("stderr"), child.exited]).then(
    () => {
      if (settled) return;
      if (child.exitCode === 0) {
        settled = true;
        answer.resolve({ stderr: text("stderr"), stdout: text("stdout") });
        return;
      }
      fail(
        Object.assign(new Error(`${cmd} ${endedHow(child)}\n${text("stderr")}`), {
          code: child.exitCode,
          signal: child.signalCode,
        })
      );
    },
    (error: unknown) => stop(error instanceof Error ? error : new Error(String(error)))
  );
  const settles = answer.promise.finally(() => signal?.removeEventListener("abort", aborted));
  return Object.assign(settles, { pid: child.pid });
}

function abortError(signal: AbortSignal): Error {
  return Object.assign(new Error("The operation was aborted", { cause: signal.reason }), {
    code: "ABORT_ERR",
    name: "AbortError",
  });
}
