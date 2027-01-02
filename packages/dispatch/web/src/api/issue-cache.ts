import type {
  Artifact,
  ArtifactWithTrees,
  DocumentRole,
  Issue,
  IssueDetails,
} from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { replaceQueryData } from "./query-client";

export function primarySpec(
  issue: Pick<IssueDetails, "artifacts" | "primary_artifact_id"> | undefined
): ArtifactWithTrees | undefined {
  return issue?.artifacts?.find((artifact) => artifact.id === issue.primary_artifact_id);
}

export function roleDocument(
  issue:
    | Pick<IssueDetails, "artifacts" | "plan_artifact_id" | "verification_artifact_id">
    | undefined,
  role: Extract<DocumentRole, "plan" | "verification">
): ArtifactWithTrees | undefined {
  const id = role === "plan" ? issue?.plan_artifact_id : issue?.verification_artifact_id;
  return id === undefined || id === ""
    ? undefined
    : issue?.artifacts?.find((artifact) => artifact.id === id);
}

export function artifactAtAddress<T extends Pick<Artifact, "kind" | "name" | "slug">>(
  artifacts: readonly T[] | null | undefined,
  address: string
): T | undefined {
  const listed = artifacts ?? [];
  const named = listed.filter(({ kind, name }) => kind === "doc" && name === address);
  return (
    listed.find((candidate) => candidate.slug === address) ??
    (named.length === 1 ? named[0] : undefined)
  );
}

export function mergeIssue(queryClient: QueryClient, next: Issue): void {
  for (const queryKey of [
    ["issue", next.key],
    ["issue", next.key, "full"],
  ]) {
    if (queryClient.getQueryData(queryKey) === undefined) continue;
    replaceQueryData<IssueDetails>(queryClient, queryKey, (current) => {
      if (current === undefined) return undefined;
      const reach =
        current.route === next.route
          ? {}
          : { route_status: null, route_holder: null, route_status_reason: null };
      return { ...current, ...next, ...reach };
    });
  }
}

export function landIssueWrite(queryClient: QueryClient, key: string, next: Issue | null): void {
  if (next === null) {
    void queryClient.invalidateQueries({ queryKey: ["issue", key] });
  } else {
    mergeIssue(queryClient, next);
  }
  void queryClient.invalidateQueries({ queryKey: ["issues"] });
}
