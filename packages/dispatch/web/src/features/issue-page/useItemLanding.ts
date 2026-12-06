import { isIdPrefix } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";

import { ApiError } from "../../api/client";
import type { IDCandidate } from "../../api/types";
import { useItemLanding as useTodaysItemLanding } from "../issue/useItemLanding";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { askQuery } from "../refs/reference-target";

/**
 * Where an ask's own address (`/issues/KEY/asks/<id>`) lands.
 *
 * - `node` — the ask is this issue's: the page opens the outline on its node, focused,
 *   wherever the ask is anchored, and never the document it sits in (the root spec's R20).
 *   What the address opens is the address's own to say (`issue-address.ts`).
 * - `approval` — the ask is an approval request, which the outline draws no node for: the
 *   identity block draws the approval of the document it reviews, and the page puts the focus
 *   on that entry there (`artifactId`).
 * - `redirect` — the ask belongs to another issue, whose own address lands it.
 * - `rewrite` — the address wrote the id short and it named one item: the page replaces the
 *   address with the whole id, and reads the ask under that (`useItemLanding`).
 * - `ambiguous` — the address wrote the id short and it names several items, which the server
 *   listed in its refusal; the page shows them for the reader to choose between.
 * - `missing` — the id names nothing openable: the server rejected it as malformed (400) or has
 *   no such ask (404). Either way retrying cannot help; the link is dead.
 * - `unavailable` — the lookup itself failed; the reader can retry it.
 */
export type ItemLanding =
  | { kind: "pending" }
  | { kind: "node" }
  | { kind: "approval"; artifactId: string }
  | { kind: "redirect"; to: string }
  | { kind: "rewrite"; to: string }
  | { kind: "ambiguous"; candidates: readonly IDCandidate[] }
  | { kind: "missing" }
  | { kind: "unavailable"; retry: () => void };

/**
 * Resolves an ask's own address against the ask itself, for the stage, which waits for the
 * ask's answer before it draws the outline: an approval request is drawn at the issue's own
 * address, under the header that holds its entry (`stage-landing.tsx`). `undefined` for every
 * other issue route. A comment's or a message's own address, its id whole or written short, is
 * the outline's own landing (`slots/body.tsx`'s `useAddressFallback`, which reads the item
 * through `issue/useItemLanding.ts`), so nothing here reads a comment or a message by its id, nor
 * resolves the short id of either.
 *
 * An address whose id is a whole uuid is read exactly as it always was: the ask's own read under
 * that id, and nothing else. An id written short (`isIdPrefix`) is resolved by today's hook
 * (`issue/useItemLanding.ts`), and its answer is this one's.
 */
export function useItemLanding(route: IssueRoute): ItemLanding | undefined {
  const address = route.kind === "ask" ? route : undefined;
  const short = address !== undefined && isIdPrefix(address.id) ? address : undefined;
  // Called on every route, as a hook is: given the issue's own route, it reads nothing and
  // answers `undefined`.
  const todays = useTodaysItemLanding(short ?? { key: route.key, kind: "issue" }, undefined);
  // The ask's own read is under a whole id alone, so no ask is cached under a prefix.
  const id = short === undefined ? address?.id : undefined;
  const ask = useQuery({ ...askQuery(id), enabled: id !== undefined });

  if (address === undefined) {
    return undefined;
  }
  if (short !== undefined) {
    // Today's hook answers a short id from its prefix branch, with a kind this one has too; a
    // `turn`, which it never gives a short id, would leave the address to the outline.
    return todays?.kind === "turn" ? undefined : todays;
  }
  if (ask.isPending) {
    return { kind: "pending" };
  }
  if (ask.isError) {
    const dead =
      ask.error instanceof ApiError && (ask.error.status === 404 || ask.error.status === 400);
    return dead ? { kind: "missing" } : { kind: "unavailable", retry: () => void ask.refetch() };
  }

  const item = ask.data?.ask;
  if (item === undefined) {
    return { kind: "missing" };
  }
  if (item.issue_key !== address.key) {
    // A pasted or stale link under the wrong issue: send the reader to the issue that owns the
    // ask, which resolves the ask again from there. An ask with no issue is not reachable under
    // an issue route at all.
    return item.issue_key === null
      ? { kind: "missing" }
      : { kind: "redirect", to: buildIssuePath({ ...address, key: item.issue_key }) };
  }
  const reviewed = item.approval?.artifact_id;
  return reviewed === undefined ? { kind: "node" } : { artifactId: reviewed, kind: "approval" };
}
