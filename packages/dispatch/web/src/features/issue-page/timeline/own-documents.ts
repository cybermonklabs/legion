import type { Artifact, IssueDetails } from "@legion/contracts";
import type { IssueTimeline } from "@legion/contracts/dispatch-api-v2";
import { buildDispatchReference, documentRoute } from "../../refs/routes";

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
    read.outside_writes === null ||
    read.outside_writes.length > 0 ||
    read.outputs.some((output) => output.kind !== "document" || !own.has(output.ref))
  );
}
