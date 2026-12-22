/** The preview's Dispatch: the browser suite's harness (e2e/harness-start.ts), with its dev
 *  sign-in, its fake Envoy and fake GitHub, on an emptied database, left running until SIGTERM.
 *  serve-pod.sh starts it with DISPATCH_E2E_PORT, DATABASE_URL and DISPATCH_E2E_SERVER_BIN set;
 *  preview-copy.ts fills it through its API. The line `PREVIEW-DISPATCH <ports>` says it serves. */
import { type Harness, startHarness } from "../harness-start";
import { databaseUrlRefusal } from "../local-instance-support";

const stop = new AbortController();
const stopped = Promise.withResolvers<void>();
for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.on(signal, () => {
    stop.abort();
    stopped.resolve();
  });
}

let harness: Harness | undefined;
let exitCode = 0;
try {
  const refusal = databaseUrlRefusal(process.env.DATABASE_URL ?? "");
  if (refusal !== undefined) throw new Error(refusal);
  harness = await startHarness({
    logDir: process.env.PREVIEW_LOG_DIR || undefined,
    signal: stop.signal,
  });
  // The e2e modules read the harness's ports when they are first imported, so reset.ts can be
  // imported only once the harness has set them: a static import would read none.
  Object.assign(process.env, harness.env);
  const { resetDatabase } = await import("../reset");
  await resetDatabase();
  console.log(`PREVIEW-DISPATCH ${JSON.stringify(harness.env)}`);
  await Promise.race([harness.firstExit(), stopped.promise]);
} catch (error) {
  if (!stop.signal.aborted) {
    console.error(
      `PREVIEW-FAILED instance: ${error instanceof Error ? error.message : String(error)}`
    );
    exitCode = 1;
  }
}
await harness?.stop();
process.exit(exitCode);
