import type { AskRead, Comment } from "@legion/contracts";
import { parseDispatchReference } from "../refs/routes";
import type { ConversationNode } from "./conversation-wire";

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
  | "urgency"
>;

interface Place {
  readonly under: string;
  readonly after?: string;
}

type StoredRow = Pick<ConversationNode, "responds_to" | "under" | "visibility">;

const isSet = (value: unknown): boolean => value !== undefined && value !== null;

function standsWhereHeld(node: StoredRow, answered: string | undefined, place: Place): boolean {
  if (node.under !== undefined) return node.under === place.under;
  if (answered !== undefined) return place.under.endsWith(answered);
  return parseDispatchReference(place.under)?.kind === "issue";
}

export function askAgain(
  ask: AskFields,
  node: StoredRow,
  place: Place
): Record<string, unknown> | undefined {
  if (
    !standsWhereHeld(node, undefined, place) ||
    isSet(ask.anchor) ||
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
    ...(node.responds_to === undefined ? {} : { responds_to: node.responds_to }),
  };
}

export function commentAgain(
  comment: Comment,
  node: StoredRow,
  place: Place
): Record<string, unknown> | undefined {
  const parent = comment.answers ?? comment.reply_to;
  const answered = isSet(parent)
    ? `/comment/${parent}`
    : isSet(comment.ask_id)
      ? `/ask/${comment.ask_id}`
      : undefined;
  if (
    !standsWhereHeld(node, answered, place) ||
    isSet(comment.anchor) ||
    isSet(comment.reply_block) ||
    isSet(comment.suggestion)
  ) {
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
    ...(node.visibility === "author" ? { visibility: node.visibility } : {}),
    ...(node.responds_to === undefined ? {} : { responds_to: node.responds_to }),
  };
}
