import { z } from "zod";
import { issueKeySchema, timestampSchema } from "../../../../shared/contract";

export const pullTitleMentionsSchema = z.strictObject({
  rows: z.array(
    z.strictObject({
      repository: z.string().min(1),
      number: z.int().positive(),
      title: z.string().min(1),
      mentionedIssueKeys: z.array(issueKeySchema).min(1),
      creditedIssueKey: issueKeySchema,
      mergedAt: timestampSchema,
      href: z.url(),
    })
  ),
  reason: z.string().min(1).nullable(),
});

export type PullTitleMentions = z.infer<typeof pullTitleMentionsSchema>;
