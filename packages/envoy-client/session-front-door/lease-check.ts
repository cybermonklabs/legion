import { parseArgs } from "node:util";
import { ANSWER_MS, FrontDoorClient, FrontDoorConfigError, type LeaseAnswer } from "./client";
import { commandFailure, readHolder } from "./command-config";
import { holderFile } from "./leases";

const usage = "Usage: omp-session-store-lease-check --session <id>";

async function main(): Promise<number> {
  const { values } = parseArgs({
    options: { session: { type: "string" }, help: { type: "boolean" } },
  });
  if (values.help) {
    console.log(usage);
    return 0;
  }
  if (!values.session) throw new FrontDoorConfigError(usage);
  const client = FrontDoorClient.fromEnv(process.env);
  const holder = await readHolder(holderFile(process.env));
  try {
    const result = await client.reply<LeaseAnswer>(
      "lease",
      JSON.stringify({
        sessionId: values.session,
        holder,
        clientTimeMs: Date.now(),
      }),
      { signal: AbortSignal.timeout(ANSWER_MS) }
    );
    if (
      result.status === 200 &&
      typeof result.body.held === "boolean" &&
      typeof result.body.mine === "boolean"
    ) {
      return result.body.held && result.body.mine ? 0 : 3;
    }
    return result.status >= 500 || result.status === 200 ? 4 : 3;
  } catch (error) {
    if (error instanceof FrontDoorConfigError) throw error;
    return 4;
  }
}

if (import.meta.main)
  process.exitCode = await main().catch((error: unknown) =>
    error instanceof TypeError
      ? commandFailure(new FrontDoorConfigError(usage))
      : commandFailure(error)
  );
