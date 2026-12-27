import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { useQuery } from "@tanstack/react-query";

import { ApiError, ambiguousItems } from "../../api/client";
import { useErrorReplaces } from "../../api/page-error";
import type { IDCandidate, IssueDetails } from "../../api/types";
import type { PageRead } from "../../components/RefreshFailed";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { askQuery, commentQuery, messageQuery, useWholeRouteRead } from "../refs/reference-target";
import { type DispatchReferenceRoute, documentItemPath } from "../refs/routes";

export type ItemRoute = Extract<IssueRoute, { id: string }>;

export type ItemLanding =
  | { kind: "pending" }
  | { kind: "redirect"; to: string; owner?: string }
  | { kind: "rewrite"; to: string }
  | { kind: "ambiguous"; candidates: readonly IDCandidate[] }
  | { kind: "turn"; read: PageRead }
  | { kind: "missing" }
  | { kind: "unavailable"; retry: () => void; retrying: boolean };

export function isItemRoute(route: IssueRoute): route is ItemRoute {
  return route.kind === "ask" || route.kind === "comment" || route.kind === "message";
}

export function useItemLanding(
  route: IssueRoute,
  issue: IssueDetails | undefined
): ItemLanding | undefined {
  const address = isItemRoute(route) ? route : undefined;
  const short = address !== undefined && isIdPrefix(address.id) ? address : undefined;
  const read = useWholeRouteRead(short);
  const { prefix, resolution } = read;
  const answered: DispatchReferenceRoute | undefined = prefix === undefined ? address : read.route;
  const whole =
    answered !== undefined && "key" in answered && isItemRoute(answered) ? answered : undefined;
  const id = whole?.id;
  const commentRead = commentQuery(id);
  const comment = useQuery({
    ...commentRead,
    enabled: route.kind === "comment" && id !== undefined,
  });
  const askRead = askQuery(id);
  const ask = useQuery({ ...askRead, enabled: route.kind === "ask" && id !== undefined });
  const messageRead = messageQuery(route.key, id);
  const message = useQuery({
    ...messageRead,
    enabled: route.kind === "message" && id !== undefined,
  });
  const replaced = useErrorReplaces(
    { ask: askRead, comment: commentRead, message: messageRead }[
      isItemRoute(route) ? route.kind : "comment"
    ].queryKey
  );

  if (!isItemRoute(route)) {
    return undefined;
  }
  if (prefix !== undefined) {
    if (resolution.isPending) {
      return { kind: "pending" };
    }
    if (resolution.isError) {
      const candidates = ambiguousItems(resolution.error);
      if (candidates !== undefined) {
        return { candidates, kind: "ambiguous" };
      }
      const dead =
        resolution.error instanceof ApiError &&
        (resolution.error.status === 404 || resolution.error.status === 400);
      return dead
        ? { kind: "missing" }
        : {
            kind: "unavailable",
            retry: () => void resolution.refetch(),
            retrying: resolution.isFetching,
          };
    }
    return whole === undefined
      ? { kind: "missing" }
      : { kind: "rewrite", to: buildIssuePath(whole) };
  }
  const resolved =
    route.kind === "comment"
      ? {
          artifactID: comment.data?.comment.anchor?.artifact_id,
          blockID: undefined,
          item: comment.data?.comment,
          query: comment,
        }
      : route.kind === "ask"
        ? {
            artifactID:
              ask.data?.ask.anchor?.artifact_id ??
              ask.data?.ask.block_artifact?.id ??
              ask.data?.ask.approval?.artifact_id,
            blockID: ask.data?.ask.block_id ?? undefined,
            item: ask.data?.ask,
            query: ask,
          }
        : {
            artifactID: undefined,
            blockID: undefined,
            item: message.data?.message,
            query: message,
          };
  const { artifactID, blockID, item, query } = resolved;
  if (query.isPending) {
    return { kind: "pending" };
  }
  if (replaced<unknown, Error>(query)) {
    const dead =
      query.error instanceof ApiError && (query.error.status === 404 || query.error.status === 400);
    return dead
      ? { kind: "missing" }
      : { kind: "unavailable", retry: () => void query.refetch(), retrying: query.isFetching };
  }

  if (item === undefined) {
    return { kind: "missing" };
  }
  if (item.issue_key !== route.key) {
    return item.issue_key === null
      ? { kind: "missing" }
      : {
          kind: "redirect",
          owner: item.issue_key,
          to: buildIssuePath({ ...route, key: item.issue_key }),
        };
  }
  if (route.kind === "message") {
    return { kind: "turn", read: query };
  }

  if (artifactID === undefined) {
    return { kind: "turn", read: query };
  }
  if (issue === undefined) {
    return { kind: "pending" };
  }
  const artifact = (issue.artifacts ?? []).find((candidate) => candidate.id === artifactID);
  if (artifact === undefined || artifact.kind !== "doc") {
    return { kind: "turn", read: query };
  }
  return {
    kind: "redirect",
    to: documentItemPath(artifact, { blockID, id: route.id, kind: route.kind }),
  };
}
