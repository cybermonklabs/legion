import { DELIVERY_CAPABILITIES } from "./dispatch-api-constants";
import { checkGoDepth } from "./envoy-native-text";

export function frameDeliveryMode(payload: string | undefined): string {
  if (payload === undefined) return "";
  let parsed: unknown;
  try {
    checkGoDepth(payload);
    parsed = JSON.parse(payload);
  } catch {
    return "";
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return "";
  const top = parsed as { readonly delivery?: unknown };
  if (!Object.hasOwn(top, "delivery")) return "";
  if (Object.keys(top).some((key) => key !== "delivery" && key.toLowerCase() === "delivery")) {
    throw new Error("delivery key has an ambiguous case-variant sibling");
  }
  const delivery = top.delivery;
  if (typeof delivery !== "object" || delivery === null || Array.isArray(delivery)) {
    throw new Error("delivery is present but not a JSON object");
  }
  if (Object.keys(delivery).some((key) => key !== "mode" && key.toLowerCase() === "mode")) {
    throw new Error("delivery.mode key has an ambiguous case-variant sibling");
  }
  const { mode } = delivery as { readonly mode?: unknown };
  if (!DELIVERY_CAPABILITIES.some((known) => known === mode)) {
    throw new Error("delivery.mode is missing or is not a delivery mode");
  }
  return mode as string;
}
