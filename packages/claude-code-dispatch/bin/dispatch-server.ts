import { scrubProcessStreams } from "@legion/contracts/held-secrets";
import { runDispatchServer } from "../src/dispatch-server";

scrubProcessStreams();

try {
  await runDispatchServer();
  process.exit(0);
} catch (error) {
  const message = error instanceof Error ? error.message : "unknown dispatch server failure";
  process.stderr.write(`Dispatch server failed: ${message}\n`);
  process.exit(1);
}
