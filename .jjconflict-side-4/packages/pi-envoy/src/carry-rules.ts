import { messageFor } from "@legion/envoy-client/errors";

export function declareNoCarry(
  host: object,
  kinds: readonly string[],
  warn: (message: string, detail: Readonly<Record<string, unknown>>) => void
): void {
  const register: unknown = Reflect.get(host, "registerCarryRule");
  if (typeof register !== "function") return;
  for (const name of kinds) {
    try {
      Reflect.apply(register, host, [name, "none"]);
    } catch (error) {
      warn("envoy: the host refused a carry rule; its resume records copy that kind whole", {
        name,
        error: messageFor(error),
      });
    }
  }
}
