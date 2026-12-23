import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { runDispatchCli } from "../dispatch-cli";

export interface DispatchRun {
  readonly code: number;
  readonly stdout: string;
  readonly bytes: Uint8Array;
  readonly stderr: string;
  readonly stdinReads: number;
}

export async function dispatch(
  argv: readonly string[],
  env: Record<string, string | undefined>,
  stdin: string,
  cwd: string
): Promise<DispatchRun> {
  const written: Uint8Array[] = [];
  let stderr = "";
  let stdinReads = 0;
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      written.push(new TextEncoder().encode(text));
    },
    stdoutBytes: (bytes) => {
      written.push(bytes.slice());
    },
    stderr: (text) => {
      stderr += text;
    },
    readText: (path) => {
      if (path !== "-") return readFileSync(resolve(cwd, path), "utf8");
      stdinReads += 1;
      return stdin;
    },
    cwd,
  });
  const bytes = new Uint8Array(Buffer.concat(written));
  return { code, stdout: new TextDecoder().decode(bytes), bytes, stderr, stdinReads };
}
