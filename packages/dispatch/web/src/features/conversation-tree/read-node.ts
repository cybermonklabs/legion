import type { Actor, DisplayTree } from "../../api/types";
import type {
  ConversationNode,
  NodeAnswer,
  NodeResolution,
  ResolutionKind,
  ServedAbove,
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

function isAbove(value: unknown): value is ServedAbove {
  return (
    isFields(value) &&
    [value.address, value.first_line, value.issue].every(
      (each) => each === undefined || isString(each)
    )
  );
}

function servesAboveOf(value: unknown): readonly ServedAbove[] | undefined {
  if (!Array.isArray(value)) return undefined;
  return value.every(isAbove) ? value : value.filter(isAbove);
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
  const { at, by, kind, reason } = value;
  return {
    at: isString(at) ? at : undefined,
    by: isActor(by) ? by : undefined,
    kind: isKind(kind) ? kind : "resolved",
    reason: isString(reason) ? reason : "",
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
  const { at, by, first_at, selected, text, text_tree } = value;
  return {
    at: isString(at) ? at : undefined,
    by: isActor(by) ? by : undefined,
    ...(isString(first_at) ? { first_at } : {}),
    selected: servesOf(selected) ?? [],
    text: isString(text) ? text : null,
    ...(text_tree === undefined ? {} : { text_tree: text_tree as DisplayTree }),
  };
}

export function readNode(node: ConversationNode): ConversationNode {
  const attributes = attributesOf(node.attributes);
  const serves = servesOf(node.serves);
  const serves_above = servesAboveOf(node.serves_above);
  const resolution = resolutionOf(node.resolution);
  const answer = answerOf(node.answer);
  if (
    attributes === node.attributes &&
    serves === node.serves &&
    serves_above === node.serves_above &&
    resolution === node.resolution &&
    answer === node.answer
  ) {
    return node;
  }
  return { ...node, answer, attributes, resolution, serves, serves_above };
}
