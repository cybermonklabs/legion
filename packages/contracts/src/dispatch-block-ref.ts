import type { TextAsk } from "./dispatch-api";
import { directiveNameChar, readAskBlocks, runOf } from "./dispatch-block-reader";
import { hasControlCharacter } from "./dispatch-href";
import { referenceTargetFits, utf8Bytes } from "./dispatch-text-rules";
import {
  ISSUE_NUMBER_SHAPE,
  PROJECT_KEY_PATTERN,
  STEP_TASK_PATTERN,
} from "./dispatch-tools-constants";
import { goTrimSpace } from "./go-blank";
import { referenceSpans } from "./reference-spans";

const encoder = new TextEncoder();

const NONPLAIN_CHARACTER = /[^A-Za-z0-9-]/u;

function percentEncoded(byte: number): string {
  return `%${byte.toString(16).toUpperCase().padStart(2, "0")}`;
}

export function encodeBlockId(id: string): string {
  const start = id.search(NONPLAIN_CHARACTER);
  if (start === -1) return id;
  let encoded = id.slice(0, start);
  for (const character of id.slice(start)) {
    const code = character.charCodeAt(0);
    if (code >= 0x80) {
      for (const byte of encoder.encode(character)) encoded += percentEncoded(byte);
    } else {
      encoded += NONPLAIN_CHARACTER.test(character) ? percentEncoded(code) : character;
    }
  }
  return encoded;
}

export const MAX_BLOCK_ID_BYTES = 256;

export function decodeBlockId(encoded: string): string | undefined {
  if (encoded === "" || encoded.includes("@")) {
    return undefined;
  }
  let id: string;
  try {
    id = decodeURIComponent(encoded);
  } catch {
    return undefined;
  }
  return id === "" || hasControlCharacter(id) ? undefined : id;
}

const MAX_BLOCK_PIN = 9223372036854775807n;

export function parseBlockFragment(encoded: string): { block: string; pin?: string } | undefined {
  const at = encoded.indexOf("@");
  const pin = at === -1 ? undefined : encoded.slice(at + 1).match(/^v([1-9][0-9]*)$/)?.[1];
  if (at !== -1 && (pin === undefined || BigInt(pin) > MAX_BLOCK_PIN)) {
    return undefined;
  }
  const block = decodeBlockId(at === -1 ? encoded : encoded.slice(0, at));
  if (block === undefined) {
    return undefined;
  }
  return pin === undefined ? { block } : { block, pin };
}

export const DISPATCH_BLOCK_ID_ENCODINGS: readonly { id: string; encoded: string }[] = [
  { id: "ship-it", encoded: "ship-it" },
  { id: "q:1", encoded: "q%3A1" },
  { id: "décision:1", encoded: "d%C3%A9cision%3A1" },
  { id: "it's", encoded: "it%27s" },
  { id: "a.b_c~d!e*f(g)", encoded: "a%2Eb%5Fc%7Ed%21e%2Af%28g%29" },
  { id: "x y#z%", encoded: "x%20y%23z%25" },
  { id: "it@v2", encoded: "it%40v2" },
  { id: "📊", encoded: "%F0%9F%93%8A" },
];

export interface DispatchBlockReference {
  readonly issue?: string;
  readonly project?: string;
  readonly document: string;
  readonly block: string;
  readonly pin?: string;
}

const PROJECT_KEY = PROJECT_KEY_PATTERN.source.slice(1, -1);
const ISSUE_KEY = `${PROJECT_KEY}-${ISSUE_NUMBER_SHAPE}`;
const DOCUMENT_SLUG = "[a-z0-9]+(?:-[a-z0-9]+)*";
export const ISSUE_KEY_PATTERN = new RegExp(`^${ISSUE_KEY}$`);
const BLOCK_REFERENCE = new RegExp(
  `^dispatch://(?:(${ISSUE_KEY})/spec|(${ISSUE_KEY}|${PROJECT_KEY})/artifact/(${DOCUMENT_SLUG}))#b-(.*)$`,
  "s"
);
const STORE_UUID = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const ITEM_BLOCK_REFERENCE = new RegExp(
  `^dispatch://(?:${ISSUE_KEY}/(ask|comment|message)|${PROJECT_KEY}/artifact/${DOCUMENT_SLUG}/(ask|comment)|(lens)(?=/${STORE_UUID}#))/([^/?#]+)#b-(.*)$`,
  "s"
);

type BlockItemKind = "ask" | "comment" | "message" | "lens";

export function itemBlockKind(value: string): BlockItemKind | undefined {
  const [reference, ...others] = referenceSpans(value);
  if (reference?.start !== 0 || others.length > 0) {
    return undefined;
  }
  const match = ITEM_BLOCK_REFERENCE.exec(reference.value);
  if (match === null) {
    return undefined;
  }
  const kind = (match[1] ?? match[2] ?? match[3]) as BlockItemKind;
  const id = match[4] ?? "";
  if (/\s/.test(id) || decodeBlockId(id) === undefined) {
    return undefined;
  }
  const fragment = parseBlockFragment(match[5] ?? "");
  const pinnable = kind === "ask" || kind === "comment";
  if (fragment === undefined || (!pinnable && fragment.pin !== undefined)) {
    return undefined;
  }
  return kind;
}

export function formatBlockReference(reference: DispatchBlockReference): string {
  const document =
    reference.issue !== undefined && reference.document === "spec"
      ? `${reference.issue}/spec`
      : `${reference.issue ?? reference.project}/artifact/${reference.document}`;
  const pin = reference.pin === undefined ? "" : `@v${reference.pin}`;
  return `dispatch://${document}#b-${encodeBlockId(reference.block)}${pin}`;
}

export function parseCanonicalBlockReference(value: string): DispatchBlockReference | undefined {
  const match = BLOCK_REFERENCE.exec(value);
  if (match === null) {
    return undefined;
  }
  const [, specIssue, owner, slug, fragment] = match;
  const parsed = parseBlockFragment(fragment ?? "");
  if (parsed === undefined || utf8Bytes(parsed.block) > MAX_BLOCK_ID_BYTES) {
    return undefined;
  }
  const key = specIssue ?? owner ?? "";
  const document = specIssue === undefined ? (slug ?? "") : "spec";
  if (!referenceTargetFits(`${key}/${document}#${parsed.block}`)) {
    return undefined;
  }
  const reference: DispatchBlockReference = {
    ...(ISSUE_KEY_PATTERN.test(key) ? { issue: key } : { project: key }),
    document,
    ...parsed,
  };
  return formatBlockReference(reference) === value ? reference : undefined;
}

export const PARENT_ATTRIBUTE = "parent";

export interface BlockPointerReading {
  readonly type: string;
  readonly attribute: string;
  readonly attrs: Readonly<Record<string, unknown>> | undefined;
  readonly issueTreeCreatableSince: number | undefined;
}

function readsRolePlanNeeds(reading: BlockPointerReading | undefined): boolean {
  if (
    reading?.type !== "plan_task" ||
    reading.attribute !== "needs" ||
    (reading.issueTreeCreatableSince ?? 0) <= 0
  ) {
    return false;
  }
  const { role, steps, owner } = reading.attrs ?? {};
  return (
    typeof role === "string" &&
    goTrimSpace(role) !== "" &&
    (typeof steps !== "string" || goTrimSpace(steps) === "") &&
    (typeof owner !== "string" || owner === "")
  );
}

const REQUIREMENT_NODE_ADDRESS = new RegExp(`^dispatch://requirement/${STORE_UUID}$`);

export function isRequirementNodeAddress(value: string): boolean {
  return REQUIREMENT_NODE_ADDRESS.test(value);
}

function readsRequirementNodes(reading: BlockPointerReading | undefined): boolean {
  return reading?.type === "plan_task" && reading.attribute === "serves";
}

function isIssueOrDefaultTask(value: string): boolean {
  const prefix = "dispatch://";
  if (!value.startsWith(prefix) || hasControlCharacter(value)) return false;
  const address = value.slice(prefix.length);
  const slash = address.indexOf("/");
  const issue = slash === -1 ? address : address.slice(0, slash);
  if (!ISSUE_KEY_PATTERN.test(issue) || !referenceTargetFits(issue)) return false;
  if (slash === -1) return true;
  const path = address.slice(slash + 1);
  const defaultTask = "tasks/default/";
  return path.startsWith(defaultTask) && STEP_TASK_PATTERN.test(path.slice(defaultTask.length));
}

export function parseBlockPointerValue(
  value: string,
  reading?: BlockPointerReading
): string[] | undefined {
  if (blockPointerValueProblem(value, reading) !== undefined) {
    return undefined;
  }
  return value === "" ? [] : value.split(" ");
}

export function blockPointerValueProblem(
  value: string,
  reading?: BlockPointerReading
): string | undefined {
  if (value === "") {
    return undefined;
  }
  if (value.startsWith(" ") || value.endsWith(" ") || value.includes("  ")) {
    return `${JSON.stringify(value)} must be block references separated by exactly one space, with none leading or trailing`;
  }
  return blockPointersProblem(value.split(" "), reading);
}

const BLOCK_REFERENCE_FORMS =
  "dispatch://<ISSUE>/spec#b-<id>, or dispatch://<ISSUE or PROJECT>/artifact/<slug>#b-<id>, the id percent-encoded in upper-case hex except ASCII letters, digits and -, optionally pinned @v<N>";

export function blockPointersProblem(
  values: readonly string[],
  reading?: BlockPointerReading
): string | undefined {
  const allowIssueNeeds = readsRolePlanNeeds(reading);
  const allowRequirementNodes = readsRequirementNodes(reading);
  const seen = new Set<string>();
  for (const value of values) {
    const item = itemBlockKind(value);
    if (item !== undefined) {
      const article = item === "ask" ? "an" : "a";
      return `${JSON.stringify(value)} is a block of ${article} ${item}: a block[] attribute points only at a block of a document`;
    }
    if (
      parseCanonicalBlockReference(value) === undefined &&
      !(allowIssueNeeds && isIssueOrDefaultTask(value)) &&
      !(allowRequirementNodes && isRequirementNodeAddress(value))
    ) {
      if (allowRequirementNodes) {
        return `${JSON.stringify(value)} is not a block reference as Dispatch writes one: ${BLOCK_REFERENCE_FORMS}, nor a requirement of an issue's conversation tree: dispatch://requirement/<uuid>, the uuid in lower case`;
      }
      if (allowIssueNeeds) {
        return `${JSON.stringify(value)} must name a canonical document block, issue, or default task (dispatch://<ISSUE>/tasks/default/<task>)`;
      }
      return `${JSON.stringify(value)} is not a block reference as Dispatch writes one: ${BLOCK_REFERENCE_FORMS}`;
    }
    if (seen.has(value)) {
      return `names ${JSON.stringify(value)} twice`;
    }
    seen.add(value);
  }
  return undefined;
}

export function parentProblem(name: string, pointers: readonly string[]): string | undefined {
  if (name !== PARENT_ATTRIBUTE || pointers.length <= 1) {
    return undefined;
  }
  return `holds ${pointers.length} references; a block has one parent, so it holds at most one`;
}

const atIdBound = `dispatch://CORE-1/spec#b-${"x".repeat(MAX_BLOCK_ID_BYTES)}`;

export const DISPATCH_BLOCK_POINTER_VALUES: readonly {
  value: string;
  ok: boolean;
  why: string;
  problem?: string;
  attribute?: string;
}[] = [
  {
    value: "dispatch://CORE-1/spec#b-x",
    ok: true,
    why: "a block of an issue's primary document",
  },
  {
    value: "dispatch://CORE-1/artifact/notes-md#b-x",
    ok: true,
    why: "a block of an issue's document",
  },
  {
    value: "dispatch://CORE/artifact/handbook-md#b-x",
    ok: true,
    why: "a block of a project's document",
  },
  {
    value: "dispatch://CORE/artifact/spec#b-x",
    ok: true,
    why: "a project's document whose slug is spec",
  },
  { value: "dispatch://CORE-1/spec#b-d%C3%A9cision%3A1", ok: true, why: "a Unicode id" },
  { value: "dispatch://CORE-1/spec#b-x@v2", ok: true, why: "a pinned block" },
  { value: "dispatch://CORE-1/spec#b-x@v9223372036854775807", ok: true, why: "the largest pin" },
  {
    value: "dispatch://CORE-1/spec#b-x dispatch://CORE/artifact/handbook-md#b-y",
    ok: true,
    why: "two references separated by one space",
  },
  { value: "", ok: true, why: "no pointers" },
  { value: atIdBound, ok: true, why: "an id of exactly 256 bytes" },
  {
    value: "dispatch://CORE-1/artifact/spec#b-x",
    ok: false,
    why: "an issue's primary document is written /spec",
  },
  { value: "dispatch://CORE-1/spec", ok: false, why: "a document, not a block" },
  {
    value: "dispatch://agent/s1/artifact/x#b-y",
    ok: false,
    why: "an agent's document has no blocks to point at",
  },
  { value: "dispatch://CORE-1/spec#b-d%c3%a9", ok: false, why: "lower-case hex" },
  { value: "dispatch://CORE-1/spec#b-%41", ok: false, why: "an over-encoded ASCII letter" },
  { value: "dispatch://CORE-1/spec#b-x%2Dy", ok: false, why: "an over-encoded -" },
  { value: "dispatch://CORE-1/spec#b-%FF", ok: false, why: "invalid UTF-8" },
  { value: "dispatch://CORE-1/spec#b-%0A", ok: false, why: "a control character" },
  { value: "dispatch://CORE-1/spec#x", ok: false, why: "a fragment that is not b-" },
  { value: "dispatch://CORE-1/spec#c-x", ok: false, why: "a fragment that is not b-" },
  { value: "dispatch://CORE-1/spec#b-", ok: false, why: "an empty id" },
  { value: `${atIdBound}x`, ok: false, why: "an id over 256 bytes" },
  { value: "dispatch://CORE-1/artifact/notes-md@v2#b-x", ok: false, why: "a versioned document" },
  { value: "dispatch://CORE-1#b-x", ok: false, why: "an issue names no document" },
  {
    value: "dispatch://CORE-1/spec#b-x@v9223372036854775808",
    ok: false,
    why: "a pin past the largest",
  },
  { value: "dispatch://CORE-1/spec#b-x@v01", ok: false, why: "a pin with a leading zero" },
  { value: "dispatch://CORE-1/spec#b-x@v0", ok: false, why: "a pin of zero" },
  {
    value: "https://dispatch.example/issues/CORE-1/spec#b-x",
    ok: false,
    why: "a dashboard URL of a block",
  },
  { value: "dispatch://CORE-1/spec#b-x.", ok: false, why: "trailing punctuation" },
  { value: "dispatch://CORE-1/spec#b-x)", ok: false, why: "a trailing parenthesis" },
  {
    value: "dispatch://CORE-1/spec#b-x,dispatch://CORE-1/spec#b-y",
    ok: false,
    why: "references joined by a comma",
  },
  {
    value: "dispatch://CORE-1/spec#b-x dispatch://CORE-1/spec#b-x",
    ok: false,
    why: "a repeated reference",
  },
  {
    value: "dispatch://CORE-1/spec#b-x  dispatch://CORE-1/spec#b-y",
    ok: false,
    why: "a doubled space",
  },
  { value: " dispatch://CORE-1/spec#b-x", ok: false, why: "a leading space" },
  { value: "dispatch://CORE-1/spec#b-x ", ok: false, why: "a trailing space" },
  {
    value: "dispatch://CORE-1/spec#b-x\tdispatch://CORE-1/spec#b-y",
    ok: false,
    why: "a tab between references",
  },
  {
    value: "dispatch://CORE-1/spec#b-x\uFEFFdispatch://CORE-1/spec#b-y",
    ok: false,
    why: "U+FEFF between references",
  },
  {
    value: "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111#b-b2",
    ok: false,
    why: "a block of an issue's comment",
    problem: "is a block of a comment: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111#b-b2@v1",
    ok: false,
    why: "a block of a revision of an issue's comment",
    problem: "is a block of a comment: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://CORE/artifact/handbook-md/comment/88888888-8888-4888-8888-888888888888#b-b2",
    ok: false,
    why: "a block of a project document's comment",
    problem: "is a block of a comment: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://CORE-1/message/33333333-3333-4333-8333-333333333333#b-b2",
    ok: false,
    why: "a block of an issue message",
    problem: "is a block of a message: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://CORE-1/ask/22222222-2222-4222-8222-222222222222#b-b2",
    ok: false,
    why: "a part of an issue's ask",
    problem: "is a block of an ask: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://CORE-1/ask/22222222-2222-4222-8222-222222222222#b-b2@v1",
    ok: false,
    why: "a part of a revision of an issue's ask",
    problem: "is a block of an ask: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://CORE/artifact/handbook-md/ask/99999999-9999-4999-8999-999999999999#b-b2",
    ok: false,
    why: "a part of a project document's ask",
    problem: "is a block of an ask: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://CORE/artifact/handbook-md/ask/99999999-9999-4999-8999-999999999999#b-b2@v1",
    ok: false,
    why: "a part of a revision of a project document's ask",
    problem: "is a block of an ask: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://lens/55555555-5555-4555-8555-555555555555#b-f1",
    ok: false,
    why: "a finding of a lens",
    problem: "is a block of a lens: a block[] attribute points only at a block of a document",
  },
  {
    value: "dispatch://lens/55555555-5555-4555-8555-555555555555#b-f1@v1",
    ok: false,
    why: "a pinned finding of a lens, which records no revision",
    problem: "is not a block reference as Dispatch writes one",
  },
  {
    value: "dispatch://CORE-1/artifact/notes-md/ask/a1#b-b2",
    ok: false,
    why: "an issue document's ask, a shape no reference has",
    problem: "is not a block reference as Dispatch writes one",
  },
  {
    value: "dispatch://CORE-1/artifact/notes-md/comment/c1#b-x",
    ok: false,
    why: "an issue document's comment, a shape no reference has",
    problem: "is not a block reference as Dispatch writes one",
  },
  {
    value: "dispatch://CORE-1/comment/%ZZ#b-x",
    ok: false,
    why: "a comment id that does not decode",
    problem: "is not a block reference as Dispatch writes one",
  },
  {
    value:
      "dispatch://CORE-1/spec#b-x dispatch://CORE-1/message/33333333-3333-4333-8333-333333333333#b-b2",
    ok: false,
    why: "a document's block, then an issue message's",
    problem: "is a block of a message: a block[] attribute points only at a block of a document",
  },
  {
    attribute: "parent",
    value: "dispatch://CORE-1/spec#b-x",
    ok: true,
    why: "a parent of one block",
  },
  { attribute: "parent", value: "", ok: true, why: "no parent" },
  {
    attribute: "parent",
    value: "dispatch://CORE-1/spec#b-x dispatch://CORE/artifact/handbook-md#b-y",
    ok: false,
    why: "a parent of two blocks",
    problem: "holds 2 references; a block has one parent, so it holds at most one",
  },
  {
    attribute: "needs",
    value: "dispatch://CORE-1/spec#b-x dispatch://CORE/artifact/handbook-md#b-y",
    ok: true,
    why: "a needs of two blocks, which only the parent's rule would refuse",
  },
];

export const TYPED_BLOCK_ID_SHORTCUT_EXCLUDED = "\t\n\r \"#&'.<=>`}";

export function typedBlockIdAttribute(id: string): string {
  if (id !== "" && ![...TYPED_BLOCK_ID_SHORTCUT_EXCLUDED].some((stop) => id.includes(stop))) {
    return `#${id}`;
  }
  const value = id
    .replaceAll("&", "&amp;")
    .replaceAll('"', "&#x22;")
    .replaceAll("\n", "&#xA;")
    .replaceAll("\r", "&#xD;");
  return `id="${value}"`;
}

export interface DirectiveAttribute {
  readonly name: string;
  readonly text: string;
  readonly quoted: string | undefined;
}

export interface TypedBlockOpening {
  readonly colons: number;
  readonly type: string;
  readonly attributes: readonly DirectiveAttribute[];
  readonly gaps: readonly string[];
}

export function typedFenceBrace(text: string, at: number): number {
  const nameStart = at + runOf(text, at, ":");
  if (nameStart - at < 3) return -1;
  let brace = nameStart;
  while (directiveNameChar(text.charAt(brace))) brace++;
  return brace > nameStart && text.charAt(brace) === "{" ? brace : -1;
}

export function typedBlockOpening(line: string): TypedBlockOpening | undefined {
  const brace = typedFenceBrace(line, 0);
  if (brace === -1 || !line.endsWith("}")) return undefined;
  const read = directiveAttributes(line.slice(brace + 1, -1));
  if (read === undefined) return undefined;
  const colons = runOf(line, 0, ":");
  return { ...read, colons, type: line.slice(colons, brace) };
}

function attributeSpace(char: string): boolean {
  return char === " " || (char >= "\t" && char <= "\r");
}

const BLOCK_ID_ATTRIBUTE = "blockId";

function directiveAttributes(
  value: string
): Pick<TypedBlockOpening, "attributes" | "gaps"> | undefined {
  const attributes: DirectiveAttribute[] = [];
  const gaps: string[] = [];
  const named = new Set<string>();
  let hasId = false;
  let offset = 0;
  for (;;) {
    const gap = offset;
    while (offset < value.length && attributeSpace(value.charAt(offset))) offset++;
    gaps.push(value.slice(gap, offset));
    if (offset === value.length) break;
    const start = offset;
    const sigil = value.charAt(start);
    let name: string;
    let quoted: string | undefined;
    if (sigil === "#") {
      offset = start + 1;
      while (
        offset < value.length &&
        !TYPED_BLOCK_ID_SHORTCUT_EXCLUDED.includes(value.charAt(offset))
      )
        offset++;
      if (offset === start + 1 || hasId) return undefined;
      hasId = true;
      name = "id";
    } else if (sigil === ".") {
      offset = start + 1;
      while (offset < value.length && directiveNameChar(value.charAt(offset))) offset++;
      if (offset === start + 1) return undefined;
      named.add("class");
      name = "class";
    } else {
      while (offset < value.length && directiveNameChar(value.charAt(offset))) offset++;
      name = value.slice(start, offset);
      if (name === "") return undefined;
      if (name === "id") {
        const close = value.startsWith('="', offset) ? value.indexOf('"', offset + 2) : -1;
        if (close === -1 || close === offset + 2 || hasId) return undefined;
        hasId = true;
        quoted = value.slice(offset + 2, close);
        offset = close + 1;
      } else {
        if (name === BLOCK_ID_ATTRIBUTE || named.has(name)) return undefined;
        named.add(name);
        if (offset < value.length && value.charAt(offset) !== " ") {
          const close = value.startsWith('="', offset) ? value.indexOf('"', offset + 2) : -1;
          if (close === -1) return undefined;
          quoted = value.slice(offset + 2, close);
          offset = close + 1;
        }
      }
    }
    if (offset < value.length && !attributeSpace(value.charAt(offset))) return undefined;
    attributes.push({ name, text: value.slice(start, offset), quoted });
  }
  return { attributes, gaps };
}

export function typedBlockOpeners(markdown: string): { type: string; opener: string }[] {
  const lines = markdown.split("\n").map((line) => line.replace(/\r$/, ""));
  const typedOpener = (text: string) => {
    const opening = typedBlockOpening(text);
    return opening && { colons: opening.colons, name: "ask", type: opening.type };
  };
  return readAskBlocks(lines, {
    frontMatter: true,
    wholeText: true,
    bodies: false,
    typedOpener,
  }).map(({ opener, frame }) => ({ type: frame.type, opener }));
}

export function askOpenerLines(markdown: string): string[] {
  return typedBlockOpeners(markdown)
    .filter((block) => block.type === "ask")
    .map((block) => block.opener);
}

const NAMED_ATTRIBUTE_REFERENCES: Readonly<Record<string, string>> = {
  amp: "&",
  apos: "'",
  gt: ">",
  lt: "<",
  quot: '"',
};

function attributeValue(raw: string): string {
  return raw.replace(
    /&(?:#([xX][0-9a-fA-F]+|[0-9]+)|(amp|apos|gt|lt|quot));/g,
    (whole: string, number: string | undefined, name: string | undefined) => {
      if (number === undefined) return NAMED_ATTRIBUTE_REFERENCES[name ?? ""] ?? whole;
      const codePoint =
        number.startsWith("x") || number.startsWith("X")
          ? Number.parseInt(number.slice(1), 16)
          : Number.parseInt(number, 10);
      return codePoint === 0 || codePoint > 0x10ffff || (codePoint >= 0xd800 && codePoint <= 0xdfff)
        ? "\uFFFD"
        : String.fromCodePoint(codePoint);
    }
  );
}

export function askOpenerBlockId(line: string): string | undefined {
  const attributes = line.slice(line.indexOf("{") + 1);
  let id: string;
  let end: number;
  if (attributes.startsWith("#")) {
    end = 1;
    while (
      end < attributes.length &&
      !TYPED_BLOCK_ID_SHORTCUT_EXCLUDED.includes(attributes.charAt(end))
    ) {
      end++;
    }
    id = attributes.slice(1, end);
  } else if (attributes.startsWith('id="')) {
    end = attributes.indexOf('"', 'id="'.length) + 1;
    if (end === 0) return undefined;
    id = attributeValue(attributes.slice('id="'.length, end - 1));
  } else {
    return undefined;
  }
  const after = attributes.charAt(end);
  if (after !== " " && after !== "}") return undefined;
  return typedBlockIdAttribute(id) === attributes.slice(0, end) ? id : undefined;
}

// kept for one release: release-before-text
export function askOpenerAttributes(line: string): TextAsk | undefined {
  const end = line.lastIndexOf("}");
  const start = line.indexOf("ask{");
  if (end <= start) return undefined;
  const attributes = line.slice(start + "ask{".length, end);
  const values = new Map<string, string>();
  for (const [, name = "", raw = ""] of attributes.matchAll(/([\w-]+)="([^"]*)"/g)) {
    values.set(name, attributeValue(raw));
  }
  const id = askOpenerBlockId(line);
  if (id === undefined) return undefined;
  const written = values.get("state");
  const state: TextAsk["state"] | undefined =
    written === "open" || written === "answered" || written === "resolved" ? written : undefined;
  return {
    block_id: id,
    ...optional("state", state),
    ...optional("answered_by", values.get("answered_by")),
    ...optional("answered_at", values.get("answered_at")),
    ...optional("selected", selectionOf(values.get("selected"))),
    ...optional("answer", values.get("answer")),
    ...optional("copied_from", values.get("copied_from")),
    ...optional("copied_from_document", values.get("copied_from_document")),
  };
}

// kept for one release: release-before-text
function optional<K extends string, V>(name: K, value: V | undefined): { [key in K]?: V } {
  return value === undefined ? {} : ({ [name]: value } as { [key in K]?: V });
}

// kept for one release: release-before-text
function selectionOf(value: string | undefined): string[] | undefined {
  if (value === undefined) return undefined;
  try {
    const parsed: unknown = JSON.parse(value);
    return Array.isArray(parsed) && parsed.every((item) => typeof item === "string")
      ? parsed
      : undefined;
  } catch {
    return undefined;
  }
}

export function askOpeners(openers: readonly string[], blockId: string): string[] {
  return openers.filter((line) => askOpenerBlockId(line) === blockId);
}

export const DISPATCH_TYPED_BLOCK_ID_SPELLINGS: readonly { id: string; written: string }[] = [
  { id: "callout-1", written: "#callout-1" },
  { id: "q:1", written: "#q:1" },
  { id: "décision", written: "#décision" },
  { id: "à", written: "#à" },
  { id: "a{b", written: "#a{b" },
  { id: "a\\b", written: "#a\\b" },
  { id: "a\u00a0b", written: "#a\u00a0b" },
  { id: "a\u2028b", written: "#a\u2028b" },
  { id: "a\u3000b", written: "#a\u3000b" },
  { id: "a\uFFFDb", written: "#a\uFFFDb" },
  { id: "a b", written: 'id="a b"' },
  { id: " a ", written: 'id=" a "' },
  { id: "a\tb", written: 'id="a\tb"' },
  { id: "a.b", written: 'id="a.b"' },
  { id: "a#b", written: 'id="a#b"' },
  { id: "a}b", written: 'id="a}b"' },
  { id: "a'b", written: `id="a'b"` },
  { id: "a<b", written: 'id="a<b"' },
  { id: "a=b", written: 'id="a=b"' },
  { id: "a>b", written: 'id="a>b"' },
  { id: "a`b", written: 'id="a`b"' },
  { id: "a<b>=`c`", written: 'id="a<b>=`c`"' },
  { id: 'a"b', written: 'id="a&#x22;b"' },
  { id: 'a\\"b', written: 'id="a\\&#x22;b"' },
  { id: "R&D", written: 'id="R&amp;D"' },
  { id: "&amp;", written: 'id="&amp;amp;"' },
  { id: "x&amp;y", written: 'id="x&amp;amp;y"' },
  { id: "x\ny", written: 'id="x&#xA;y"' },
  { id: "x\ry", written: 'id="x&#xD;y"' },
  { id: "x\r\ny", written: 'id="x&#xD;&#xA;y"' },
  { id: "", written: 'id=""' },
];
