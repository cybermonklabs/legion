import type { Actor } from "@legion/contracts";
import type { AgentText } from "./AgentName";

export interface DeletablePost {
  readonly deleted_at?: string | null;
  readonly deleted_by?: Actor | null;
}

export interface PostDeletion {
  readonly at: string;
  readonly by: Actor | null;
}

export function postDeletion(post: DeletablePost | undefined): PostDeletion | null {
  const at = post?.deleted_at;
  if (at === undefined || at === null) {
    return null;
  }
  return { at, by: post?.deleted_by ?? null };
}

export const POST_MARK_WORDS = Object.freeze({
  deleted: "Deleted",
  deleted_by: "Deleted by",
  edited: "edited",
} as const);

export function deletedLineText(deleted: PostDeletion, text: Pick<AgentText, "label">): string {
  return deleted.by === null
    ? POST_MARK_WORDS.deleted
    : `${POST_MARK_WORDS.deleted_by} ${text.label(deleted.by)}`;
}

export function editedName(words: string, edited: boolean): string {
  return !edited || words === "" ? words : `${words} · ${POST_MARK_WORDS.edited}`;
}
