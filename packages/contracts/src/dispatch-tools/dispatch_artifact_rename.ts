import {
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export const dispatch_artifact_rename = {
  name: "dispatch_artifact_rename",
  order: 4100,
  example: { issue: "DSP-1", artifact: "plan.md", name: "Rollout plan.md" },
  description:
    "Correct the name of an issue's or a project's document, the title a reader sees, and " +
    "nothing else: its slug, the dispatch:// reference it gives and the part it plays (an " +
    "issue's plan or Verification document) do not move, so every reference to it still " +
    "reads it. The rename is this session's write. Dispatch refuses a name another document " +
    "of the owner holds, as its name or as the slug it gives (409 ARTIFACT_NAME_TAKEN); a " +
    "name whose slug is that of an issue's plan or Verification document, on a document that " +
    "is not that one (400 ARTIFACT_ROLE_NAME); a name whose slug is a decisions document's, " +
    "on an issue's document that is not one (409 DECISIONS_ARE_NODES: a decision is a " +
    "`decision` block in the spec); the " +
    "issue's spec, whose name does not change (400 ARTIFACT_PRIMARY); an uploaded file or " +
    "picture (400 ARTIFACT_KIND_MISMATCH); a name that is blank or too long (400 " +
    "INVALID_ARTIFACT); and a document of a closed issue (409 ISSUE_CLOSED). To change a " +
    `document's text, use dispatch doc-edit. ${OWNER_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z.string().describe("The document to rename: its artifact id, slug, or filename."),
    name: z
      .string({ min: 1 })
      .describe("The document's new name; its slug and its dispatch:// reference stay."),
  }),
  validation: documentOwnerValidation(true),
  strict: true,
} as const satisfies DispatchToolSpec;
