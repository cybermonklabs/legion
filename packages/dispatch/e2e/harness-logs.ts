/** Where each stack's processes write their output, and how a row reads what its own Dispatch
 *  server logged there.
 *
 *  `e2e/harness-pool.ts` gives every stack a log directory under the run's own, a run of one
 *  stack included, and `e2e/harness-start.ts` writes each process's output to `<id>.log` in it
 *  (a run of one stack copies it to stderr as well). The directory rides in the stack's record
 *  of the manifest under `stackLogDirVariable`, so a worker finds its own stack's through
 *  `stackValue` (e2e/harness-ports.ts), as it finds its ports; a run against the stack
 *  `e2e/harness-up.ts` holds up reads it from the variables that script exports. A run against
 *  servers the pool did not start - a deployed server, or servers a person started some other
 *  way - carries none, and a process that cannot see the path, such as the container
 *  e2e/visual-run.sh runs Playwright in, finds no file there: a row that reads the log skips in
 *  both rather than reading nothing and passing.
 *
 *  The access log is Dispatch's one line per served request
 *  (`packages/envoy/internal/dispatch/accesslog`): slog's text form of `msg="dispatch: request"`
 *  with the method, the route pattern, the path, the caller and the status, and never the query.
 */
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { stackValue } from "./harness-ports";

/** The variable a stack's record carries its log directory under. */
export const stackLogDirVariable = "DISPATCH_E2E_LOG_DIR";

/** The log directory of stack `index` under the run's directory `runDir`. */
export function stackLogDir(runDir: string, index: number): string {
  return join(runDir, `worker-${index}`, "log");
}

/** The ids the Dispatch server's log files are named by: the one server, or A and B in
 *  two-process mode (`dispatchListeners`, e2e/harness-listeners.ts). The round-robin proxy in
 *  front of A and B logs no request line of its own. */
const dispatchLogIds = ["dispatch", "dispatch-a", "dispatch-b"] as const;

/** One request line of the access log, as far as a row reads it. */
export interface AccessLine {
  readonly method: string;
  /** The request's path, ids and all, without its query, which the line never carries. */
  readonly path: string;
  readonly status: number;
}

/** The access log's message, matched whole: a warning about the previous shared token starts
 *  with the same words (`accesslog.Message`). */
const accessMessage = ' msg="dispatch: request" ';

/** The pattern of one attribute's value on a slog text line: bare, or quoted as Go's
 *  `strconv.Quote` writes it, which JSON reads. */
function attributePattern(name: string): RegExp {
  return new RegExp(` ${name}=("(?:[^"\\\\]|\\\\.)*"|\\S+)`);
}

/** The attributes of an access line a row reads, each built once: a line is read a poll at a
 *  time, and a log holds a line for every request the run served. */
const attributePatterns = {
  method: attributePattern("method"),
  path: attributePattern("path"),
  status: attributePattern("status"),
};

/** One attribute's value on a slog text line, as written: bare, or quoted. */
function attribute(line: string, name: keyof typeof attributePatterns): string | undefined {
  const found = attributePatterns[name].exec(line)?.[1];
  if (found === undefined) return undefined;
  return found.startsWith('"') ? (JSON.parse(found) as string) : found;
}

/** The files the Dispatch server of this process's stack may log to, or undefined where the run
 *  gave the stack no log directory. A file is there only once its server has started. */
function dispatchLogs(env: NodeJS.ProcessEnv): string[] | undefined {
  const dir = stackValue(env, stackLogDirVariable);
  if (dir === undefined || dir === "") return undefined;
  return dispatchLogIds.map((id) => join(dir, `${id}.log`));
}

/** A log file's text, or undefined where its server has not written it. */
function readLog(file: string): string | undefined {
  try {
    return readFileSync(file, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

/** Whether this process's stack writes the Dispatch server's access log to a file a row can read:
 *  a run whose stacks the pool started, and no other. */
export function accessLogReadable(env: NodeJS.ProcessEnv = process.env): boolean {
  return dispatchLogs(env)?.some((file) => existsSync(file)) ?? false;
}

/** Every request line the Dispatch server of this process's stack has logged so far, in the order
 *  each file holds them (both servers' in two-process mode, A's first). */
export function accessLines(env: NodeJS.ProcessEnv = process.env): AccessLine[] {
  const texts = (dispatchLogs(env) ?? []).flatMap((file) => readLog(file) ?? []);
  if (texts.length === 0) {
    throw new Error(
      `this run gave the stack no log directory (${stackLogDirVariable}), so the Dispatch ` +
        "server's access log is in no file: only a run whose stacks e2e/harness-pool.ts started has one"
    );
  }
  const lines: AccessLine[] = [];
  for (const text of texts) {
    // The file is written behind the server, by the process that started the stack, so its last
    // line can be one that process has not finished writing: only the lines a newline ends count.
    for (const line of text.slice(0, text.lastIndexOf("\n") + 1).split("\n")) {
      if (!line.includes(accessMessage)) continue;
      const method = attribute(line, "method");
      const path = attribute(line, "path");
      const status = Number(attribute(line, "status"));
      if (method === undefined || path === undefined || !Number.isInteger(status)) continue;
      lines.push({ method, path, status });
    }
  }
  return lines;
}
