import { type DispatchToolSpec, handoffValidation, ISSUE_REFERENCE } from "./shared";

export function dispatch_handoff_read() {
  return {
    name: "dispatch_handoff_read",
    order: 6100,
    example: { issue: "DSP-1", phase: "implement" },
    description:
      "Read a handoff for one phase of an issue, even if the issue is closed. " +
      "The first line names its phase, version, ID, writer session and time. The stored body follows without changes. " +
      "HANDOFF_NOT_FOUND means the phase or version has no handoff. Check the phase or omit --version to try the latest.",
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
}
