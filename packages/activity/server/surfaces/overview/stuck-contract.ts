import { z } from "zod";
import {
  issueKeySchema,
  pageSchema,
  receiptSchema,
  timestampSchema,
} from "../../../shared/contract";
import { pullRepoSchema } from "../pulls/contract";

export const stuckOverviewPath = "/api/overview/stuck";
export const stuckInactivityMs = 2 * 3_600_000;

const words = z.string().min(1);
/**
 * Who acts next on a line. `basis` says why the records name that actor. `reason` names a fact
 * the records lack: with `label` null it says why no actor is named.
 */
const nextActorSchema = z.strictObject({
  label: words.nullable(),
  href: words.nullable(),
  basis: words.nullable(),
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
  /** The record that moved the item at `lastMovedAt`. */
  lastMovedBy: words,
  /** A fact the records lack that can make `lastMovedAt` too early. */
  lastMovedReason: words.nullable(),
  waitsOn: z.strictObject({
    kind: z.enum([
      "blocker",
      "check",
      "changes_requested",
      "queue",
      "merge",
      "ask",
      "review",
      "agent",
      "unclaimed",
      "none",
    ]),
    label: words,
    since: timestampSchema.nullable(),
    /** What `since` is the time of. */
    sinceBasis: words.nullable(),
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
  /** The records that count as movement, for issues and for pull requests. */
  movement: z.strictObject({ issues: words, pulls: words }),
  total: z.int().nonnegative().nullable(),
  /**
   * The listed items, or null when the records cannot establish which items belong to the
   * selection (an experiment, issue records that lost their visibility proof, or an issue-snapshot
   * receipt that does not prove the selection's issues while none is recorded); nothing is listed then.
   */
  recordedCount: z.int().nonnegative().nullable(),
  /** Why `total` (or `recordedCount`) is not given, shown beside `recordedCount`. */
  countReason: words,
  /** Facts about the whole page that the records lack, shown beside `recordedCount`. */
  notes: z.array(words),
});

export type StuckOverview = z.infer<typeof stuckOverviewSchema>;
