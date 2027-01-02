import type { Actor, DeliveryCapability, DisplayTree } from "@legion/contracts";
import type { BlockQuoteRange } from "@legion/proof-editor/display";
import type { QueryKey } from "@tanstack/react-query";
import type { RecordMarkPlacement, RetypedMark } from "../doc/editor";
import type { DeletablePost } from "../refs/post-marks";
import { type DeliveredPost, newestDelivery } from "./delivery";

export type ComposerOwner =
  | { readonly kind: "issue"; readonly issueKey: string }
  | { readonly kind: "artifact"; readonly artifactId: string; readonly project: string }
  | { readonly kind: "session"; readonly sessionId: string };

export function issueComposerKey(issueKey: string, outline: boolean): QueryKey {
  return [outline ? "issue-composer" : "conversation-composer", issueKey];
}

const DOCUMENT_COMMENT = "document-comment";

export function issueDocumentCommentKey(issueKey: string, outline: boolean): QueryKey {
  return [...issueComposerKey(issueKey, outline), DOCUMENT_COMMENT];
}

export const issueDocumentQuoteNavigation = { documentQuote: true } as const;

export function opensIssueDocumentQuote(state: unknown): boolean {
  return (
    state !== null &&
    typeof state === "object" &&
    "documentQuote" in state &&
    state.documentQuote === true
  );
}

export function isIssueDocumentCommentKey(key: QueryKey | undefined): boolean {
  return (
    key?.length === 3 &&
    key[2] === DOCUMENT_COMMENT &&
    (key[0] === "conversation-composer" || key[0] === "issue-composer")
  );
}

export function commentListKey(owner: Exclude<ComposerOwner, { kind: "session" }>): QueryKey {
  return owner.kind === "issue"
    ? ["comments", owner.issueKey]
    : ["artifact", owner.artifactId, "comments"];
}

export type ComposerKind = "ask" | "comment" | "suggestion";

export type ComposerAnchor =
  | {
      readonly apart?: never;
      readonly artifact: string;
      readonly block_range?: never;
      readonly mark_id: string;
      readonly occurrence?: never;
      readonly placement?: RecordMarkPlacement;
      readonly quote: string;
      readonly source_snapshot?: never;
    }
  | {
      readonly apart: true;
      readonly artifact: string;
      readonly block_range?: never;
      readonly mark_id: string;
      readonly occurrence?: never;
      readonly placement?: never;
      readonly quote: string;
      readonly source_snapshot?: never;
    }
  | {
      readonly apart?: never;
      readonly artifact: string;
      readonly block_range?: never;
      readonly mark_id?: never;
      readonly occurrence: number;
      readonly placement?: never;
      readonly quote: string;
      readonly source_snapshot?: never;
    }
  | {
      readonly apart?: never;
      readonly artifact: string;
      readonly block_range: BlockQuoteRange;
      readonly mark_id?: never;
      readonly occurrence?: never;
      readonly placement?: never;
      readonly quote: string;
      readonly source_snapshot?: never;
    }
  | {
      readonly apart?: never;
      readonly artifact: string;
      readonly block_range?: never;
      readonly mark_id?: never;
      readonly occurrence?: never;
      readonly placement?: never;
      readonly quote: string;
      readonly source_snapshot: string;
    };

function anchorIdentity(anchor: ComposerAnchor): readonly (string | number | undefined)[] {
  if (anchor.mark_id !== undefined) return [anchor.artifact, anchor.mark_id];
  const range = anchor.block_range;
  return [
    anchor.artifact,
    anchor.occurrence,
    range?.block_id,
    range?.from,
    range?.to,
    anchor.source_snapshot,
    anchor.quote,
  ];
}

export function composerAnchorKey(anchor: ComposerAnchor): string {
  return JSON.stringify(anchorIdentity(anchor));
}

export function sameAnchor(a: ComposerAnchor | undefined, b: ComposerAnchor | undefined): boolean {
  if (a === undefined || b === undefined) return a === b;
  const first = anchorIdentity(a);
  const second = anchorIdentity(b);
  return first.length === second.length && first.every((value, index) => value === second[index]);
}

export function markAnchor(
  artifact: string,
  { markId, placement, quote }: RetypedMark
): ComposerAnchor {
  const at = { artifact, mark_id: markId, quote };
  if (placement === "apart") return { ...at, apart: true };
  return placement === null ? at : { ...at, placement };
}

export function editorPlacement({
  apart,
  placement,
}: ComposerAnchor): RecordMarkPlacement | "apart" | undefined {
  return apart ? "apart" : placement;
}

export interface AnchorRefusal {
  readonly markId: string;
  readonly text: string;
}

export interface ReplyTarget {
  readonly actor: Actor;
  readonly excerpt: string;
  readonly excerptTree?: DisplayTree;
  readonly id: string;
  readonly parentKind: "ask" | "comment" | "message";
  readonly questionDocument?: string | null;
  readonly mentions?: readonly { readonly target: string; readonly title: string }[];
  readonly root?: string;
  readonly thread?: {
    readonly delivery: DeliveryCapability;
    readonly target: string;
  };
  readonly to?: string;
}

export type BeginReply = (target: ReplyTarget, start: "press" | "quote") => boolean;

export type ReplyParent = DeletablePost & { readonly edited_at?: string | null };

type ReadPost = ReplyParent & { readonly id: string };

export function replyParentOf(
  target: ReplyTarget | null,
  posts: readonly ReadPost[]
): ReplyParent | undefined {
  if (target === null || target.parentKind === "ask") return undefined;
  return posts.find((post) => post.id === target.id);
}

export function repliedThread(target: ReplyTarget): string {
  return target.root ?? target.id;
}

interface Mentioning {
  readonly mentions?: readonly { readonly added_at?: string; readonly target: string }[] | null;
  readonly moved?: boolean;
}

/**
 * The parties a reply to `post` goes to, `head` the first post of its thread. In the thread of a
 * post that was a message they are the mentions `post` was written with, since an edit never gave a
 * message a target; in any other, all it has now.
 */
export function replyTargets(post: Mentioning, head: Mentioning = post): readonly string[] {
  return (post.mentions ?? []).flatMap((mention) =>
    head.moved === true && mention.added_at !== undefined ? [] : [mention.target]
  );
}

/** The thread with `target` that holds `posts`, in the mode of the newest delivery to it. */
export function threadWith(
  target: string,
  posts: readonly DeliveredPost[]
): NonNullable<ReplyTarget["thread"]> {
  return { delivery: newestDelivery(posts, target) ?? "steer", target };
}

export function agentThreadOf(
  root: { readonly addressed_to?: string; readonly direct_session_id?: string | null },
  posts: readonly DeliveredPost[]
): ReplyTarget["thread"] {
  const party =
    root.addressed_to ??
    (typeof root.direct_session_id === "string" ? `session:${root.direct_session_id}` : undefined);
  return party === undefined ? undefined : threadWith(party, posts);
}

export type ListedReplies = ReadonlyMap<string, ListedReply>;

export type ListedReply = "deleted" | "standing";

export type ReplyListing = ListedReply | "gone";

export interface DraftIntake {
  readonly drop: () => void;
  readonly take: (
    draft: { readonly body: string; readonly replacement: string },
    to: { readonly owner: ComposerOwner; readonly replyTo: ReplyTarget | null }
  ) => boolean;
}

export function hasUnsavedInput(
  body: string,
  replacement: string,
  options: readonly { readonly description: string; readonly label: string }[] = []
): boolean {
  return (
    body.trim().length > 0 ||
    replacement.trim().length > 0 ||
    options.some((option) => option.label.trim().length > 0 || option.description.trim().length > 0)
  );
}
