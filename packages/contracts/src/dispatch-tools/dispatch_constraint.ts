import {
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  REASONING_WRITE_RULE,
  reasoningVisibility,
} from "./shared";

export const dispatch_constraint = {
  name: "dispatch_constraint",
  order: 6800,
  example: {
    issue: "DSP-1",
    standard: "RFC 9110",
    reference: "section 9.2.2, idempotent methods",
  },
  description:
    "Write one constraint under an issue: what forced a requirement from outside the " +
    "conversation. A constraint is a standard with its reference (standard, reference), or a " +
    "measurement with its value and where it was taken (measurement, value, taken_where); a " +
    "call that is neither, leaves out a field of its shape, or names fields of both is " +
    "refused with 400 CONSTRAINT_INPUT. Point a requirement of the issue's spec at it with " +
    "dispatch pointer (kind constrained_by). The result names the constraint's " +
    "dispatch://constraint/<uuid> address; dispatch constraints lists the issue's constraints. " +
    `${REASONING_WRITE_RULE} ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    standard: z.string({ min: 1 }).describe("The standard, with reference.").optional(),
    reference: z
      .string({ min: 1 })
      .describe("Where in the standard the requirement comes from.")
      .optional(),
    measurement: z
      .string({ min: 1 })
      .describe("What was measured, with value and taken_where.")
      .optional(),
    value: z.string({ min: 1 }).describe("The value the measurement read.").optional(),
    taken_where: z
      .string({ min: 1 })
      .describe("Where, and on what, the measurement was taken.")
      .optional(),
    visibility: reasoningVisibility(z, "the constraint is"),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
