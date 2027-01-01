import { runTaskStartCommand } from "../../../../envoy-client/src/dispatch-launcher-task-start-command";
import { runReportCommand } from "../../../../envoy-client/src/dispatch-launcher-report";
import type { LauncherCliIo } from "../../../../envoy-client/src/dispatch-launcher-cli-shared";
import { readSavedRequest } from "../../../../envoy-client/src/dispatch-saved-request";
import { join } from "node:path";

const env = process.env;
let observed: { status: number; key: string; request: string; body: string } | undefined;
let text = "";
const io: LauncherCliIo = {
  stdout: (value) => { text += value; },
  stderr: (value) => { process.stderr.write(value); },
  fetchImpl: async (input, init) => {
    const key = new Headers(init?.headers).get("Idempotency-Key") ?? "";
    const request = typeof init?.body === "string" ? init.body : "";
    if (env.LEGION_TEST_WORKER_COMMAND === "report") {
      const saved = readSavedRequest(join(env.LEGION_TEST_WORKER_SAVED ?? "", `${key}.json`));
      if (saved.key !== key || saved.body !== request) {
        throw new Error("the first report request differs from the saved file");
      }
    }
    const response = await fetch(input, init);
    if (!response.ok) return response;
    observed = {
      status: response.status,
      key,
      request,
      body: await response.clone().text(),
    };
    if (env.LEGION_TEST_LOSE_REPLY === "true") {
      process.stdin.resume();
      console.log(JSON.stringify(observed));
      await new Promise(() => {});
    }
    return response;
  },
};
const code = env.LEGION_TEST_WORKER_COMMAND === "task"
  ? await runTaskStartCommand(["task", "start"], env, io)
  : await runReportCommand(["--body", JSON.stringify({
    summary: "The plan is ready.",
    body: JSON.stringify({ note: "The plan is ready." }),
  })], env, io);
console.log(JSON.stringify({ ...observed, text }));
process.exit(code);
