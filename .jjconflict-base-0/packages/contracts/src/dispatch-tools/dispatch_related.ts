import { ISSUE_TITLE_MAX } from "../dispatch-api-constants";
import { type DispatchToolSpec, projectKeyValidation } from "./shared";

export function dispatch_related() {
  return {
    name: "dispatch_related",
    order: 4400,
    example: { project: "CORE", title: "Retry failed webhook deliveries" },
    description:
      "Find existing issues, documents and asks that match a draft before you file it. Give its title, text or both. This check writes nothing. " +
      "dispatch issue, dispatch ask and dispatch doc-edit run it when they create issues, asks and ask blocks.\n\n" +
      "Read up to three matches in the project. Dispatch groups matches on an issue and its documents under that issue. " +
      "It picks at most one match per issue or unlinked document. Issues not marked done come first, then unlinked documents, then done issues. " +
      "Ask results show their answer state when available. " +
      "Meaning search can also list up to two answered asks from other projects. Keyword-only checks and the dashboard's new-issue check omit them. " +
      "Read each ask to decide whether it answers your question.\n\n" +
      "Dispatch searches by words and meaning and reports which search ran. Comments and documents must match by keyword before meaning can change their rank. " +
      "If meaning search fails, Dispatch gives keyword results and the reason. If neither search runs, Dispatch gives the reason and a dispatch search command.",
    arguments: (z) => ({
      project: z.string().describe("Project key to search within, such as CORE."),
      title: z
        .string({ max: ISSUE_TITLE_MAX })
        .describe("Optional title to check, as an issue title; at most 1,000 characters.")
        .optional(),
      text: z
        .string()
        .describe("Optional text to check, such as a draft spec or a question.")
        .optional(),
      exclude_issues: z
        .array(z.string())
        .describe(
          "Exclude the items of up to 50 named issues in the project. Name children separately to exclude their items."
        )
        .optional(),
      keywords_only: z
        .boolean()
        .describe("Search by keywords only, skipping meaning search.")
        .optional(),
    }),
    validation: projectKeyValidation,
  } as const satisfies DispatchToolSpec;
}
