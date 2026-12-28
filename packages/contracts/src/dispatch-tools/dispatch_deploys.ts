import { type DispatchToolSpec, deployRepoProblem } from "./shared";

export function dispatch_deploys() {
  return {
    name: "dispatch_deploys",
    order: 3400,
    example: { repo: "acme/widgets" },
    description:
      "Read the current deployment of each program in a repository, sorted by program. " +
      "The output lists the commit, deployment time, source and URL.",
    arguments: (z) => ({
      repo: z.string().describe("The deployed repository, owner/repo."),
      json: z
        .boolean()
        .describe(
          "Print the full response as JSON, including the writer. The workflow attempt is null if unknown."
        )
        .optional(),
    }),
    validation: {
      check: (value) => deployRepoProblem(value) === undefined,
      message: "repo must be owner/repo",
      refusal: (value) => deployRepoProblem(value) ?? "repo must be owner/repo",
    },
  } as const satisfies DispatchToolSpec;
}
