import { type DispatchToolSpec, deployRepoProblem } from "./shared";

export const dispatch_deploys = {
  name: "dispatch_deploys",
  order: 3400,
  example: { repo: "acme/widgets" },
  description:
    "Read the current deploy of each program in a repository, in program order, with its commit, deployment time, source and URL. --json prints the complete wire answer, including the writer and a known workflow attempt or null for an unknown attempt.",
  arguments: (z) => ({
    repo: z.string().describe("The deployed repository, owner/repo."),
    json: z.boolean().describe("Print the complete wire answer as JSON.").optional(),
  }),
  validation: {
    check: (value) => deployRepoProblem(value) === undefined,
    message: "repo must be owner/repo",
    refusal: (value) => deployRepoProblem(value) ?? "repo must be owner/repo",
  },
} as const satisfies DispatchToolSpec;
