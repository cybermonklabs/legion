import type { DispatchToolSpec } from "./shared";

export function dispatch_verification() {
  return {
    name: "dispatch_verification",
    order: 3650,
    example: { repo: "acme/widgets", pr: 12, revision: 7 },
    description:
      "Read Dispatch's verification decision for a pull request. " +
      "By default this is the newest decision the verification writer stored for the pull request, at the head it was decided at; " +
      "where the writer stored none, it is a decision made for this read at the head Dispatch stores for the pull request. " +
      "revision reads the stored decision of that revision, and live reads a decision made for this read whatever the writer stored. " +
      "The first line gives the decision's revision, 0 for a decision made for this read. " +
      "The next line gives the head, pass or fail, the issue that owns the pull request and whether it is a Legion pull request. " +
      "Then each record the decision counted prints with its kind, id, commit, source and detail, " +
      "and a check result carried from an earlier commit names that commit. " +
      "Each item the decision found missing prints with its kind and detail. The decision passes when nothing is missing. " +
      "If you cannot see the issue's project, the issue is hidden, each counted record shows its kind and commit alone, " +
      "and each missing item its kind alone. " +
      "404 FEATURE_OFF while the server's DISPATCH_VERIFICATION setting is off. " +
      "404 NOT_FOUND without revision when Dispatch holds no open or merged head of the pull request, or no issue owns it. " +
      "revision reads its stored decision whatever the pull request's state is now, closed included, " +
      "and 404 NOT_FOUND only when no stored decision of the pull request has that revision.",
    arguments: (z) => ({
      repo: z.string().describe("The pull request's repository, owner/name, such as acme/widgets."),
      pr: z.number({ int: true, min: 1 }).describe("The pull request number."),
      revision: z
        .number({ int: true, min: 1 })
        .describe("Read the stored decision of this revision.")
        .optional(),
      live: z
        .boolean()
        .describe("Read a decision made for this read, not a stored one. Not with revision.")
        .optional(),
    }),
    validation: {
      check: (value) => {
        const { revision, live } = value as { readonly revision?: unknown; readonly live?: unknown };
        return !(revision !== undefined && live === true);
      },
      message: "give revision or live, not both",
      refusal: () =>
        "revision reads a stored decision and live a decision made for this read: give one of them",
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
