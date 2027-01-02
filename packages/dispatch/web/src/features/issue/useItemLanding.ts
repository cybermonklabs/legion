import type { IDCandidate, IssueDetails } from "@legion/contracts";
import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { useQuery } from "@tanstack/react-query";
import { ApiError, ambiguousItems } from "../../api/client";
import { type PageRead, usePageRead } from "../../api/page-error";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
import { referenceNodeQuery, useWholeRouteRead } from "../refs/reference-queries";
import { askQuery, commentQuery, messageQuery } from "../refs/reference-target";
=======
import { useWholeRouteRead } from "../refs/reference-queries";
import { askQuery, commentQuery } from "../refs/reference-target";
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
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
  | { kind: "turn"; id: string; read: PageRead }
  | { kind: "missing"; read?: PageRead }
  | { kind: "unavailable"; read: PageRead };

export function isItemRoute(route: IssueRoute): route is ItemRoute {
  return route.kind === "ask" || route.kind === "comment" || route.kind === "message";
}

function unreadLanding(read: PageRead): ItemLanding {
  const { error } = read;
  const dead = error instanceof ApiError && (error.status === 404 || error.status === 400);
  return { kind: dead ? "missing" : "unavailable", read };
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
  const resolutionRead = usePageRead(referenceNodeQuery(prefix).queryKey, resolution);
  const answered: DispatchReferenceRoute | undefined = prefix === undefined ? address : read.route;
  const whole =
    answered !== undefined && "key" in answered && isItemRoute(answered) ? answered : undefined;
  const id = whole?.id;
  const commentRead = commentQuery(id);
  const comment = useQuery({
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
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
  const kind = isItemRoute(route) ? route.kind : "comment";
  const itemRead = usePageRead(
    { ask: askRead, comment: commentRead, message: messageRead }[kind].queryKey,
    { ask, comment, message }[kind]
  );
=======
    ...commentQuery(id),
    enabled: route.kind !== "ask" && id !== undefined,
  });
  const ask = useQuery({ ...askQuery(id), enabled: route.kind === "ask" && id !== undefined });
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238

  if (!isItemRoute(route)) {
    return undefined;
  }
  if (prefix !== undefined) {
    const candidates = ambiguousItems(resolution.error);
    if (candidates !== undefined) {
      return { candidates, kind: "ambiguous" };
    }
    const matchesReadAgain =
      resolution.isPending && ambiguousItems(resolutionRead.error) !== undefined;
    if (resolutionRead.kind === "loading" || matchesReadAgain) {
      return { kind: "pending" };
    }
    if (resolutionRead.replaced) {
      return unreadLanding(resolutionRead);
    }
    return whole === undefined
      ? { kind: "missing" }
      : { kind: "rewrite", to: buildIssuePath(whole) };
  }
  const resolved =
    route.kind === "ask"
      ? {
          inDocument: askInDocument(ask.data?.ask),
          item: ask.data?.ask,
          query: ask,
        }
      : {
          inDocument: commentInDocument(comment.data?.comment),
          item: comment.data?.comment,
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
        }
      : route.kind === "ask"
        ? { inDocument: askInDocument(ask.data?.ask), item: ask.data?.ask }
        : { inDocument: undefined, item: message.data?.message };
  const { inDocument, item } = resolved;
  if (itemRead.kind === "loading") {
=======
          query: comment,
        };
  const { inDocument, item, query } = resolved;
  if (query.isPending) {
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
    return { kind: "pending" };
  }
  if (itemRead.replaced) {
    return unreadLanding(itemRead);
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
    return { id: item.id, kind: "turn", read: itemRead };
  }
  if (issue === undefined) {
    return { kind: "pending" };
  }
  const to = documentAddress(inDocument, issue.artifacts);
  return to === undefined
    ? { id: item.id, kind: "turn", read: itemRead }
    : { id: item.id, kind: "redirect", to };
}
