import { get, type IncomingMessage } from "node:http";
import { text } from "node:stream/consumers";
import { stackIndex, stacksVariable } from "./harness-ports";

export const stackSocketVariable = "DISPATCH_E2E_STACK_SOCKET";

export async function loadWorkerStack(): Promise<void> {
  const socketPath = process.env[stackSocketVariable];
  if (!socketPath || process.env.TEST_PARALLEL_INDEX === undefined) return;
  const index = stackIndex();
  const { promise, resolve, reject } = Promise.withResolvers<IncomingMessage>();
  get({ socketPath, path: `/${index}` }, resolve).once("error", reject);
  const response = await promise;
  const body = await text(response);
  if (response.statusCode !== 200) throw new Error(`Dispatch stack ${index}: ${body}`);
  const manifest = Array.from({ length: index + 1 }, () => ({}));
  manifest[index] = JSON.parse(body);
  process.env[stacksVariable] = JSON.stringify(manifest);
}
