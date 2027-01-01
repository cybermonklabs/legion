import { type DispatchToolSpec, SOURCE_REPO_PATTERN } from "./shared";

export function dispatch_architecture_sync() {
  return {
    name: "dispatch_architecture_sync",
    order: 5200,
    example: { project: "CORE", repo: "acme/infra" },
    description:
      "Import components from a project's saved architecture sources now, rather than waiting for the five-minute schedule. " +
      "Each result gives the imported commit or an error. A failure leaves that source's previous components intact. " +
      "On failure, the result identifies what remains: the previous commit, the retained component count if the branch changed before import, or no previous import. " +
      "After it prints every result, the command exits with an error if a source failed. " +
      "If the reason names the GitHub App, its installation or the branch, check GitHub App access and the branch name. " +
      "On SOURCE_NOT_FOUND, check the saved sources in Settings or with dispatch architecture-source --action list.",
    arguments: (z) => ({
      project: z.string().describe("Project key whose architecture sources to sync, such as CORE."),
      repo: z
        .string()
        .describe(
          "Use dispatch architecture-sync --repo owner/name for one source. Omit it to import all. The version 1 catalogue ignores repo and imports all sources."
        )
        .optional(),
    }),
    validation: {
      check: (value) => {
        const { repo } = value as { readonly repo?: unknown };
        return typeof repo !== "string" || SOURCE_REPO_PATTERN.test(repo);
      },
      message: "repo is not a repository: give it as owner/name, such as acme/infra.",
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
