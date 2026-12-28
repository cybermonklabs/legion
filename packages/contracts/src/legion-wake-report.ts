import { z } from "zod";
import { isNativeSessionId } from "./envoy-native-subjects";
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

export function parseDeliveryReadyReport(payload: string): DeliveryReadyReport {
  const read = DeliveryReadyReportSchema.safeParse(JSON.parse(payload));
  if (read.success) return read.data;
  const [issue] = read.error.issues;
  const field = issue?.path.join(".") || "the payload";
  throw new Error(`${DELIVERY_READY_KIND} report: ${field}: ${issue?.message}`);
}
