import { accessSync, constants, existsSync, readFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { fileURLToPath } from "node:url";
import { z } from "zod";
import { type Supervisor, startCheck, startRefusal, watchOutput } from "./local-instance-support";
import { stackValue } from "./harness-ports";

const starter = fileURLToPath(
  new URL("../../envoy/scripts/standalone-harness.sh", import.meta.url)
);
const cwd = fileURLToPath(new URL("..", import.meta.url));
const numericPort = /^\d+$/;
const settings = z.object({
  DISPATCH_HARNESS_URL: z.string().regex(/^tcp:\/\/127\.0\.0\.1:[1-9]\d*$/),
  DISPATCH_HARNESS_TOKEN_FILE: z.string(),
  DISPATCH_HARNESS_READER_DSN_FILE: z.string(),
  DISPATCH_MCP_URL: z.string().regex(/^http:\/\/127\.0\.0\.1:[1-9]\d*\/api\/v2\/mcp$/),
});

export function browserLegionSettings() {
  const file = stackValue(process.env, "DISPATCH_E2E_HARNESS_SETTINGS");
  if (!file) throw new Error("this browser stack did not publish its Legion harness settings");
  return settings.parse(JSON.parse(readFileSync(file, "utf8")));
}

export function legionHarnessBinary(env: NodeJS.ProcessEnv): string | undefined {
  if (env.DISPATCH_E2E_LEGION_HARNESS === undefined || env.DISPATCH_E2E_LEGION_HARNESS === "0") {
    return undefined;
  }
  if (
    env.DISPATCH_E2E_LEGION_HARNESS !== "1" ||
    env.PLAYWRIGHT_BASE_URL ||
    (env.DISPATCH_E2E_PROCESSES ?? "1") !== "1"
  ) {
    throw new Error("DISPATCH_E2E_LEGION_HARNESS=1 needs one local Dispatch browser process");
  }
  const binary = env.DISPATCH_E2E_LEGION_HARNESS_BIN;
  if (binary === undefined || !isAbsolute(binary)) {
    throw new Error(
      "DISPATCH_E2E_LEGION_HARNESS_BIN must name an absolute prebuilt legion-harness"
    );
  }
  accessSync(binary, constants.X_OK);
  return binary;
}

export async function startLegionHarness(
  supervisor: Supervisor,
  binary: string,
  directory: string,
  database: string | undefined,
  modelPort: string | undefined,
  dispatchPort: string | undefined
): Promise<string> {
  if (
    !database ||
    !modelPort ||
    !numericPort.test(modelPort) ||
    !dispatchPort ||
    !numericPort.test(dispatchPort)
  ) {
    throw new Error(
      "the browser Legion fixture needs its local database, model port and held Dispatch port"
    );
  }
  const started = supervisor.startPiped(
    "the browser Legion harness",
    [
      "bash",
      starter,
      directory,
      binary,
      "together",
      `http://127.0.0.1:${modelPort}`,
      `http://127.0.0.1:${dispatchPort}`,
    ],
    cwd,
    { PATH: process.env.PATH, HARNESS_ADMIN_DSN: database }
  );
  const watched = watchOutput(started, undefined, () => {});
  const check = startCheck(watched, supervisor, "the browser Legion harness", (reason) =>
    startRefusal(watched, `the browser Legion harness ${reason}`)
  );
  const file = join(directory, "settings.json");
  const deadline = Date.now() + 45_000;
  while (!existsSync(file)) {
    if (Date.now() >= deadline)
      throw startRefusal(watched, "the browser Legion harness did not report settings");
    await check("reported its settings");
  }
  settings.parse(JSON.parse(readFileSync(file, "utf8")));
  return file;
}
