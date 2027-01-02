import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import { rfc3339Millis } from "../rfc3339";
import { WaitingGapSchema } from "./records";

export const LedgerEntrySchema = /* @__PURE__ */ lazySchema("LedgerEntrySchema", () =>
  z.object({
    event_id: z.string().min(1).optional(),
    dedupe_key: z.string().min(1).optional(),
    at: z.number(),
  })
);

export type LedgerEntry = z.infer<typeof LedgerEntrySchema>;

export const LedgerStateSchema = z.object({
  topics: z.array(z.string()).default([]),
  asked: z.array(z.string()).optional(),
  unfollowed: z.array(z.string()).optional(),
  unreleasedShortKeys: z.array(z.string()).optional(),
  rowTaken: z.literal(true).optional(),
});

export type LedgerState = z.infer<typeof LedgerStateSchema>;

export const LedgerSnapshotSchema = /* @__PURE__ */ lazySchema("LedgerSnapshotSchema", () =>
  z.object({
    state: LedgerStateSchema.optional(),
    ledger: z.array(LedgerEntrySchema),
  })
);

export type LedgerSnapshot = z.infer<typeof LedgerSnapshotSchema>;

export const ConsumerDeliverySnapshotSchema = z.object({
  resume: z
    .object({ stream_id: z.string().min(1), seq: z.number().int().nonnegative() })
    .optional(),
  gap_floor: z.number().int().nonnegative().optional(),
  gap_pending: z.boolean().optional(),
  waiting_gap: z.union([z.undefined(), z.lazy(() => WaitingGapSchema)]).optional(),
  gap_notice_id: z.string().optional(),
  gap_keys: z.array(z.string()).optional(),
  follows: z.record(z.string(), z.number()).default({}),
  ended: z.record(z.string(), z.number()).optional(),
  drain: z
    .object({
      owed: z.array(
        z.object({
          seq: z.number().int().positive(),
          subject: z.string().min(1),
          stored_at: z.string().refine((value) => rfc3339Millis(value) !== undefined),
        })
      ),
    })
    .optional(),
});

export type ConsumerDeliverySnapshot = z.infer<typeof ConsumerDeliverySnapshotSchema>;
