import type { AskRead, Comment } from "../../api/types";

type AskFields = Pick<
  AskRead["ask"],
  | "anchor"
  | "approval"
  | "approval_artifact"
  | "artifact_id"
  | "asked_of"
  | "block_id"
  | "kind"
  | "multiple"
  | "options"
  | "question"
  | "question_document"
  | "urgency"
>;

interface Place {
  readonly under: string;
  readonly after?: string;
}

const isSet = (value: unknown): boolean => value !== undefined && value !== null;

/** The body that opens a deleted ask again as it stood: each field the route takes at opening, at
 *  its place in the tree. Undefined when the ask holds something that body cannot carry. */
export function askAgain(
  ask: AskFields,
  place: Place,
  respondsTo: string | undefined
): Record<string, unknown> | undefined {
  if (
    isSet(ask.anchor) ||
    isSet(ask.question_document) ||
    isSet(ask.approval) ||
    isSet(ask.approval_artifact) ||
    isSet(ask.artifact_id) ||
    isSet(ask.block_id)
  ) {
    return undefined;
  }
  return {
    question: ask.question,
    kind: ask.kind,
    options: (ask.options ?? []).map((option) =>
      option.description === undefined || option.description === ""
        ? { label: option.label }
        : { description: option.description, label: option.label }
    ),
    multiple: ask.multiple,
    urgency: ask.urgency,
    ...(ask.asked_of === null ? {} : { asked_of: ask.asked_of }),
    ...place,
    ...(respondsTo === undefined ? {} : { responds_to: respondsTo }),
  };
}

/** The body that writes a deleted post again as it stood: its words, its mentions with their one
 *  delivery, who may see it, and its place. Undefined when the post holds something that body
 *  cannot carry. */
export function commentAgain(
  comment: Comment,
  visibility: string,
  place: Place,
  respondsTo: string | undefined
): Record<string, unknown> | undefined {
  if (isSet(comment.anchor) || isSet(comment.reply_block) || isSet(comment.suggestion)) {
    return undefined;
  }
  const mentions = comment.mentions ?? [];
  const deliveries = [...new Set(mentions.map((mention) => mention.delivery))];
  if (deliveries.length > 1) return undefined;
  const delivery = deliveries[0];
  return {
    body: comment.body,
    ...place,
    ...(mentions.length === 0
      ? {}
      : { mentions: mentions.map((mention) => ({ target: mention.target })) }),
    ...(delivery === undefined || delivery === "steer" ? {} : { delivery }),
    ...(visibility === "author" ? { visibility } : {}),
    ...(respondsTo === undefined ? {} : { responds_to: respondsTo }),
  };
}
