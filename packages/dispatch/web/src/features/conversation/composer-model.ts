import type { AnchorSourceRange } from "@legion/contracts/dispatch-api";
import type { BlockQuoteRange } from "@legion/proof-editor/display";
import type { QueryKey } from "@tanstack/react-query";

import type { Actor, DeliveryCapability, DisplayTree } from "../../api/types";
import type { RecordMarkPlacement } from "../doc/editor";
import type { DeletablePost } from "../refs/post-marks";

export type ComposerOwner =
  | { readonly kind: "issue"; readonly issueKey: string }
  | { readonly kind: "artifact"; readonly artifactId: string; readonly project: string }
  | { readonly kind: "session"; readonly sessionId: string };

export function issueComposerKey(issueKey: string, outline: boolean): QueryKey {
  return [outline ? "issue-composer" : "conversation-composer", issueKey];
}

export function commentListKey(owner: Exclude<ComposerOwner, { kind: "session" }>): QueryKey {
  return owner.kind === "issue"
    ? ["comments", owner.issueKey]
    : ["artifact", owner.artifactId, "comments"];
}

export type ComposerKind = "ask" | "comment" | "suggestion";

export type ComposerAnchor =
  | {
      readonly artifact: string;
      readonly block_range?: never;
      readonly mark_id: string;
      readonly occurrence?: never;
      readonly placement?: RecordMarkPlacement;
      readonly quote: string;
      readonly source_range?: never;
      readonly source_snapshot?: never;
    }
  | {
      readonly artifact: string;
      readonly block_range?: never;
      readonly mark_id?: never;
      readonly occurrence: number;
      readonly placement?: never;
      readonly quote: string;
      readonly source_range?: never;
      readonly source_snapshot?: never;
    }
  | {
      readonly artifact: string;
      readonly block_range: BlockQuoteRange;
      readonly mark_id?: never;
      readonly occurrence?: never;
      readonly placement?: never;
      readonly quote: string;
      readonly source_range?: never;
      readonly source_snapshot?: never;
    }
  | {
      readonly artifact: string;
      readonly block_range?: never;
      readonly mark_id?: never;
      readonly occurrence?: never;
      readonly placement?: never;
      readonly quote: string;
      readonly source_range?: never;
      readonly source_snapshot: string;
    }
  | {
      readonly artifact: string;
      readonly block_range?: never;
      readonly mark_id?: never;
      readonly occurrence?: never;
      readonly placement?: never;
      readonly quote: string;
      readonly source_range: AnchorSourceRange;
      readonly source_snapshot?: never;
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
  comments: readonly ReadPost[],
  messages: readonly { readonly message: ReadPost; readonly replies: readonly ReadPost[] | null }[]
): ReplyParent | undefined {
  if (target === null) return undefined;
  if (target.parentKind === "comment") {
    return comments.find((comment) => comment.id === target.id);
  }
  for (const read of messages) {
    if (read.message.id === target.id) return read.message;
    const reply = read.replies?.find((message) => message.id === target.id);
    if (reply !== undefined) return reply;
  }
  return undefined;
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
