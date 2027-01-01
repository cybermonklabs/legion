import type { Artifact, IssueDetails, IssueTimeline } from "../../api/types";
import { buildDispatchReference, documentRoute } from "../refs/routes";

// The timeline read lists the issue's own spec, plan and verification at the issue level of every
// issue, so on the Plan tab they show no work of their own.
export function isOwnDocument(issue: IssueDetails, document: Artifact): boolean {
  return (
    document.primary ||
    document.role === "plan" ||
    document.role === "verification" ||
    document.id === issue.plan_artifact_id ||
    document.id === issue.verification_artifact_id
  );
}

export function ownDocumentRefs(
  issue: IssueDetails | undefined,
  plan: Artifact | undefined
): ReadonlySet<string> {
  const own =
    issue === undefined
      ? []
      : (issue.artifacts ?? []).filter((document) => isOwnDocument(issue, document));
  return new Set(
    [...own, ...(plan === undefined ? [] : [plan])].map((document) =>
      buildDispatchReference(documentRoute(document))
    )
  );
}

export function showsWork(read: IssueTimeline, own: ReadonlySet<string>): boolean {
  return (
    read.tasks.length > 0 ||
    read.child_issues.length > 0 ||
    read.outputs.some((output) => output.kind !== "document" || !own.has(output.ref))
  );
}
