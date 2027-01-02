import type { AskApproval, AskApprovalDocument } from "@legion/contracts";

export function approvalDocuments(
  approval: AskApproval | undefined
): readonly AskApprovalDocument[] {
  if (approval === undefined) return [];
  const { documents } = approval;
  if (documents !== null && documents !== undefined && documents.length > 0) return documents;
  return [
    {
      artifact_id: approval.artifact_id,
      name: approval.name,
      requested_version: approval.requested_version,
      version: approval.version,
    },
  ];
}
