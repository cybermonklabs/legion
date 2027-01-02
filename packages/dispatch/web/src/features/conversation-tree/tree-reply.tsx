import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { EVENT_FRESH } from "../refs/reference-queries";
import { type ConversationPages, conversationTreeQuery } from "./useConversationTree";

export type ReplyPlace = "history" | "tree";

export interface TreeReply {
  readonly placeOf: (comment: string) => ReplyPlace | undefined;
  readonly replyTo: (comment: string) => void;
}

export interface TreeReplyPending {
  readonly comment: string | null;
  readonly take: () => void;
}

interface OfferedReply {
  readonly holds: (comment: string) => boolean;
  readonly shown: boolean;
}

interface TreeReplyRegistry {
  readonly offer: (reply: OfferedReply | undefined) => void;
  readonly offered: OfferedReply | undefined;
  readonly pending: TreeReplyPending;
  readonly reply: (comment: string) => void;
  readonly threads: boolean;
  readonly writes: boolean;
}

interface PlacedComments {
  readonly comments: ReadonlySet<string>;
  readonly mayWrite: boolean;
}

const TreeReplyContext = createContext<TreeReplyRegistry | undefined>(undefined);

const PLACED = new WeakMap<ConversationPages, PlacedComments>();

function placedOf(read: ConversationPages): PlacedComments {
  const known = PLACED.get(read);
  if (known !== undefined) return known;
  const placed: PlacedComments = {
    comments: new Set(
      read.pages.flatMap((page) =>
        page.nodes.filter((node) => node.kind === "comment").map((node) => node.id)
      )
    ),
    mayWrite: read.pages[0]?.may_write === true,
  };
  PLACED.set(read, placed);
  return placed;
}

export function TreeReplyProvider({
  children,
  show,
  threads,
  writes,
}: {
  readonly children: ReactNode;
  readonly show: () => void;
  readonly threads: boolean;
  readonly writes: boolean;
}): ReactNode {
  const [offered, offer] = useState<OfferedReply | undefined>(undefined);
  const [comment, setComment] = useState<string | null>(null);
  const showNow = useRef(show);
  showNow.current = show;
  const take = useCallback(() => setComment(null), []);
  const registry = useMemo<TreeReplyRegistry>(
    () => ({
      offer,
      offered,
      pending: { comment, take },
      reply: (next) => {
        setComment(next);
        if (offered?.shown !== true) showNow.current();
      },
      threads,
      writes,
    }),
    [comment, offered, take, threads, writes]
  );
  return <TreeReplyContext.Provider value={registry}>{children}</TreeReplyContext.Provider>;
}

export function useTreeReply(issueKey: string): TreeReply | undefined {
  const registry = useContext(TreeReplyContext);
  const placed = useQuery({
    ...conversationTreeQuery(issueKey),
    ...EVENT_FRESH,
    enabled: registry !== undefined,
    select: placedOf,
  }).data;
  return useMemo(() => {
    if (registry === undefined) return undefined;
    const { offered, reply, threads, writes } = registry;
    return {
      placeOf: (comment: string): ReplyPlace | undefined => {
        if (placed === undefined) return undefined;
        if (!placed.comments.has(comment)) return threads ? "history" : undefined;
        if (offered !== undefined) return offered.holds(comment) ? "tree" : undefined;
        return writes && placed.mayWrite ? "tree" : undefined;
      },
      replyTo: reply,
    };
  }, [placed, registry]);
}

export function useTreeReplyPending(): TreeReplyPending | undefined {
  return useContext(TreeReplyContext)?.pending;
}

export function useOfferTreeReply(holds: (comment: string) => boolean, shown: boolean): void {
  const offer = useContext(TreeReplyContext)?.offer;
  useEffect(() => {
    if (offer === undefined) return;
    offer({ holds, shown });
    return () => offer(undefined);
  }, [holds, offer, shown]);
}
