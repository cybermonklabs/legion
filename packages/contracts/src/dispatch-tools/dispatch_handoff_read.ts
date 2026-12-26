import { type DispatchToolSpec, handoffValidation, ISSUE_REFERENCE } from "./shared";

export const dispatch_handoff_read = {
  name: "dispatch_handoff_read",
  order: 6100,
  example: { issue: "DSP-1", phase: "implement" },
  description:
    "Read the newest handoff recorded for one phase of an issue, or the version you name: one " +
    "line naming the phase, version, id, the session that wrote it and when, then the body " +
    "exactly as stored. A closed issue's handoffs read too. A phase with no handoff, or no " +
    `such version, is 404 HANDOFF_NOT_FOUND. ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    phase: z
      .string()
      .describe("The handoff's phase: a lowercase slug such as plan, implement, test or review."),
    version: z
      .number({ int: true, min: 1 })
      .describe("The version to read, from 1; omit it to read the newest.")
      .optional(),
  }),
  validation: handoffValidation,
  strict: true,
} as const satisfies DispatchToolSpec;
