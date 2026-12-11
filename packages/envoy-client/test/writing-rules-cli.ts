import { readFileSync } from "node:fs";
import { runDispatchCli } from "../src/dispatch-cli";
import { rulesArguments, writingRulesEnvironment } from "./writing-rules";

export async function rulesCli(
  root: string,
  url: string,
  options: {
    readonly args?: readonly string[];
    readonly env?: Record<string, string>;
    readonly fetchImpl?: typeof fetch;
  } = {}
) {
  let stdout = "",
    stderr = "";
  const code = await runDispatchCli(
    options.args ?? rulesArguments,
    writingRulesEnvironment(root, url, options.env),
    {
      cwd: root,
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => readFileSync(path, "utf8"),
      ...(options.fetchImpl === undefined ? {} : { fetchImpl: options.fetchImpl }),
    }
  );
  return { code, stdout, stderr };
}
