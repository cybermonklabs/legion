import { DELIVERY_RANK_INPUT_RULE, type DispatchToolSpec, projectKeyValidation } from "./shared";

export function dispatch_delivery_rank() {
  return {
    name: "dispatch_delivery_rank",
    order: 4700,
    example: { body: { issues: ["CORE-1", "OPS-2"] } },
    description:
      "Read the delivery rank of the issues that you name, from one snapshot, as JSON. " +
      'With --project, pass a body such as {"returned":["CORE-1"],"starting":["CORE-2"]}. ' +
      "Add holding and waiting if needed. " +
      'Without --project, pass only issues, as in {"issues":["CORE-1","OPS-2"]}. ' +
      "Dispatch checks keys, duplicates, waiting membership and input bounds. " +
      "It returns a complete decision or unread with a reason. Neither form writes anything.",
    arguments: (z) => ({
      project: z
        .string()
        .describe("Project key whose delivery rank to read; omit to rank keys of any projects.")
        .optional(),
      body: z
        .object(
          {
            returned: z
              .array(z.string())
              .optional()
              .describe("Issue keys of work that returned, in queue order; required with project."),
            starting: z
              .array(z.string())
              .optional()
              .describe("Issue keys of new starts; required with project."),
            holding: z
              .array(z.string())
              .optional()
              .describe("Issue keys that already hold a slot; only with project."),
            waiting: z
              .array(z.string())
              .optional()
              .describe("Keys in returned or starting that wait for a slot; only with project."),
            issues: z
              .array(z.string())
              .optional()
              .describe(
                "Issue keys of any projects; required without project and forbidden with it."
              ),
          },
          { strict: true }
        )
        .describe(
          "The route's JSON request body. Use --body-json or --body-json-file (- reads stdin)."
        ),
    }),
    validation: {
      check: (value) => {
        const { project, body } = value as {
          readonly project?: string;
          readonly body: {
            readonly issues?: unknown;
            readonly returned?: unknown;
            readonly starting?: unknown;
            readonly holding?: unknown;
            readonly waiting?: unknown;
          };
        };
        return project === undefined
          ? body.issues !== undefined &&
              body.returned === undefined &&
              body.starting === undefined &&
              body.holding === undefined &&
              body.waiting === undefined
          : projectKeyValidation.check(value) &&
              body.returned !== undefined &&
              body.starting !== undefined &&
              body.issues === undefined;
      },
      message: DELIVERY_RANK_INPUT_RULE,
      refusal: (value) =>
        projectKeyValidation.check(value) ? DELIVERY_RANK_INPUT_RULE : projectKeyValidation.message,
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
