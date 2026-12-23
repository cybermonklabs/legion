import { join, resolve } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { DISPATCH_COMMAND_SOURCE_USER_AGENT, runDispatchCli } from "../src/dispatch-cli";
import { readFileText } from "../src/dispatch-file-text";

export async function runConfigCli(
  args: readonly string[],
  home: string,
  origin: string,
  session: string,
  legionIssue?: string
) {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    args,
    {
      HOME: home,
      XDG_CONFIG_HOME: join(home, "config"),
      PATH: process.env.PATH ?? "",
      DISPATCH_URL: origin,
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_STATE_DIR: home,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: session,
      LEGION_ISSUE: legionIssue,
    },
    {
      cwd: home,
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => readFileText(path === "-" ? path : resolve(home, path)),
      userAgent: DISPATCH_COMMAND_SOURCE_USER_AGENT,
    }
  );
  return { code, stdout, stderr };
}
