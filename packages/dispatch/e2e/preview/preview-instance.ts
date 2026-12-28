import { seedEval } from "../harness-eval-seed";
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
  Object.assign(process.env, harness.env);
  const evalBinary = process.env.PREVIEW_CANARY_EVAL_BIN;
  if (evalBinary !== undefined) {
    await seedEval(process.env, stop.signal, evalBinary);
    console.log("PREVIEW-EVAL-SEEDED");
  } else {
    const { resetDatabase } = await import("../reset");
    await resetDatabase();
  }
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
