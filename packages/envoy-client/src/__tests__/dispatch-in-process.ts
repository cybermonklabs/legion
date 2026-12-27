import { resolve } from "node:path";
import { dispatchCommandUserAgent, runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { readFileText } from "../dispatch-file-text";
import { forgetShownPictures } from "../dispatch-picture-tools";
import { SESSION_VARIABLES } from "../dispatch-session-directory";

export async function dispatch(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>,
  stdin: string,
  cwd: string
): Promise<{ code: number; stdout: string; stderr: string }> {
  const stdout: Buffer[] = [];
  const stderr: Buffer[] = [];
  resetAdviceMemory();
  for (const variable of SESSION_VARIABLES) {
    const sessionId = env[variable];
    if (sessionId !== undefined) forgetShownPictures(sessionId);
  }
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      stdout.push(Buffer.from(text));
    },
    stdoutBytes: (bytes) => {
      stdout.push(Buffer.from(bytes));
    },
    stderr: (text) => {
      stderr.push(Buffer.from(text));
    },
    readText: (path) =>
      readFileText(path === "-" ? path : resolve(cwd, path), () => Buffer.from(stdin)),
    cwd,
    userAgent: dispatchCommandUserAgent(new URL("../../bin/dispatch.ts", import.meta.url).href),
  });
  const decoder = new TextDecoder();
  return {
    code,
    stdout: decoder.decode(Buffer.concat(stdout)),
    stderr: decoder.decode(Buffer.concat(stderr)),
  };
}
