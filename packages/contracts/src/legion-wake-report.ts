import { z } from "zod";
import { isNativeSessionId } from "./envoy-native-subjects";
import { checkGoDepth } from "./envoy-native-text";
import { lazySchema } from "./lazy-schema";

export const DELIVERY_READY_KIND = "delivery_ready";

export const DELIVERY_READY_PATHS = ["new", "old"] as const;

export type DeliveryReadyPath = (typeof DELIVERY_READY_PATHS)[number];

export const DeliveryReadyReportSchema = /* @__PURE__ */ lazySchema(
  "DeliveryReadyReportSchema",
  () =>
    z.object({
      kind: z.literal(DELIVERY_READY_KIND),
      at: z.number().int().positive(),
      path: z.enum(DELIVERY_READY_PATHS),
      session: z.string().refine(isNativeSessionId, {
        message: "not a session id of the native path",
      }),
      missing_since: z.number().int().positive().optional(),
    })
);

export type DeliveryReadyReport = z.infer<typeof DeliveryReadyReportSchema>;

export type DeliveryReadyRefusedField = keyof DeliveryReadyReport | "payload";

export class DeliveryReadyRefusal extends Error {
  constructor(
    readonly field: DeliveryReadyRefusedField,
    reason: string
  ) {
    super(`${DELIVERY_READY_KIND} report: ${field}: ${reason}`);
    this.name = "DeliveryReadyRefusal";
  }
}

export function parseDeliveryReadyReport(payload: string): DeliveryReadyReport {
  try {
    checkGoDepth(payload);
  } catch {
    throw new DeliveryReadyRefusal("payload", "nested deeper than encoding/json reads");
  }
  let value: unknown;
  try {
    value = JSON.parse(payload);
  } catch (error) {
    throw new DeliveryReadyRefusal("payload", (error as Error).message);
  }
  const read = DeliveryReadyReportSchema.safeParse(value);
  if (read.success) return read.data;
  const [issue] = read.error.issues;
  const field = issue?.path[0] as keyof DeliveryReadyReport | undefined;
  throw new DeliveryReadyRefusal(field ?? "payload", `${issue?.message}`);
}
