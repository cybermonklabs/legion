import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { notifyManager, type QueryKey, useQueryClient } from "@tanstack/react-query";
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";
import { useNavigate } from "react-router-dom";

import { ambiguousItems } from "../../api/client";
import type { Ask, Comment, IssueDetails, MessageRead } from "../../api/types";
import {
  type ItemLanding,
  type ItemRoute,
  isItemRoute,
  useItemLanding,
} from "../issue/useItemLanding";
import { buildIssuePath, type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { askQuery, commentQuery, messageQuery, referenceNodeQuery } from "../refs/reference-target";
import { prefixReference } from "../refs/text-references";
import { isThreadsOnly } from "./agents-only";
import { type AddressTarget, historyItem, type IssueAddress, pathToTarget } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import { type ContinuedFollowing, useFollowing } from "./slots/following";

interface EntryFocus extends Partial<ContinuedFollowing> {
  readonly threadEntry: string;
}

function threadsOnlyRoot(
  id: string,
  messages: readonly MessageRead[] | undefined
): string | undefined {
  const thread = messages?.find(
    ({ message, replies }) => message.id === id || (replies ?? []).some((reply) => reply.id === id)
  );
  return thread === undefined || !isThreadsOnly(thread) ? undefined : thread.message.id;
}

export interface AddressedNode {
  readonly named: ReadonlySet<string>;
  readonly reveal: readonly TreeNode[] | undefined;
  readonly target: AddressTarget | undefined;
}

export function useAddressTarget(
  root: TreeNode,
  address: Pick<IssueAddress, "target">
): AddressedNode {
  const targetKind = address.target?.kind;
  const targetId = address.target?.id;
  const targetDocument = address.target?.kind === "block" ? address.target.document : undefined;
  const target = useMemo<AddressTarget | undefined>(() => {
    if (targetKind === undefined || targetId === undefined) return undefined;
    if (targetKind === "block") return { document: targetDocument, id: targetId, kind: "block" };
    return { id: targetId, kind: targetKind } as AddressTarget;
  }, [targetDocument, targetId, targetKind]);
  const reveal = useMemo(() => pathToTarget(root, target), [root, target]);
  const named = useMemo(() => namedBy(reveal), [reveal]);
  return { named, reveal, target };
}

export function namedBy(reveal: readonly TreeNode[] | undefined): ReadonlySet<string> {
  const node = reveal?.at(-1);
  return new Set(node === undefined ? [] : [node.id]);
}

export function outlineItemRoute(
  route: IssueRoute,
  search: string,
  address: Pick<IssueAddress, "documentItem" | "target">
): ItemRoute | undefined {
  if (address.target?.kind !== "item" || address.documentItem !== undefined) return undefined;
  if (isItemRoute(route)) return route;
  const item = itemFromSearch(search);
  return item === null || item === undefined
    ? undefined
    : { id: item.id, key: route.key, kind: item.kind };
}

export function landingPath(to: string): string {
  const url = new URL(to, "http://dispatch.invalid");
  const item = itemFromSearch(url.search);
  if (item === null || item === undefined || parseIssuePath(url.pathname) === undefined) return to;
  url.searchParams.delete(item.kind);
  url.searchParams.set("mark", item.id);
  return `${url.pathname}${url.search}${url.hash}`;
}

function agentsOnlyAncestor(
  root: TreeNode,
  id: string,
  comments: readonly Pick<Comment, "answers" | "ask_id" | "id" | "reply_to">[] | undefined,
  messages: readonly MessageRead[] | undefined
): readonly TreeNode[] {
  const under = new Map<string, string | null>();
  for (const comment of comments ?? []) {
    under.set(comment.id, comment.answers ?? comment.reply_to ?? comment.ask_id);
  }
  for (const thread of messages ?? []) {
    for (const message of [thread.message, ...(thread.replies ?? [])]) {
      under.set(message.id, message.in_reply_to);
    }
  }
  const walked = new Set([id]);
  for (let above = under.get(id); typeof above === "string"; above = under.get(above)) {
    if (walked.has(above)) break;
    walked.add(above);
    const chain = pathToTarget(root, { id: above, kind: "item" });
    if (chain !== undefined) return chain;
  }
  return [root];
}

export type AddressFallback =
  | {
      readonly ancestor: readonly TreeNode[];
      readonly id: string;
      readonly kind: "agents-only";
    }
  | {
      readonly failure: number;
      readonly kind: "landing";
      readonly landing: Exclude<ItemLanding, { kind: "pending" | "turn" }>;
      readonly retrying: boolean;
      readonly route: ItemRoute;
    }
  | {
      readonly kind: "absent";
      readonly target: Extract<AddressTarget, { kind: "block" | "children" }>;
    };

export interface ConversationReads {
  readonly asks: readonly Pick<Ask, "id" | "kind">[] | undefined;
  readonly comments:
    | readonly Pick<Comment, "anchor" | "answers" | "ask_id" | "author" | "id" | "reply_to">[]
    | undefined;
  readonly messages: readonly MessageRead[] | undefined;
}

function landingReadKey(route: ItemRoute): QueryKey {
  if (isIdPrefix(route.id)) return referenceNodeQuery(prefixReference(route)).queryKey;
  if (route.kind === "ask") return askQuery(route.id).queryKey;
  if (route.kind === "comment") return commentQuery(route.id).queryKey;
  return messageQuery(route.key, route.id).queryKey;
}

interface Following {
  readonly absent: boolean;
  readonly failedBefore: number | undefined;
  readonly found: boolean;
  readonly key: string;
  readonly settled: Exclude<ItemLanding, { kind: "pending" }> | undefined;
}

export function useAddressFallback({
  address,
  issue,
  reads,
  readsHeld,
  reveal,
  root,
  route,
  search,
  treeRetry,
}: {
  readonly address: Pick<IssueAddress, "document" | "documentItem" | "target">;
  readonly issue: IssueDetails;
  readonly reads: ConversationReads;
  readonly readsHeld: boolean;
  readonly reveal: readonly TreeNode[] | undefined;
  readonly root: TreeNode;
  readonly route: IssueRoute;
  readonly search: string;
  readonly treeRetry?: AbortController;
}): AddressFallback | undefined {
  const item = outlineItemRoute(route, search, address);
  const following = useFollowing();
  const [followed, setFollowed] = useState<Following | undefined>(undefined);
  const before = followed?.key === following ? followed : undefined;
  const unheld =
    reveal === undefined && (readsHeld || before?.settled !== undefined || before?.found === true)
      ? item
      : undefined;
  const unheldId = unheld?.id;
  const { asks, comments, messages } = reads;
  const openAsks = issue.open_asks;
  const threadsMessage = item?.kind === "message" && reveal === undefined ? item.id : undefined;
  const threadsRecord = useMemo(
    () => (threadsMessage === undefined ? undefined : threadsOnlyRoot(threadsMessage, messages)),
    [messages, threadsMessage]
  );
  const navigate = useNavigate();
  useEffect(() => {
    if (threadsMessage === undefined || threadsRecord === undefined) return;
    const to = buildIssuePath({ key: issue.key, kind: "threads", record: threadsRecord });
    const state: EntryFocus = {
      continuedFrom: { address: to, following },
      threadEntry: threadsMessage,
    };
    navigate(to, {
      replace: true,
      state,
    });
  }, [following, issue.key, navigate, threadsMessage, threadsRecord]);
  const historyTurn = useMemo(
    () =>
      unheldId === undefined
        ? undefined
        : historyItem({ id: unheldId, kind: "item" }, comments, messages, [
            ...(openAsks ?? []),
            ...(asks ?? []),
          ]),
    [asks, comments, messages, openAsks, unheldId]
  );
  const ancestor = useMemo(
    () =>
      historyTurn === undefined
        ? undefined
        : agentsOnlyAncestor(root, historyTurn, comments, messages),
    [historyTurn, comments, messages, root]
  );
  const found = before?.found === true || (reveal ?? historyTurn ?? threadsRecord) !== undefined;
  const read = found ? undefined : unheld;
  const readsTarget = read !== undefined;
  useLayoutEffect(() => {
    if (readsTarget) treeRetry?.abort();
  }, [readsTarget, treeRetry]);
  const landing = useItemLanding(read ?? { key: route.key, kind: "issue" }, issue);
  const client = useQueryClient();
  const readKey = read === undefined ? undefined : landingReadKey(read);
  const subscribe = useCallback(
    (onChange: () => void) => client.getQueryCache().subscribe(notifyManager.batchCalls(onChange)),
    [client]
  );
  const state = useSyncExternalStore(subscribe, () =>
    readKey === undefined ? undefined : client.getQueryState(readKey)
  );
  const retrying = state?.fetchStatus === "fetching";
  const failures = state?.errorUpdateCount ?? 0;
  const failedBefore = before?.failedBefore ?? (readKey === undefined ? undefined : failures);
  const refused = landing?.kind === "pending" ? ambiguousItems(state?.error) : undefined;
  const settled: Following["settled"] =
    refused !== undefined
      ? { candidates: refused, kind: "ambiguous" }
      : landing?.kind === "pending"
        ? before?.settled
        : landing;
  const target = address.target;
  const named =
    address.document === undefined && (target?.kind === "block" || target?.kind === "children")
      ? target
      : undefined;
  const absent =
    named !== undefined &&
    !found &&
    (readsHeld || (named.kind === "children" && before?.absent === true));
  if (
    before === undefined ||
    before.absent !== absent ||
    before.found !== found ||
    before.failedBefore !== failedBefore ||
    before.settled?.kind !== settled?.kind ||
    !sameMatches(before.settled, settled)
  ) {
    setFollowed({ absent, failedBefore, found, key: following, settled });
  }
  if (threadsRecord !== undefined) return undefined;
  if (historyTurn !== undefined && ancestor !== undefined) {
    return { ancestor, id: historyTurn, kind: "agents-only" };
  }
  if (found) return undefined;
  if (absent) return { kind: "absent", target: named };
  if (read === undefined || settled === undefined || settled.kind === "turn") return undefined;
  return {
    failure: failures - (failedBefore ?? failures),
    kind: "landing",
    landing: settled,
    retrying,
    route: read,
  };
}

function sameMatches(stored: Following["settled"], settled: Following["settled"]): boolean {
  if (stored?.kind !== "ambiguous" || settled?.kind !== "ambiguous") return true;
  const { candidates } = settled;
  return (
    stored.candidates.length === candidates.length &&
    stored.candidates.every((item, at) => item === candidates[at])
  );
}
