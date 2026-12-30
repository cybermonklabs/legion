import {
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  REASONING_WRITE_RULE,
  reasoningVisibility,
} from "./shared";

export function dispatch_constraint() {
  return {
    name: "dispatch_constraint",
    order: 6800,
    example: {
      issue: "DSP-1",
      standard: "RFC 9110",
      reference: "section 9.2.2, idempotent methods",
    },
    description:
      "Record an external standard or measurement that constrains a requirement. " +
      "Pass --standard and --reference, or --measurement, --value and --taken-where. Use one complete set. " +
      "The response gives the address, dispatch://constraint/<uuid>. " +
      "Link a spec requirement to it with dispatch pointer --kind constrained_by. " +
      `Read the issue's constraints with dispatch constraints. ${REASONING_WRITE_RULE}`,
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
}
