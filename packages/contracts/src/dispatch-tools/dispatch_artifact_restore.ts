import {
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export const dispatch_artifact_restore = {
  name: "dispatch_artifact_restore",
  order: 4000,
  example: { issue: "DSP-1", artifact: "design.md" },
  description:
    "Restore a deleted document of an issue or of a project. This Dispatch does not restore documents yet: " +
    "every restore is refused 409 RESTORE_NOT_AVAILABLE, and nothing changes. " +
    "A document already marked deleted stays deleted, and its reads and writes are refused 410 ARTIFACT_DELETED, naming who deleted it and when; " +
    "its events, comments, asks, reviews, check results and links still read as for a live document. " +
    OWNER_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z.string().describe("The deleted document's artifact id, slug, or filename."),
  }),
  validation: documentOwnerValidation(true),
  strict: true,
} as const satisfies DispatchToolSpec;
