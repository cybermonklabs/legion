import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { referenceSpans } from "@legion/contracts/reference-spans";
import { stepCharacters } from "@legion/contracts/text-cut";

import { dispatchOrigins } from "../../api/origins";
import type { Actor, GraphEdge } from "../../api/types";
import { routeItem } from "./block-reference";
import { codeRanges, isInCode, leadingMarkLength, type TextExtent } from "./code-ranges";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  referenceRouteFromHref,
} from "./routes";
import { storeAddressReference } from "./store-address";
import { type ReferenceTargetKind, referenceTargetKind, routeInBound } from "./target-id";

export type TextReferenceForm = "address" | "key" | "question";

export interface TextReference {
  readonly start: number;
  readonly end: number;
  readonly text: string;
  readonly form: TextReferenceForm;
  readonly reference: string | undefined;
  readonly route: DispatchReferenceRoute | undefined;
  readonly named?: number;
  readonly inCode: boolean;
  readonly unresolved: boolean;
}

export interface TextReferenceNeeds {
  readonly keys: readonly string[];
  readonly questions: boolean;
  readonly prefixes: readonly string[];
}

interface TextSourceIdentity {
  readonly id: string;
  readonly issue: string | undefined;
  readonly document: string | null | undefined;
}

export type TextSource = TextSourceIdentity &
  (
    | { readonly kind: "message"; readonly authorKind: Actor["kind"] | undefined }
    | {
        readonly kind: "artifact" | "ask" | "comment";
        readonly authorKind?: Actor["kind"] | undefined;
      }
  );

export function isSessionPost(source: TextSource | undefined): boolean {
  return (
    (source?.kind === "message" || source?.kind === "comment") && source.authorKind === "session"
  );
}

export function textSourceKind(kind: string): TextSource["kind"] | undefined {
  switch (kind) {
    case "artifact":
    case "ask":
    case "comment":
    case "message":
      return kind;
    default:
      return undefined;
  }
}

export function textSourceOf(
  kind: Exclude<TextSource["kind"], "message"> | undefined,
  id: string | null | undefined,
  issue: string | null | undefined,
  document: string | null | undefined
): TextSource | undefined;
export function textSourceOf(
  kind: TextSource["kind"] | undefined,
  id: string | null | undefined,
  issue: string | null | undefined,
  document: string | null | undefined,
  authorKind: Actor["kind"] | undefined
): TextSource | undefined;
export function textSourceOf(
  kind: TextSource["kind"] | undefined,
  id: string | null | undefined,
  issue: string | null | undefined,
  document: string | null | undefined,
  authorKind?: Actor["kind"]
): TextSource | undefined {
  if (kind === undefined || id === null || id === undefined || id === "") {
    return undefined;
  }
  const identity = { document, id, issue: issue ?? undefined };
  if (kind === "message") {
    return { ...identity, kind, authorKind };
  }
  return { ...identity, kind, ...(authorKind === undefined ? {} : { authorKind }) };
}

export function documentSourceOf(
  id: string | null | undefined,
  issue: string | null | undefined
): TextSource | undefined {
  return textSourceOf("artifact", id, issue, id);
}

export function excerptSource(node: GraphEdge["node"]): TextSource | undefined {
  const holder = node.kind === "block" ? node.parent : node;
  if (holder === null) return undefined;
  const kind = textSourceKind(holder.kind);
  return textSourceOf(
    kind,
    holder.id,
    node.issue_key,
    kind === "artifact" ? holder.id : holder.question_document,
    (kind === "message" || kind === "comment") && node.made_by?.length === 1
      ? node.made_by[0]?.kind
      : undefined
  );
}

export function askTextSource(ask: {
  readonly block_artifact?: { readonly id: string } | null;
  readonly id: string;
  readonly issue_key: string | null;
  readonly question_document?: string | null;
}): TextSource | undefined {
  const block = ask.block_artifact?.id;
  const document =
    ask.question_document !== undefined
      ? ask.question_document
      : block === undefined || block === ""
        ? undefined
        : block;
  return textSourceOf("ask", ask.id, ask.issue_key, document);
}

export interface TextReferenceFacts {
  readonly origins?: readonly string[];
  readonly issues?: readonly string[];
  readonly questions?: Readonly<Record<string, string>>;
  readonly items?: Readonly<Record<string, string>>;
}

export interface TextReading {
  readonly references: readonly TextReference[];
  readonly needs: TextReferenceNeeds;
}

export function uniquePrefixMatch(ids: Iterable<string>, prefix: string): string | undefined {
  const lower = prefix.toLowerCase();
  let found: string | undefined;
  for (const id of ids) {
    if (id === found || !id.toLowerCase().startsWith(lower)) {
      continue;
    }
    if (found !== undefined) {
      return undefined;
    }
    found = id;
  }
  return found;
}

const blockIdCharacter = /[A-Za-z0-9_-]/;

const referenceSpace = /[\t\n\f\r\p{Z}]/u;

const mentionOpeners = "([\"'*_>`~|";

function characterBefore(text: string, at: number): string {
  return text.slice(stepCharacters(text, at, -1), at);
}

function characterAt(text: string, at: number): string {
  const code = text.codePointAt(at);
  return code === undefined ? "" : String.fromCodePoint(code);
}

function isLetterOrDigit(character: string): boolean {
  return character !== "" && /[\p{L}\p{N}]/u.test(character);
}

function endsWithWhitespaceReference(prefix: string): boolean {
  const window = prefix.slice(Math.max(0, prefix.length - 11), prefix.length - 1);
  const amp = window.lastIndexOf("&#");
  if (amp < 0) {
    return false;
  }
  let digits = window.slice(amp + 2);
  let base = 10;
  let limit = 7;
  if (digits.startsWith("x") || digits.startsWith("X")) {
    digits = digits.slice(1);
    base = 16;
    limit = 6;
  }
  if (digits === "" || digits.length > limit || !/^[0-9a-fA-F]+$/.test(digits)) {
    return false;
  }
  if (base === 10 && !/^[0-9]+$/.test(digits)) {
    return false;
  }
  const value = Number.parseInt(digits, base);
  return value <= 0x10ffff && referenceSpace.test(String.fromCodePoint(value));
}

function isMentionStart(text: string, at: number, start: number): boolean {
  if (at === 0 || at === start) {
    return true;
  }
  const before = characterBefore(text, at);
  if (mentionOpeners.includes(before)) {
    return true;
  }
  if (before === ";") {
    return endsWithWhitespaceReference(text.slice(0, at));
  }
  return referenceSpace.test(before);
}

function keyEnds(text: string, end: number): boolean {
  if (end === text.length) {
    return true;
  }
  const next = characterAt(text, end);
  if ("-/#@".includes(next)) {
    return false;
  }
  if (".,:;_*~".includes(next)) {
    const after = end + next.length;
    return after === text.length || !isLetterOrDigit(characterAt(text, after));
  }
  return !isLetterOrDigit(next);
}

function keyAt(text: string, start: number): number | undefined {
  let end = start + 1;
  while (end < text.length && /[A-Z0-9]/.test(text.charAt(end))) {
    end += 1;
  }
  const letters = end - start;
  if (
    letters < 2 ||
    letters > 10 ||
    end + 1 >= text.length ||
    text.charAt(end) !== "-" ||
    !/[1-9]/.test(text.charAt(end + 1))
  ) {
    return undefined;
  }
  end += 2;
  while (end < text.length && /[0-9]/.test(text.charAt(end))) {
    end += 1;
  }
  return keyEnds(text, end) ? end : undefined;
}

interface BareCandidate {
  readonly start: number;
  readonly end: number;
  readonly key?: string;
  readonly id?: string;
}

function bareCandidates(
  text: string,
  start: number,
  from: number,
  to: number,
  found: BareCandidate[]
): void {
  for (let at = from; at < to; at += 1) {
    const character = text.charAt(at);
    const isKeyStart = character >= "A" && character <= "Z";
    if ((character !== "#" && !isKeyStart) || !isMentionStart(text, at, start)) {
      continue;
    }
    if (character === "#") {
      let end = at + 1;
      while (end < text.length && blockIdCharacter.test(text.charAt(end))) {
        end += 1;
      }
      if (end > at + 1) {
        found.push({ end, id: text.slice(at + 1, end), start: at });
      }
      at = end - 1;
      continue;
    }
    const end = keyAt(text, at);
    if (end === undefined) {
      continue;
    }
    found.push({ end, key: text.slice(at, end), start: at });
    at = end - 1;
  }
}

function trimmedMention(written: string): string | undefined {
  let end = written.length;
  for (; end > 0; end -= 1) {
    const char = written.charAt(end - 1);
    if (char !== "_" && char !== "-") {
      break;
    }
  }
  return end === written.length || end === 0 ? undefined : written.slice(0, end);
}

function questionReference(
  questions: Readonly<Record<string, string>> | undefined,
  id: string
): string | undefined {
  if (questions === undefined) {
    return undefined;
  }
  const shortened = trimmedMention(id);
  if (Object.hasOwn(questions, id)) {
    return questions[id];
  }
  if (shortened !== undefined && Object.hasOwn(questions, shortened)) {
    return questions[shortened];
  }
  return (
    questionPrefix(questions, id) ??
    (shortened === undefined ? undefined : questionPrefix(questions, shortened))
  );
}

function questionPrefix(
  questions: Readonly<Record<string, string>>,
  value: string
): string | undefined {
  if (!isIdPrefix(value)) {
    return undefined;
  }
  const id = uniquePrefixMatch(Object.keys(questions), value);
  return id === undefined ? undefined : questions[id];
}

function prefixIds(route: DispatchReferenceRoute): {
  block?: string;
  item?: { id: string; kind: ReferenceTargetKind };
} {
  const found: { block?: string; item?: { id: string; kind: ReferenceTargetKind } } = {};
  if ("block" in route && route.block !== undefined && isIdPrefix(route.block.id)) {
    found.block = route.block.id;
  }
  const item = routeItem(route);
  if (item !== undefined && isIdPrefix(item.id)) {
    found.item = { id: item.id, kind: item.kind };
  }
  return found;
}

function itemKinds(
  items: Readonly<Record<string, string>>,
  origins: readonly string[]
): readonly { id: string; kind: ReferenceTargetKind }[] {
  const kinds: { id: string; kind: ReferenceTargetKind }[] = [];
  for (const [id, reference] of Object.entries(items)) {
    const route = referenceRouteFromHref(reference, origins);
    if (route !== undefined) {
      kinds.push({ id, kind: referenceTargetKind(route) });
    }
  }
  return kinds;
}

// Every stored message is a comment with the same id, so the read of a short message address
// answers that comment.
function wholeId(
  items: readonly { id: string; kind: ReferenceTargetKind }[],
  prefix: string,
  kind: ReferenceTargetKind
): string | undefined {
  const named = (item: { kind: ReferenceTargetKind }) =>
    item.kind === kind || (kind === "message" && item.kind === "comment");
  return uniquePrefixMatch(
    items.filter(named).map((item) => item.id),
    prefix
  );
}

function withBlockId(route: DispatchReferenceRoute, id: string): DispatchReferenceRoute {
  if (!("block" in route) || route.block === undefined) {
    return route;
  }
  const pin = route.block.pin;
  return { ...route, block: pin === undefined ? { id } : { id, pin } } as DispatchReferenceRoute;
}

function withItemId(route: DispatchReferenceRoute, id: string): DispatchReferenceRoute {
  if (route.kind === "document") {
    return route.item === undefined ? route : { ...route, item: { ...route.item, id } };
  }
  return { ...route, id } as DispatchReferenceRoute;
}

export function prefixReference(route: DispatchReferenceRoute): string | undefined {
  const { block, item } = prefixIds(route);
  return block === undefined && item === undefined ? undefined : buildDispatchReference(route);
}

function resolvePrefixIds(
  route: DispatchReferenceRoute,
  items: readonly { id: string; kind: ReferenceTargetKind }[]
): { route: DispatchReferenceRoute; unresolved: boolean } {
  const { block, item } = prefixIds(route);
  let resolved = route;
  let unresolved = false;
  if (block !== undefined) {
    const whole = wholeId(items, block, "block");
    if (whole === undefined) {
      unresolved = true;
    } else {
      resolved = withBlockId(resolved, whole);
    }
  }
  if (item !== undefined) {
    const whole = wholeId(items, item.id, item.kind);
    if (whole === undefined) {
      unresolved = true;
    } else {
      resolved = withItemId(resolved, whole);
    }
  }
  return routeInBound(resolved) ? { route: resolved, unresolved } : { route, unresolved: true };
}

export function routeWithWholeIds(
  route: DispatchReferenceRoute,
  items: Readonly<Record<string, string>>,
  origins: readonly string[] = dispatchOrigins()
): DispatchReferenceRoute | undefined {
  const resolved = resolvePrefixIds(route, itemKinds(items, origins));
  return resolved.unresolved ? undefined : resolved.route;
}

interface AddressReading {
  readonly reference: string;
  readonly route: DispatchReferenceRoute | undefined;
  readonly unresolved: boolean;
  readonly written: string | undefined;
}

function readAddress(
  value: string,
  origins: readonly string[],
  items: () => readonly { id: string; kind: ReferenceTargetKind }[]
): AddressReading | undefined {
  const route = referenceRouteFromHref(value, origins);
  if (route === undefined) {
    const stored = storeAddressReference(value);
    return stored === undefined
      ? undefined
      : { reference: stored, route: undefined, unresolved: false, written: undefined };
  }
  const written = prefixReference(route);
  const resolved =
    written === undefined ? { route, unresolved: false } : resolvePrefixIds(route, items());
  return {
    reference: buildDispatchReference(resolved.route),
    route: resolved.route,
    unresolved: resolved.unresolved,
    written,
  };
}

export function readTextReferences(
  text: string,
  facts: TextReferenceFacts = {},
  { wholeText = false }: TextExtent = {}
): TextReading {
  const origins = facts.origins ?? dispatchOrigins();
  const issues = facts.issues === undefined ? undefined : new Set(facts.issues);
  const references: TextReference[] = [];
  const keys: string[] = [];
  const seenKeys = new Set<string>();
  const prefixes: string[] = [];
  const seenPrefixes = new Set<string>();
  const bare: BareCandidate[] = [];
  let questions = false;
  let kinds: readonly { id: string; kind: ReferenceTargetKind }[] | undefined;
  const items = () => (kinds ??= itemKinds(facts.items ?? {}, origins));
  const code = codeRanges(text, { wholeText });
  const start = wholeText ? leadingMarkLength(text) : 0;

  const spans = referenceSpans(text);
  let from = 0;
  for (const span of spans) {
    bareCandidates(text, start, from, span.start, bare);
    from = span.end;
    const address = readAddress(span.value, origins, items);
    if (address === undefined) {
      continue;
    }
    if (address.written !== undefined && !seenPrefixes.has(address.written)) {
      seenPrefixes.add(address.written);
      prefixes.push(address.written);
    }
    const shortened = trimmedMention(span.value);
    const named =
      shortened !== undefined &&
      readAddress(shortened, origins, items)?.reference === address.reference
        ? shortened.length
        : undefined;
    references.push({
      end: span.start + span.value.length,
      form: "address",
      inCode: isInCode(code, span.start),
      named,
      reference: address.reference,
      route: address.route,
      start: span.start,
      text: span.value,
      unresolved: address.unresolved,
    });
  }
  bareCandidates(text, start, from, text.length, bare);

  for (const candidate of bare) {
    const written = text.slice(candidate.start, candidate.end);
    if (candidate.key !== undefined) {
      const key = candidate.key;
      if (!seenKeys.has(key)) {
        seenKeys.add(key);
        keys.push(key);
      }
      const exists = issues?.has(key) === true;
      references.push({
        end: candidate.end,
        form: "key",
        inCode: isInCode(code, candidate.start),
        reference: exists ? `dispatch://${key}` : undefined,
        route: exists ? { key, kind: "issue" } : undefined,
        start: candidate.start,
        text: written,
        unresolved: !exists,
      });
      continue;
    }
    questions = true;
    const id = candidate.id ?? "";
    const reference = questionReference(facts.questions, id);
    const shortened = trimmedMention(id);
    const named =
      reference !== undefined &&
      shortened !== undefined &&
      questionReference(facts.questions, shortened) === reference
        ? shortened.length + 1
        : undefined;
    references.push({
      end: candidate.end,
      form: "question",
      inCode: isInCode(code, candidate.start),
      named,
      reference,
      route: reference === undefined ? undefined : referenceRouteFromHref(reference, origins),
      start: candidate.start,
      text: written,
      unresolved: reference === undefined,
    });
  }
  references.sort((one, other) => one.start - other.start);
  return { needs: { keys, prefixes, questions }, references };
}

export function readTextCandidates(
  candidates: readonly string[],
  facts: TextReferenceFacts = {}
): TextReading {
  const references: TextReference[] = [];
  const keys: string[] = [];
  const seenKeys = new Set<string>();
  const prefixes: string[] = [];
  const seenPrefixes = new Set<string>();
  let questions = false;
  for (const candidate of candidates) {
    const reading = readTextReferences(candidate, facts);
    references.push(...reading.references);
    for (const key of reading.needs.keys) {
      if (!seenKeys.has(key)) {
        seenKeys.add(key);
        keys.push(key);
      }
    }
    for (const prefix of reading.needs.prefixes) {
      if (!seenPrefixes.has(prefix)) {
        seenPrefixes.add(prefix);
        prefixes.push(prefix);
      }
    }
    questions ||= reading.needs.questions;
  }
  return { needs: { keys, prefixes, questions }, references };
}
