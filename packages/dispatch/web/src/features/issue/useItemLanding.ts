import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { useQuery } from "@tanstack/react-query";

import { ApiError, ambiguousItems } from "../../api/client";
import { drawsFailure } from "../../api/read-failure";
import { useReadRetry } from "../../api/read-retry";
import type { IDCandidate, IssueDetails } from "../../api/types";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import {
  askQuery,
  commentQuery,
  messageQuery,
  referencesQuery,
  useWholeRouteRead,
} from "../refs/reference-target";
import { type DispatchReferenceRoute, documentItemPath } from "../refs/routes";

/** The item routes: `/issues/KEY/asks|comments|messages/<id>`. */
export type ItemRoute = Extract<IssueRoute, { id: string }>;

/**
 * Where an item deep link lands.
 *
 * - `pending` — the read the landing answers from is out. A read that failed holding no answer
 *   and runs again is pending too, and `failed` is the landing its failure gave
 *   (`standsFailed`): today's page draws it meanwhile, and the outline's fallback keeps the
 *   landing its following settled on instead (`useAddressFallback`).
 * - `redirect` — the item lives beside a document (an anchored comment or ask, or an ask block),
 *   so its link opens that document with the thread in view; or it belongs to another issue
 *   (`owner`, that issue's key), so its link opens that issue's address of the item.
 * - `rewrite` — the address wrote the id short and it named one item: the page replaces the
 *   address with the whole id, and reads the item under that (`useItemLanding`).
 * - `ambiguous` — the address wrote the id short and it names several items, which the server
 *   listed in its refusal; the page shows them for the reader to choose between.
 * - `turn` — the item has no document; the Conversation focuses its turn.
 * - `missing` — the id names nothing openable: the server rejected it as malformed (400) or has
 *   no such item (404). Either way retrying cannot help; the link is dead.
 * - `unavailable` — the lookup itself failed; the reader can retry it.
 */
export type ItemLanding =
  | { kind: "pending"; failed?: FailedLanding }
  | { kind: "redirect"; to: string; owner?: string }
  | { kind: "rewrite"; to: string }
  | { kind: "turn" }
  | FailedLanding;

/** The landings a failed read gives (`ItemLanding`). */
export type FailedLanding =
  | { kind: "ambiguous"; candidates: readonly IDCandidate[] }
  | { kind: "missing" }
  | { kind: "unavailable"; retry: () => void };

export function isItemRoute(route: IssueRoute): route is ItemRoute {
  return route.kind === "ask" || route.kind === "comment" || route.kind === "message";
}

/** The landing a read drawn as failed gives (`ItemLanding`): the matches the server listed for
 *  an ambiguous prefix (`candidates`), `missing` for a 400 or a 404, which no retry helps, and
 *  `unavailable` with the read's Retry otherwise. A read that runs again is pending, carrying that
 *  landing as `failed`. */
function failedLanding(
  read: { readonly isError: boolean },
  retry: { readonly error: unknown; readonly retry: () => Promise<unknown> },
  candidates?: readonly IDCandidate[]
): ItemLanding {
  const failure = retry.error;
  const dead = failure instanceof ApiError && (failure.status === 404 || failure.status === 400);
  const failed: FailedLanding =
    candidates !== undefined
      ? { candidates, kind: "ambiguous" }
      : dead
        ? { kind: "missing" }
        : { kind: "unavailable", retry: () => void retry.retry() };
  return read.isError ? failed : { failed, kind: "pending" };
}

/**
 * Resolves an item deep link against the item itself. `undefined` for every other issue route.
 * `issue` supplies the artifacts an anchor names; until it arrives the landing stays pending, so
 * an anchored item never flashes its Conversation turn before opening its document.
 *
 * An address whose id is a whole uuid is read exactly as it always was: the item's own read
 * under that id, and nothing else. Only an id written short (`isIdPrefix`) is resolved first, by
 * the one graph read every surface resolves a short id through (`useWholeRouteRead`), which the
 * server resolves within the issue the address names; the item is then read under the whole id
 * the answer carries, so nothing is ever read or cached under a prefix. One match replaces the
 * address with the whole id (`rewrite`), a prefix the server refused as ambiguous lists its
 * matches, and one that names nothing is the 404 a whole id that names nothing already is.
 *
 * The gate is on the item's own id, not on `prefixReference`, because an item route also carries
 * a block: an item whose id is whole and whose `#b-` id is short is this item's landing, read
 * under its own whole id, and resolving it as an item prefix would rewrite - or 404 - a link
 * that already names the item exactly.
 */
export function useItemLanding(
  route: IssueRoute,
  issue: IssueDetails | undefined
): ItemLanding | undefined {
  const address = isItemRoute(route) ? route : undefined;
  const short = address !== undefined && isIdPrefix(address.id) ? address : undefined;
  const read = useWholeRouteRead(short);
  const { prefix, resolution } = read;
  // The route the address names with its id written whole: the address's own route where it
  // wrote it whole, and the graph read's answer where it wrote it short. An answer naming a
  // record of another kind, or none, leaves it undefined, and the landing below is the 404.
  const answered: DispatchReferenceRoute | undefined = prefix === undefined ? address : read.route;
  const whole =
    answered !== undefined && "key" in answered && isItemRoute(answered) ? answered : undefined;
  // The item's own read waits for the whole id: a prefix is never a key anything is cached
  // under.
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
  // Each read's Retry is the reader's read (`useReadRetry`).
  const resolutionRetry = useReadRetry(resolution, referencesQuery(prefix).queryKey);
  const commentRetry = useReadRetry(comment, commentQuery(id).queryKey);
  const askRetry = useReadRetry(ask, askQuery(id).queryKey);
  const messageRetry = useReadRetry(message, messageQuery(route.key, id).queryKey);

  if (!isItemRoute(route)) {
    return undefined;
  }
  if (prefix !== undefined) {
    if (drawsFailure(resolution)) {
      return failedLanding(resolution, resolutionRetry, ambiguousItems(resolutionRetry.error));
    }
    if (resolution.isPending) {
      return { kind: "pending" };
    }
    // The answer named one item: the address is rewritten to its whole id, and the page lands
    // again on the route that id makes, which reads the item as any whole-id address does.
    return whole === undefined
      ? { kind: "missing" }
      : { kind: "rewrite", to: buildIssuePath(whole) };
  }
  // One decision per route kind: which query answers it, the item it returns, and the document
  // that item belongs beside.
  const resolved =
    route.kind === "comment"
      ? {
          artifactID: comment.data?.comment.anchor?.artifact_id,
          blockID: undefined,
          item: comment.data?.comment,
          query: comment,
          retry: commentRetry,
        }
      : route.kind === "ask"
        ? {
            // An approval ask carries no anchor or block of its own, but it names the document
            // it asks about (`approval.artifact_id`); landing there, with the ask in the
            // margin, beats falling through to the Conversation turn below.
            artifactID:
              ask.data?.ask.anchor?.artifact_id ??
              ask.data?.ask.block_artifact?.id ??
              ask.data?.ask.approval?.artifact_id,
            blockID: ask.data?.ask.block_id ?? undefined,
            item: ask.data?.ask,
            query: ask,
            retry: askRetry,
          }
        : {
            artifactID: undefined,
            blockID: undefined,
            item: message.data?.message,
            query: message,
            retry: messageRetry,
          };
  const { artifactID, blockID, item, query, retry } = resolved;
  if (drawsFailure(query)) return failedLanding(query, retry);
  if (query.isPending) {
    return { kind: "pending" };
  }

  if (item === undefined) {
    return { kind: "missing" };
  }
  if (item.issue_key !== route.key) {
    // A pasted or stale link under the wrong issue: send the reader to the issue that owns the
    // item, which resolves the item again from there. An item with no issue is not reachable
    // under an issue route at all.
    return item.issue_key === null
      ? { kind: "missing" }
      : {
          kind: "redirect",
          owner: item.issue_key,
          to: buildIssuePath({ ...route, key: item.issue_key }),
        };
  }
  if (route.kind === "message") {
    return { kind: "turn" };
  }

  if (artifactID === undefined) {
    return { kind: "turn" };
  }
  if (issue === undefined) {
    return { kind: "pending" };
  }
  const artifact = (issue.artifacts ?? []).find((candidate) => candidate.id === artifactID);
  if (artifact === undefined || artifact.kind !== "doc") {
    return { kind: "turn" };
  }
  return {
    kind: "redirect",
    to: documentItemPath(artifact, { blockID, id: route.id, kind: route.kind }),
  };
}
