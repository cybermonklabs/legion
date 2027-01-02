import type { Actor, DisplayTree } from "@legion/contracts";
import type {
  ConversationNode,
  NodeAnswer,
  NodeResolution,
  ResolutionKind,
} from "./conversation-wire";

const RESOLUTION_KINDS: readonly unknown[] = [
  "resolved",
  "retracted",
  "declined",
] satisfies ResolutionKind[];

type Fields = Readonly<Record<string, unknown>>;

function isFields(value: unknown): value is Fields {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function holdsOwnStrings(fields: Fields): fields is Readonly<Record<string, string>> {
  for (const key in fields) {
    if (!Object.hasOwn(fields, key) || typeof fields[key] !== "string") return false;
  }
  return true;
}

function attributesOf(value: unknown): Readonly<Record<string, string>> {
  if (!isFields(value)) return {};
  if (holdsOwnStrings(value)) return value;
  return Object.fromEntries(
    Object.entries(value).filter((entry): entry is [string, string] => typeof entry[1] === "string")
  );
}

function isString(value: unknown): value is string {
  return typeof value === "string";
}

function servesOf(value: unknown): readonly string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  return value.every(isString) ? value : value.filter(isString);
}

function isActor(value: unknown): value is Actor {
  return isFields(value) && isString(value.id) && isString(value.kind);
}

function isKind(value: unknown): value is ResolutionKind {
  return RESOLUTION_KINDS.includes(value);
}

function isWhole(fields: Fields): fields is Fields & NodeResolution {
  return (
    isKind(fields.kind) && isString(fields.reason) && isActor(fields.by) && isString(fields.at)
  );
}

function resolutionOf(value: unknown): NodeResolution | undefined {
  if (!isFields(value)) return undefined;
  if (isWhole(value)) return value;
  const { at, by, kind, reason, reason_tree } = value;
  return {
    at: isString(at) ? at : undefined,
    by: isActor(by) ? by : undefined,
    kind: isKind(kind) ? kind : "resolved",
    reason: isString(reason) ? reason : "",
    ...(isString(reason) && reason_tree !== undefined
      ? { reason_tree: reason_tree as DisplayTree }
      : {}),
  };
}

function isWholeAnswer(fields: Fields): fields is Fields & NodeAnswer {
  return (
    isActor(fields.by) &&
    isString(fields.at) &&
    (fields.first_at === undefined || isString(fields.first_at)) &&
    Array.isArray(fields.selected) &&
    fields.selected.every(isString) &&
    (fields.text === null || isString(fields.text))
  );
}

function answerOf(value: unknown): NodeAnswer | undefined {
  if (!isFields(value)) return undefined;
  if (isWholeAnswer(value)) return value;
  const { at, by, first_at, selected, selected_trees, text, text_tree } = value;
  const chosen = servesOf(selected) ?? [];
  return {
    at: isString(at) ? at : undefined,
    by: isActor(by) ? by : undefined,
    ...(isString(first_at) ? { first_at } : {}),
    selected: chosen,
    ...(chosen === selected && Array.isArray(selected_trees)
      ? { selected_trees: selected_trees as DisplayTree[] }
      : {}),
    text: isString(text) ? text : null,
    ...(text_tree === undefined ? {} : { text_tree: text_tree as DisplayTree }),
  };
}

export const CONSTRAINT_FIELDS = [
  "standard",
  "measurement",
  "reference",
  "value",
  "taken_where",
] as const;

function constraintWords(
  node: ConversationNode,
  attributes: Readonly<Record<string, string>>
): Partial<Pick<ConversationNode, "text" | "text_tree">> {
  if (node.text !== "" || (node.kind !== "constraint" && node.supertag !== "constraint")) return {};
  const name = CONSTRAINT_FIELDS.slice(0, 2).find((field) => attributes[field]?.trim());
  if (name === undefined) return {};
  const tree = node.attribute_trees?.[name] as DisplayTree | undefined;
  return { text: attributes[name] ?? "", ...(tree === undefined ? {} : { text_tree: tree }) };
}

export function readNode(node: ConversationNode): ConversationNode {
  const attributes = attributesOf(node.attributes);
  const serves = servesOf(node.serves);
  const resolution = resolutionOf(node.resolution);
  const answer = answerOf(node.answer);
  const words = constraintWords(node, attributes);
  if (
    attributes === node.attributes &&
    serves === node.serves &&
    resolution === node.resolution &&
    answer === node.answer &&
    words.text === undefined
  ) {
    return node;
  }
  return { ...node, answer, attributes, resolution, serves, ...words };
}
