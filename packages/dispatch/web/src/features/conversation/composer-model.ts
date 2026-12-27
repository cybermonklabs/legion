import type { QueryKey } from "@tanstack/react-query";

import type { Actor, DeliveryCapability, DisplayTree } from "../../api/types";
import type { RecordMarkPlacement } from "../doc/editor";
import type { DeletablePost } from "../refs/post-marks";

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

export function agentThreadOf(root: {
  readonly mentions?: readonly { readonly target: string }[] | null;
}): ReplyTarget["thread"] {
  const mentions = root.mentions ?? [];
  const [only] = mentions;
  return mentions.length === 1 && only !== undefined
    ? { delivery: "steer", target: only.target }
    : undefined;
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
