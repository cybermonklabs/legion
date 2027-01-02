import type { Stack } from "./harness-pool";

export const privateStackRequest = "dispatch-cross-build-stack";
export const privateStackAccepted = "dispatch-cross-build-stack-accepted";
const browserExitKind = "dispatch-cross-build-browser-exit";
export const previousPgTemplateVariable = "DISPATCH_E2E_PREVIOUS_PG_TEMPLATE";
export const previousPgKeyVariable = "DISPATCH_E2E_PREVIOUS_PG_KEY";
export const previousPgDigestVariable = "DISPATCH_E2E_PREVIOUS_PG_DIGEST";
export const supervisedStackVariable = "DISPATCH_E2E_SUPERVISED_STACK";

export async function receivePrivateStack(ports: readonly string[]): Promise<Stack> {
  const send = process.send?.bind(process);
  if (!process.connected || send === undefined) {
    throw new Error("The cross-build browser runner has no private stack supervisor");
  }
  const reply = Promise.withResolvers<Stack>();
  const disconnected = () => {
    reply.reject(new Error("The cross-build stack supervisor exited before sending its stack"));
  };
  const message = (value: unknown): void => {
    if (value === null || typeof value !== "object" || !("kind" in value)) return;
    if (value.kind !== privateStackRequest) return;
    if (!("stack" in value) || !validStack(value.stack, ports)) {
      reply.reject(new Error("The cross-build supervisor sent an invalid private stack"));
      return;
    }
    reply.resolve(value.stack);
  };
  process.on("message", message);
  process.once("disconnect", disconnected);
  try {
    send(privateStackRequest, (error) => {
      if (error) reply.reject(error);
    });
    const stack = await reply.promise;
    await new Promise<void>((resolve, reject) => {
      send(privateStackAccepted, (error) => (error ? reject(error) : resolve()));
    });
    process.once("exit", (code) => {
      if (process.connected) send({ kind: browserExitKind, code });
    });
    return stack;
  } finally {
    process.off("message", message);
    process.off("disconnect", disconnected);
  }
}

export function browserExitCode(value: unknown): number | undefined {
  if (value === null || typeof value !== "object" || !("kind" in value)) return undefined;
  if (value.kind !== browserExitKind || !("code" in value)) return undefined;
  return typeof value.code === "number" ? value.code : undefined;
}

function validStack(value: unknown, ports: readonly string[]): value is Stack {
  return (
    value !== null &&
    typeof value === "object" &&
    "index" in value &&
    value.index === 0 &&
    "env" in value &&
    value.env !== null &&
    typeof value.env === "object" &&
    "DATABASE_URL" in value.env &&
    typeof value.env.DATABASE_URL === "string" &&
    value.env.DATABASE_URL.length > 0 &&
    ports.every((name) => {
      const port = (value.env as Record<string, unknown>)[name];
      return typeof port === "string" && /^[1-9]\d{0,4}$/.test(port) && Number(port) <= 65_535;
    }) &&
    Object.values(value.env).every((item) => typeof item === "string")
  );
}
