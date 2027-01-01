import type { QueryKey } from "@tanstack/react-query";

import type { Actor, DeliveryCapability, DisplayTree } from "../../api/types";
import type { RecordMarkPlacement, RetypedMark } from "../doc/editor";
import type { DeletablePost } from "../refs/post-marks";
import { type DeliveredPost, newestDelivery } from "./delivery";

export type ComposerOwner =
  | { readonly kind: "issue"; readonly issueKey: string }
  | { readonly kind: "artifact"; readonly artifactId: string; readonly project: string }
  | { readonly kind: "session"; readonly sessionId: string };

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
      readonly mark_id: string;
      readonly occurrence?: never;
      readonly placement?: RecordMarkPlacement;
      readonly quote: string;
    }
  | {
      readonly apart: true;
      readonly artifact: string;
      readonly mark_id: string;
      readonly occurrence?: never;
      readonly placement?: never;
      readonly quote: string;
    }
  | {
      readonly apart?: never;
      readonly artifact: string;
      readonly mark_id?: never;
      readonly occurrence: number;
      readonly placement?: never;
      readonly quote: string;
    };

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
