/*
 * RFC 6901 JSON pointers, as `--mutate` takes them: read one value of an answer, and write back an
 * answer that differs in that one value alone. The negative control of `c-api` (verification v38)
 * changes one value of the API's answer and the comparison must fail, so the change has to be
 * exact: one leaf, of the same kind, and nothing else.
 */

/** JSON as a route answers it. */
export type Json = null | boolean | number | string | Json[] | { [member: string]: Json };

/** A leaf of an answer: the values the driver compares. */
export type Scalar = null | boolean | number | string;

export class PointerError extends Error {}

const isObject = (value: Json): value is { [member: string]: Json } =>
  typeof value === "object" && value !== null && !Array.isArray(value);

const arrayIndex = /^(?:0|[1-9][0-9]*)$/;

/** The tokens of an RFC 6901 pointer, with `~1` and `~0` read back as `/` and `~`. */
export function pointerTokens(pointer: string): string[] {
  if (pointer === "") return [];
  if (!pointer.startsWith("/"))
    throw new PointerError(
      `${JSON.stringify(pointer)} is no RFC 6901 pointer: a pointer is empty or starts with "/"`
    );
  return pointer
    .slice(1)
    .split("/")
    .map((token) => token.replaceAll("~1", "/").replaceAll("~0", "~"));
}

/** The pointer of a path of member names and array positions. */
export function pointerOf(path: readonly (string | number)[]): string {
  return path
    .map((step) => `/${String(step).replaceAll("~", "~0").replaceAll("/", "~1")}`)
    .join("");
}

export function readPointer(
  document: Json,
  pointer: string
): { found: true; value: Json } | { found: false } {
  let node: Json = document;
  for (const token of pointerTokens(pointer)) {
    if (Array.isArray(node)) {
      if (!arrayIndex.test(token)) return { found: false };
      const item = node[Number(token)];
      if (item === undefined) return { found: false };
      node = item;
      continue;
    }
    if (!isObject(node)) return { found: false };
    const member = node[token];
    if (member === undefined) return { found: false };
    node = member;
  }
  return { found: true, value: node };
}

// A time with its seconds moved by one names another instant and keeps RFC 3339's shape, so a
// mutated timestamp is still a timestamp and the comparison fails on the instant alone.
const rfc3339Seconds = /^(\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:)([0-5]\d)(.*)$/;

function otherText(value: string): string {
  const match = rfc3339Seconds.exec(value);
  if (match === null) return `${value}-changed`;
  const [, head = "", second = "00", tail = ""] = match;
  return `${head}${String((Number(second) + 1) % 60).padStart(2, "0")}${tail}`;
}

/** Another value of the same kind: a number one higher, the other boolean, another text, 0 for null. */
function otherValue(value: Json): Scalar {
  if (typeof value === "number") return value + 1;
  if (typeof value === "boolean") return !value;
  if (typeof value === "string") return otherText(value);
  if (value === null) return 0;
  throw new PointerError(
    "a mutation changes one value: a number, a text, a boolean or a null, not a list or an object"
  );
}

function written(node: Json, tokens: readonly string[], at: number, value: Json): Json {
  const token = tokens[at];
  if (token === undefined) return value;
  if (Array.isArray(node))
    return node.map((item, position) =>
      position === Number(token) ? written(item, tokens, at + 1, value) : item
    );
  if (!isObject(node)) throw new PointerError("the pointer runs past a leaf of the answer");
  return Object.fromEntries(
    Object.entries(node).map(([member, held]) => [
      member,
      member === token ? written(held, tokens, at + 1, value) : held,
    ])
  );
}

/** `document` with the one value at `pointer` changed to another of the same kind. */
export function mutate(
  document: Json,
  pointer: string
): { document: Json; from: Scalar; to: Scalar } {
  const found = readPointer(document, pointer);
  if (!found.found)
    throw new PointerError(`the answer has no member at the pointer ${JSON.stringify(pointer)}`);
  const to = otherValue(found.value);
  return {
    document: written(document, pointerTokens(pointer), 0, to),
    from: found.value as Scalar,
    to,
  };
}

/** Every leaf of `node`, by its pointer: a scalar, an empty list or an object with no member. */
export function leaves(node: Json, path: readonly (string | number)[] = []): string[] {
  if (Array.isArray(node))
    return node.length === 0
      ? [pointerOf(path)]
      : node.flatMap((item, position) => leaves(item, [...path, position]));
  if (isObject(node)) {
    const members = Object.entries(node);
    return members.length === 0
      ? [pointerOf(path)]
      : members.flatMap(([member, held]) => leaves(held, [...path, member]));
  }
  return [pointerOf(path)];
}
