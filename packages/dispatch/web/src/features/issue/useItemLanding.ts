import type { IDCandidate, IssueDetails } from "@legion/contracts";
import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { useQuery } from "@tanstack/react-query";
import { ApiError, ambiguousItems } from "../../api/client";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { useWholeRouteRead } from "../refs/reference-queries";
import { askQuery, commentQuery, messageQuery } from "../refs/reference-target";
import {
  askInDocument,
  commentInDocument,
  type DispatchReferenceRoute,
  documentAddress,
} from "../refs/routes";

export type ItemRoute = Extract<IssueRoute, { id: string }>;

export type ItemLanding =
  | { kind: "pending" }
  | { kind: "redirect"; id: string; to: string; owner?: string }
  | { kind: "rewrite"; to: string }
  | { kind: "ambiguous"; candidates: readonly IDCandidate[] }
  | { kind: "turn"; id: string }
  | { kind: "missing" }
  | { kind: "unavailable"; retry: () => Promise<unknown>; retrying: boolean };

export function isItemRoute(route: IssueRoute): route is ItemRoute {
  return route.kind === "ask" || route.kind === "comment" || route.kind === "message";
}

export function queriedItem(route: IssueRoute, search: string): ItemRoute | undefined {
  const item = isItemRoute(route) ? undefined : itemFromSearch(search);
  return item == null || isIdPrefix(item.id)
    ? undefined
    : { id: item.id, key: route.key, kind: item.kind };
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
  const comment = useQuery({
    ...commentQuery(id),
    enabled: route.kind === "comment" && id !== undefined,
  });
  const ask = useQuery({ ...askQuery(id), enabled: route.kind === "ask" && id !== undefined });
  const message = useQuery({
    ...messageQuery(route.key, id),
    enabled: route.kind === "message" && id !== undefined,
  });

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
            retry: () => resolution.refetch(),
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
          inDocument: commentInDocument(comment.data?.comment),
          item: comment.data?.comment,
          query: comment,
        }
      : route.kind === "ask"
        ? { inDocument: askInDocument(ask.data?.ask), item: ask.data?.ask, query: ask }
        : { inDocument: undefined, item: message.data?.message, query: message };
  const { inDocument, item, query } = resolved;
  if (query.isPending) {
    return { kind: "pending" };
  }
  if (query.isError) {
    const dead =
      query.error instanceof ApiError && (query.error.status === 404 || query.error.status === 400);
    return dead
      ? { kind: "missing" }
      : { kind: "unavailable", retry: () => query.refetch(), retrying: query.isFetching };
  }

  if (item === undefined) {
    return { kind: "missing" };
  }
  if (item.issue_key !== route.key) {
    return item.issue_key === null
      ? { kind: "missing" }
      : {
          id: item.id,
          kind: "redirect",
          owner: item.issue_key,
          to: buildIssuePath({ ...route, key: item.issue_key }),
        };
  }
  if (inDocument === undefined) {
    return { id: item.id, kind: "turn" };
  }
  if (issue === undefined) {
    return { kind: "pending" };
  }
  const to = documentAddress(inDocument, issue.artifacts);
  return to === undefined ? { id: item.id, kind: "turn" } : { id: item.id, kind: "redirect", to };
}
