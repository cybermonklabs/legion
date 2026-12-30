import { z } from "zod";
import {
  coverageSchema,
  issueKeySchema,
  pageSchema,
  receiptSchema,
  timestampSchema,
} from "../../../shared/contract";
import { pullRepoSchema } from "../pulls/contract";

export const stuckOverviewPath = "/api/overview/stuck";
export const stuckInactivityMs = 2 * 3_600_000;

const words = z.string().min(1);
const nextActorSchema = z.strictObject({
  label: words.nullable(),
  href: words.nullable(),
  reason: words.nullable(),
});
const rowSchema = z.strictObject({
  item: z.discriminatedUnion("kind", [
    z.strictObject({
      kind: z.literal("issue"),
      key: issueKeySchema,
      title: words.nullable(),
      href: words,
    }),
    z.strictObject({
      kind: z.literal("pull"),
      repo: pullRepoSchema,
      number: z.int().positive(),
      title: words.nullable(),
      href: words,
      issueKeys: z.array(issueKeySchema),
    }),
  ]),
  lastMovedAt: timestampSchema,
  waitsOn: z.strictObject({
    kind: z.enum([
      "blocker",
      "check",
      "changes_requested",
      "queue",
      "ask",
      "review",
      "unclaimed",
      "unknown",
    ]),
    label: words,
    since: timestampSchema.nullable(),
    href: words.nullable(),
    reason: words.nullable(),
    timeReason: words.nullable(),
  }),
  nextActor: nextActorSchema,
});

export const stuckOverviewSchema = pageSchema(rowSchema).extend({
  receipt: receiptSchema,
  asOf: timestampSchema,
  observedAt: timestampSchema,
  inactivityMs: z.literal(stuckInactivityMs),
  total: z.int().nonnegative().nullable(),
  recordedCount: z.int().nonnegative(),
  coverage: z.array(coverageSchema),
});

export type StuckOverview = z.infer<typeof stuckOverviewSchema>;
