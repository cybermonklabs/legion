import {
  DeliveryTakeReasonSchema,
  DeliveryTakeToolRecordSchema,
  TAKEN_TOOL_NAME_MAX_BYTES,
  TAKEN_TOOL_NAMES_MAX,
} from "@legion/contracts"
import { z } from "zod"

export const InboxTakenReportSchema = z.object({
  reason: DeliveryTakeReasonSchema,
  tools: z
    .array(
      z
        .string()
        .min(1)
        .refine((name) => Buffer.byteLength(name) <= TAKEN_TOOL_NAME_MAX_BYTES),
    )
    .max(TAKEN_TOOL_NAMES_MAX)
    .exactOptional(),
  tool_record: DeliveryTakeToolRecordSchema.exactOptional(),
  turn_ended: z.boolean().exactOptional(),
  history_lost: z.boolean().exactOptional(),
})

export type InboxTakenReport = z.output<typeof InboxTakenReportSchema>
