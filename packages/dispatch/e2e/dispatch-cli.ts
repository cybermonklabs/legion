import { execFileSync, spawn } from "node:child_process";
import { isAbsolute } from "node:path";
import { fileURLToPath } from "node:url";

import { baseUrl, e2eAgentToken } from "./api";
import { cliTranspilerCacheEnv } from "./cli-transpiler-cache";

export const dispatchEntry = fileURLToPath(
  new URL("../../envoy-client/bin/dispatch.ts", import.meta.url)
);

export const cliSession = "e2e-dispatch-cli";

let bun: string | undefined;
function bunExecutable(): string {
  if (bun === undefined) {
    const found = execFileSync("bun", ["-e", "console.log(process.execPath)"], {
      encoding: "utf8",
    }).trim();
    if (!isAbsolute(found))
      throw new Error(`bun named no executable of its own: ${JSON.stringify(found)}`);
    bun = found;
  }
  return bun;
}

export interface CliRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

export function runDispatch(
  args: readonly string[],
  home: string,
  {
    token = e2eAgentToken,
    session = cliSession,
    stdin,
  }: { readonly token?: string; readonly session?: string; readonly stdin?: Uint8Array } = {}
): Promise<CliRun> {
  const argv = [dispatchEntry, ...args];
  const options = {
    cwd: home,
    env: {
      PATH: process.env.PATH ?? "",
      HOME: home,
      DISPATCH_STATE_DIR: home,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: session,
      DISPATCH_URL: baseUrl,
      DISPATCH_TOKEN: token,
      ...cliTranspilerCacheEnv(),
    },
  };
  const child =
    stdin === undefined
      ? spawn(bunExecutable(), argv, { ...options, stdio: ["ignore", "pipe", "pipe"] })
      : spawn(bunExecutable(), argv, { ...options, stdio: ["pipe", "pipe", "pipe"] });
  const finished = Promise.withResolvers<CliRun>();
  if (child.stdin !== null) {
    child.stdin.once("error", finished.reject);
    child.stdin.end(stdin);
  }
  let stdout = "";
  let stderr = "";
  child.stdout.setEncoding("utf8");
  child.stdout.on("data", (chunk: string) => {
    stdout += chunk;
  });
  child.stderr.setEncoding("utf8");
  child.stderr.on("data", (chunk: string) => {
    stderr += chunk;
  });
  child.once("error", finished.reject);
  child.once("close", (code) => finished.resolve({ code: code ?? -1, stdout, stderr }));
  return finished.promise;
}
