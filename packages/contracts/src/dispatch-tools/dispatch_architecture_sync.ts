import { type DispatchToolSpec, SOURCE_REPO_PATTERN } from "./shared";

export const dispatch_architecture_sync = {
  name: "dispatch_architecture_sync",
  order: 5200,
  example: { project: "CORE", repo: "acme/infra" },
  description:
    "Import a project's architecture model from its source repositories now, instead of waiting " +
    "for the server's five-minute schedule. A project may have several sources, one per " +
    "repository, and its model is every source's components together. Without repo every " +
    "source imports and each answers on its own line; with repo only that source does. Each " +
    "line names the imported commit, or the recorded error when that source's model was " +
    "rejected (its previous components stay up, and every other source is untouched). A failed " +
    "line also says what of that source still shows (its commit, its component count when it " +
    "was saved again on another branch and has not imported from it yet, or that it never " +
    "imported), and a credential or branch problem is that source's failed line, or with repo " +
    "the error 409 SOURCE_ACCESS. Sources are saved in Settings or with " +
    "dispatch config set architecture-sources/<owner>/<repo> <branch> --project <KEY> " +
    "(PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}); " +
    "404 SOURCE_NOT_FOUND when the project has none, or none for that repository.",
  arguments: (z) => ({
    project: z.string().describe("Project key whose architecture sources to sync, such as CORE."),
    repo: z
      .string()
      .describe(
        "One source repository of the project to sync alone, owner/name; omit it to sync every source."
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
