import { shellQuote } from "@legion/envoy-client/shell-quote";
import { startStacks, stopStacks } from "./harness-pool";
import { armsStopListener } from "./signal-ignores";

const stopSignals = ["SIGINT", "SIGHUP", "SIGQUIT"] as const;
const interrupted = Promise.withResolvers<void>();
for (const signal of stopSignals) {
  if (armsStopListener(signal)) process.on(signal, () => interrupted.resolve());
}
const [stack] = await startStacks(1);
for (const [variable, value] of Object.entries(stack.env)) {
  console.log(`export ${variable}=${shellQuote(value)}`);
}
console.log("export DISPATCH_E2E_REUSE_SERVERS=1");

await interrupted.promise;
await stopStacks(false);
