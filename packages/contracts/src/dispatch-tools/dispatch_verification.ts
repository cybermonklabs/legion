import type { DispatchToolSpec } from "./shared";

export function dispatch_verification() {
  return {
    name: "dispatch_verification",
    order: 3650,
    example: { repo: "acme/widgets", pr: 12 },
    description:
      "Read Dispatch's verification decision for a pull request at the head Dispatch stores for it. " +
      "The first line gives the head, pass or fail, the issue that owns the pull request and whether it is a Legion pull request. " +
      "Then each record the decision counted prints with its kind, id, commit, source and detail, " +
      "and a check result carried from an earlier commit names that commit. " +
      "Each item the decision found missing prints with its kind and detail. The decision passes when nothing is missing. " +
      "If you cannot see the issue's project, the issue is hidden, each counted record shows its kind and commit alone, " +
      "and each missing item its kind alone. " +
      "404 FEATURE_OFF while the server's DISPATCH_VERIFICATION setting is off. " +
      "404 NOT_FOUND when Dispatch holds no open or merged head of the pull request, or no issue owns it.",
    arguments: (z) => ({
      repo: z.string().describe("The pull request's repository, owner/name, such as acme/widgets."),
      pr: z.number({ int: true, min: 1 }).describe("The pull request number."),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
