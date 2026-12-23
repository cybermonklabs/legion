// Apart from `./legion-inbox` so that the turn state, which the session hooks read, can save a
// report without reaching the inbox's sockets.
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

/** The bridge's report of a take whose transcript record is missing, on a `transcript_unread`
 *  answer or line, or on a `taken` line: Claude Code took the Send, proved by evidence other than
 *  its row. The session posts it to Dispatch as the attempt's taken receipt in place of, or over,
 *  the cannot-tell reply (`DeliveryTake` in `@legion/contracts`, whose fields, words and limits it
 *  carries). A report past those limits, which Dispatch would refuse, reads as none, and the
 *  session posts the cannot-tell reply, or nothing over it. */
export type InboxTakenReport = z.output<typeof InboxTakenReportSchema>
