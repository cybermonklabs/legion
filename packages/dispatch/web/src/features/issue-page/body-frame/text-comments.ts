import type { ComposerKind } from "../../conversation/composer-model";
import type { Thread } from "../../margin/useMarginItems";
import { commentTargets, outlineKind } from "../outline/node-kind-tables";
import type { OutlineNode, OutlinePlacement, OutlineSource } from "../outline/outline-source";

export type CommentNode = Pick<
  OutlineNode,
  "id" | "kind" | "supertag" | "text" | "visibility" | "memo"
>;

export interface CommentReadiness {
  readonly anchorReady: boolean;
  readonly composerAvailable: boolean;
}

/** D7 applies to the stored kind, including a child issue that happens to carry a supertag. */
export function canCommentOnNode(node: CommentNode, readiness: CommentReadiness): boolean {
  const kind = outlineKind(node);
  return (
    node.kind !== "issue" &&
    node.visibility !== "author" &&
    node.text.trim() !== "" &&
    kind !== undefined &&
    commentTargets[kind] &&
    readiness.anchorReady &&
    readiness.composerAvailable
  );
}

/** The identity comes from served anchors, never from looking for matching words. */
export type TextCommentTarget =
  | { readonly kind: "node"; readonly nodeId: string }
  | { readonly kind: "document"; readonly artifactId: string; readonly blockId: string }
  | {
      readonly kind: "reply";
      readonly parentKind: "ask" | "comment" | "message";
      readonly parentId: string;
      readonly blockId: string;
    };

export interface TextCommentSelection {
  readonly nodeId: string;
  readonly quote: string;
  readonly occurrence: number;
  readonly start: number;
  readonly end: number;
  readonly target: TextCommentTarget;
}

export interface TextSelectionExtent {
  readonly startNodeId: string;
  readonly endNodeId: string;
  readonly start: number;
  readonly end: number;
  /** The text of this node's own words surface, not the whole document or a neighbouring row. */
  readonly text: string;
}

/** DOM offsets identify the occurrence. A word search can count preceding occurrences, but
 * cannot invent a block, mark or node anchor. No cross-node or empty range is admitted. */
export function admitTextSelection(
  node: CommentNode,
  extent: TextSelectionExtent,
  target: TextCommentTarget | undefined,
  readiness: CommentReadiness
): TextCommentSelection | undefined {
  if (
    !canCommentOnNode(node, readiness) ||
    target === undefined ||
    extent.startNodeId !== node.id ||
    extent.endNodeId !== node.id ||
    extent.start < 0 ||
    extent.end <= extent.start ||
    extent.end > extent.text.length ||
    (target.kind === "node" && target.nodeId !== node.id) ||
    (target.kind === "document" && (target.artifactId === "" || target.blockId === "")) ||
    (target.kind === "reply" && (target.parentId === "" || target.blockId === ""))
  ) {
    return undefined;
  }
  const quote = extent.text.slice(extent.start, extent.end);
  if (quote.trim() === "") return undefined;
  let occurrence = 0;
  let before = extent.text.indexOf(quote);
  while (before >= 0 && before < extent.start) {
    occurrence += 1;
    before = extent.text.indexOf(quote, before + quote.length);
  }
  return { end: extent.end, nodeId: node.id, occurrence, quote, start: extent.start, target };
}

/** Only the first line is a preview. Its one ellipsis is included in the <80 character limit. */
export function formatThreadQuote(quote: string): string {
  const first = quote.split(/\r?\n/, 1)[0]?.trim() ?? "";
  if (first.length < 80) return first;
  const prefix = first.slice(0, 78);
  const boundary = prefix.search(/\s+\S*$/);
  const cut = boundary > 0 ? prefix.slice(0, boundary) : "";
  return `${cut.replace(/…+$/, "").trimEnd()}…`;
}

export type TextThreadRootKind = "comment" | "message" | "reply";
export const MARGIN_THREAD_GAP_PX = 8;

export interface MarginThreadMetric {
  readonly key: string;
  readonly quoteTop: number;
  readonly nodeTop: number;
  readonly height: number;
  readonly orphaned?: boolean;
}

export interface PositionedMarginThread<T> {
  readonly item: T;
  readonly top: number;
}

/** The shared stack's forward packing followed by one translation pins the focused card.
 * Negative tops are intentional: the host must not clip preceding cards to pin a later one. */
export function layoutMarginThreads<T extends MarginThreadMetric>(
  threads: readonly T[],
  focusedKey?: string
): readonly PositionedMarginThread<T>[] {
  const seen = new Set<string>();
  const wanted = (item: T) => (item.orphaned === true ? item.nodeTop : item.quoteTop);
  const ordered = threads
    .filter((item) => {
      if (seen.has(item.key)) return false;
      seen.add(item.key);
      return true;
    })
    .sort((left, right) => wanted(left) - wanted(right));
  let bottom = 0;
  const result = ordered.map((item) => {
    const top = Math.max(wanted(item), bottom);
    bottom = top + item.height + MARGIN_THREAD_GAP_PX;
    return { item, top };
  });
  const focused = result.find(({ item }) => item.key === focusedKey);
  if (focused === undefined) return result;
  const shift = wanted(focused.item) - focused.top;
  return shift === 0 ? result : result.map(({ item, top }) => ({ item, top: top + shift }));
}

export interface TextCommentThread {
  readonly thread: Thread;
  readonly nodeId: string;
  readonly rootKind: TextThreadRootKind;
  /** The server marks a removed quote; absence of a matching DOM mark never creates an anchor. */
  readonly orphaned?: boolean;
  readonly quotedItemDeleted?: boolean;
}

/** Only served anchors and explicit reply quotes make a margin thread. A deleted quoted item
 * or an answer with no quote is a reply row; an ordinary issue post stays a post row. */
export function textCommentPlacement(item: TextCommentThread): "thread" | "reply-row" | "post-row" {
  const root = item.thread.root.comment;
  if (item.thread.anchor !== null || root.anchor !== null) return "thread";
  const block = root.reply_block;
  if (
    block != null &&
    block.removed !== true &&
    item.quotedItemDeleted !== true &&
    "quote" in block &&
    typeof block.quote === "string" &&
    block.quote.trim() !== ""
  ) {
    return "thread";
  }
  return item.rootKind !== "comment" || root.reply_to !== null || root.ask_id !== null
    ? "reply-row"
    : "post-row";
}

export interface PlacedTextCommentThread extends TextCommentThread {
  readonly placement: OutlinePlacement;
}

/** A node drawn twice gets one thread at its stored parent. Hidden targets climb only to a
 * drawn node, never to the issue; a restating decision uses the ask returned by the read. */
export function placeTextCommentThreads(
  source: OutlineSource,
  threads: readonly TextCommentThread[],
  drawn: readonly OutlinePlacement[]
): readonly PlacedTextCommentThread[] {
  const byNode = new Map<string, OutlinePlacement[]>();
  for (const placement of drawn) {
    const held = byNode.get(placement.nodeId);
    if (held === undefined) byNode.set(placement.nodeId, [placement]);
    else held.push(placement);
  }
  const result: PlacedTextCommentThread[] = [];
  const seen = new Set<string>();
  for (const item of threads) {
    if (textCommentPlacement(item) !== "thread") continue;
    if (seen.has(item.thread.key)) continue;
    seen.add(item.thread.key);
    let nodeId: string | undefined = source.restated.get(item.nodeId) ?? item.nodeId;
    const visited = new Set<string>();
    while (nodeId !== undefined && !visited.has(nodeId)) {
      visited.add(nodeId);
      const node: OutlineNode | undefined =
        source.nodes.get(nodeId) ?? source.noRowNodes.get(nodeId);
      if (node?.kind === "issue") break;
      const candidates = byNode.get(nodeId);
      const placement =
        candidates?.find((candidate) => candidate.parentId === (node?.parent?.id ?? null)) ??
        (candidates?.length === 1 ? candidates[0] : undefined);
      if (placement !== undefined) {
        result.push({ ...item, placement });
        break;
      }
      nodeId = node?.parent?.id;
    }
  }
  return result;
}

export interface ReaderTextComment {
  readonly id: string;
  readonly nodeId: string;
  readonly authorId: string;
  readonly onText: boolean;
}

export interface ReaderTextCommentEntry extends ReaderTextComment {
  readonly targetKind: string;
}

/** Pass the unfiltered canonical tree order, not the current view's filtered rows. */
export function readerCommentsInTreeOrder(
  tree: readonly OutlineNode[],
  comments: readonly ReaderTextComment[],
  readerId: string
): readonly ReaderTextCommentEntry[] {
  const byNode = new Map<string, ReaderTextComment[]>();
  for (const comment of comments) {
    if (!comment.onText || comment.authorId !== readerId) continue;
    const held = byNode.get(comment.nodeId);
    if (held === undefined) byNode.set(comment.nodeId, [comment]);
    else held.push(comment);
  }
  const nodes = new Map(tree.map((node) => [node.id, node]));
  const children = new Map<string | null, OutlineNode[]>();
  for (const node of tree) {
    const parent = node.parent !== null && nodes.has(node.parent.id) ? node.parent.id : null;
    const siblings = children.get(parent);
    if (siblings === undefined) children.set(parent, [node]);
    else siblings.push(node);
  }
  const result: ReaderTextCommentEntry[] = [];
  const seen = new Set<string>();
  const visited = new Set<string>();
  const pending = [...(children.get(null) ?? [])].reverse();
  while (pending.length > 0) {
    const node = pending.pop();
    if (node === undefined || visited.has(node.id)) continue;
    visited.add(node.id);
    const nested = children.get(node.id);
    if (nested !== undefined) {
      for (let index = nested.length - 1; index >= 0; index -= 1) {
        const child = nested[index];
        if (child !== undefined) pending.push(child);
      }
    }
    const kind = outlineKind(node);
    if (kind === "result" || kind === "plan_task") continue;
    for (const comment of byNode.get(node.id) ?? []) {
      if (seen.has(comment.id)) continue;
      seen.add(comment.id);
      result.push({ ...comment, targetKind: kind ?? node.kind });
    }
  }
  return result;
}

export interface TextCommentAddress {
  readonly itemId: string;
  readonly threadId: string;
  readonly nodeId: string;
  readonly orphaned?: boolean;
}

export type TextCommentRoute =
  | {
      readonly kind: "drawn";
      readonly view: "conversation" | "graph";
      readonly itemId: string;
      readonly threadId: string;
      readonly nodeId: string;
      readonly align: "quote";
      readonly pageUntilHeld: true;
      readonly unfold: true;
    }
  | { readonly kind: "not-drawn"; readonly message: string };

/** Membership is supplied by both canonical projections, not guessed from a kind or its words. */
export function resolveTextCommentRoute(
  address: TextCommentAddress,
  conversationNodes: ReadonlySet<string>,
  graphNodes: ReadonlySet<string>
): TextCommentRoute {
  const view = conversationNodes.has(address.nodeId)
    ? "conversation"
    : graphNodes.has(address.nodeId)
      ? "graph"
      : undefined;
  if (address.orphaned === true || view === undefined) {
    return {
      kind: "not-drawn",
      message: "This comment's text is not drawn in Conversation or Graph.",
    };
  }
  return {
    align: "quote",
    itemId: address.itemId,
    kind: "drawn",
    nodeId: address.nodeId,
    pageUntilHeld: true,
    threadId: address.threadId,
    unfold: true,
    view,
  };
}

export type CommentComposerPhase =
  | "closed"
  | "draft"
  | "composer/send-pending"
  | "composer/send-success"
  | "composer/send-refused"
  | "composer/quote-changed"
  | "composer/kept-no-quote";

export interface CommentComposerResult {
  readonly id: string;
  readonly nodeId: string;
  readonly placement: "thread" | "reply-row";
}

export interface CommentComposerState {
  readonly phase: CommentComposerPhase;
  readonly draft: string;
  readonly kind: ComposerKind;
  readonly selection: TextCommentSelection | undefined;
  readonly surfaceId: string | undefined;
  readonly announcement: string;
  readonly quoteChanged: boolean;
  readonly result: CommentComposerResult | undefined;
}

export const EMPTY_COMMENT_COMPOSER: CommentComposerState = {
  announcement: "",
  draft: "",
  kind: "comment",
  phase: "closed",
  quoteChanged: false,
  result: undefined,
  selection: undefined,
  surfaceId: undefined,
};

export type CommentComposerEvent =
  | {
      readonly type: "open";
      readonly selection: TextCommentSelection;
      readonly kind?: ComposerKind;
      readonly surfaceId?: string;
    }
  | {
      readonly type: "claim-surface";
      readonly nodeId: string;
      readonly surfaceId: string;
      readonly ownerPresent: boolean;
    }
  | {
      readonly type: "release-surface";
      readonly surfaceId: string;
      readonly nextSurfaceId: string | undefined;
    }
  | { readonly type: "draft"; readonly draft: string }
  | { readonly type: "send" }
  | { readonly type: "accepted"; readonly id: string; readonly quoteKept: boolean }
  | { readonly type: "refused"; readonly reason: string }
  | { readonly type: "quote-changed" }
  | { readonly type: "cancel" };

/** A held send owns its draft and quote until its answer. Only the accepted answer creates a
 * result; a quote-unaware answer explicitly removes the quote and requests a normal reply row. */
export function commentComposerReducer(
  state: CommentComposerState,
  event: CommentComposerEvent
): CommentComposerState {
  switch (event.type) {
    case "open":
      if (state.selection !== undefined) return state;
      return {
        ...EMPTY_COMMENT_COMPOSER,
        kind: event.kind ?? "comment",
        phase: "draft",
        selection: event.selection,
        surfaceId: event.surfaceId,
      };
    case "claim-surface":
      if (
        event.ownerPresent ||
        (state.selection?.nodeId ?? state.result?.nodeId) !== event.nodeId
      ) {
        return state;
      }
      return { ...state, surfaceId: event.surfaceId };
    case "release-surface":
      return state.surfaceId === event.surfaceId && event.nextSurfaceId !== undefined
        ? { ...state, surfaceId: event.nextSurfaceId }
        : state;
    case "draft":
      if (state.selection === undefined || state.phase === "composer/send-pending") return state;
      return { ...state, draft: event.draft };
    case "send":
      if (
        state.selection === undefined ||
        state.draft.trim() === "" ||
        state.phase === "composer/send-pending"
      ) {
        return state;
      }
      return {
        ...state,
        announcement: state.quoteChanged ? "The quoted words changed. Sending…" : "Sending…",
        phase: "composer/send-pending",
      };
    case "refused":
      if (state.phase !== "composer/send-pending") return state;
      return {
        ...state,
        announcement: state.quoteChanged
          ? `The quoted words changed. ${event.reason}`
          : event.reason,
        phase: "composer/send-refused",
      };
    case "quote-changed":
      if (state.selection === undefined) return state;
      return {
        ...state,
        announcement: "The quoted words changed since you selected them.",
        phase: state.phase === "composer/send-pending" ? state.phase : "composer/quote-changed",
        quoteChanged: true,
      };
    case "accepted":
      if (state.phase !== "composer/send-pending" || state.selection === undefined) return state;
      return {
        ...EMPTY_COMMENT_COMPOSER,
        announcement: event.quoteKept
          ? state.quoteChanged
            ? "The quoted words changed. Your comment was sent."
            : "Comment sent."
          : "Your reply was sent without a quote. It is drawn as a reply row.",
        phase: event.quoteKept ? "composer/send-success" : "composer/kept-no-quote",
        surfaceId: state.surfaceId,
        result: {
          id: event.id,
          nodeId: state.selection.nodeId,
          placement: event.quoteKept ? "thread" : "reply-row",
        },
      };
    case "cancel":
      return state.phase === "composer/send-pending" ? state : EMPTY_COMMENT_COMPOSER;
  }
}
