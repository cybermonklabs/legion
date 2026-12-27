import type { QueryKey } from "@tanstack/react-query";

import type { Actor, DeliveryCapability, DisplayTree } from "../../api/types";
import type { RecordMarkPlacement } from "../doc/editor";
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
      readonly artifact: string;
      readonly mark_id: string;
      readonly occurrence?: never;
      readonly placement?: RecordMarkPlacement;
      readonly quote: string;
    }
  | {
      readonly artifact: string;
      readonly mark_id?: never;
      readonly occurrence: number;
      readonly placement?: never;
      readonly quote: string;
    };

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
  readonly thread?: {
    readonly delivery: DeliveryCapability;
    readonly target: string;
  };
  readonly to?: string;
}

export type ReplyParent = DeletablePost & { readonly edited_at?: string | null };

type ReadPost = ReplyParent & { readonly id: string };

export function replyParentOf(
  target: ReplyTarget | null,
  posts: readonly ReadPost[]
): ReplyParent | undefined {
  if (target === null || target.parentKind === "ask") return undefined;
  return posts.find((post) => post.id === target.id);
}

interface Mentioning {
  readonly mentions?: readonly { readonly added_at?: string; readonly target: string }[] | null;
  readonly send_key_form?: "comment" | "message" | null;
}

/**
 * The parties a reply to `post` goes to. A post in the message form goes by the mentions it was
 * written with, since an edit never gave a message a target; any other comment by all it has now.
 */
export function replyTargets(post: Mentioning): readonly string[] {
  return (post.mentions ?? []).flatMap((mention) =>
    post.send_key_form === "message" && mention.added_at !== undefined ? [] : [mention.target]
  );
}

/** The thread with `target` that holds `posts`, in the mode of the newest delivery to it. */
export function threadWith(
  target: string,
  posts: readonly DeliveredPost[]
): NonNullable<ReplyTarget["thread"]> {
  return { delivery: newestDelivery(posts, target) ?? "steer", target };
}

/** Whom a reply in the thread of `root`, which holds `posts`, goes to when it names nobody. */
export function agentThreadOf(
  root: Mentioning,
  posts: readonly DeliveredPost[]
): ReplyTarget["thread"] {
  const [target, ...others] = replyTargets(root);
  return target === undefined || others.length > 0 ? undefined : threadWith(target, posts);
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
