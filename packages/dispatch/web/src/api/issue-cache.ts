import type { QueryClient, QueryKey } from "@tanstack/react-query";

import type { Query } from "./paths";
import type { Artifact, ArtifactWithTrees, DocumentRole, Issue, IssueDetails } from "./types";

export type IssuePageCountForm = Extract<
  Query<"/api/v1/issues/{key}", "get">["referenced_by_count"],
  "stored" | "stored_or_live"
>;

const ISSUE_PAGE_COUNT_FORM_SET: Readonly<Record<IssuePageCountForm, true>> = {
  stored: true,
  stored_or_live: true,
};
const ISSUE_PAGE_COUNT_FORMS = Object.keys(
  ISSUE_PAGE_COUNT_FORM_SET
) as readonly IssuePageCountForm[];

export function issuePageCountForm(newPage: boolean): IssuePageCountForm {
  return newPage ? "stored" : "stored_or_live";
}

export function issuePageQueryKey(
  key: string | undefined,
  form: IssuePageCountForm
): readonly ["issue", string | undefined, "page", IssuePageCountForm] {
  return ["issue", key, "page", form] as const;
}

export function issueDetailKeys(key: string): readonly QueryKey[] {
  return [
    ["issue", key],
    ["issue", key, "full"],
    ...ISSUE_PAGE_COUNT_FORMS.map((form) => issuePageQueryKey(key, form)),
  ];
}

export function isIssueDetailKey(queryKey: QueryKey): boolean {
  const [head, second, third, fourth] = queryKey;
  return (
    head === "issue" &&
    typeof second === "string" &&
    (queryKey.length === 2 ||
      (queryKey.length === 3 && third === "full") ||
      (queryKey.length === 4 &&
        third === "page" &&
        ISSUE_PAGE_COUNT_FORMS.some((form) => form === fourth)))
  );
}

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
  return (
    listed.find((candidate) => candidate.slug === address) ??
    listed.find((candidate) => candidate.kind === "doc" && candidate.name === address)
  );
}

export function mergeIssue(queryClient: QueryClient, next: Issue): void {
  for (const queryKey of issueDetailKeys(next.key)) {
    queryClient.setQueryData<IssueDetails>(queryKey, (current) => {
      if (current === undefined) {
        return undefined;
      }
      const reach =
        current.route === next.route
          ? {}
          : { route_status: null, route_holder: null, route_status_reason: null };
      return {
        ...current,
        ...next,
        ...reach,
        referenced_by_count: current.referenced_by_count,
      };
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
