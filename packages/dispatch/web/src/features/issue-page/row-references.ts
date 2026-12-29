import { dispatchOrigins } from "../../api/origins";
import { statusGlyphElement } from "../../components/list/status-glyph";
import type { AgentText } from "../refs/AgentName";
import type { TextExtent } from "../refs/code-ranges";
import type { CopiedReference } from "../refs/copy-references";
import { issueReferenceName } from "../refs/issue-reference-name";
import { isPartyRoute } from "../refs/party-references";
import { citedPostName, citesPost } from "../refs/post-citation";
import { editedName } from "../refs/post-marks";
import type { KnownReferences } from "../refs/reference-names";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  parseNodeReference,
  referenceHref,
} from "../refs/routes";
import { readTextReferences, type TextReading } from "../refs/text-references";
import { chipName } from "./first-line";
import { documentWord, kindWord } from "./node-row-chip";

export interface RowReference {
  readonly end: number;
  readonly path?: string;
  readonly reference: string;
  readonly route: DispatchReferenceRoute;
  readonly start: number;
  readonly written: string;
}

const READINGS_KEPT = 24_576;

const KEY_LISTS_KEPT = 4;

interface Reading {
  linked?: readonly RowReference[];
  readonly reading: TextReading;
}

const readings = new Map<string, Map<number, Reading>>();
let readOrigins: readonly string[] | undefined;

let listIds = new WeakMap<readonly string[], number>();
const keySetIds = new Map<string, number>();
let lastKeySetId = 0;

const KEY_SETS_KEPT = 64;

export function resetRowReferenceReadings(): void {
  readings.clear();
  readOrigins = undefined;
  listIds = new WeakMap();
  keySetIds.clear();
}

function keyListId(issues: readonly string[] | undefined): number {
  if (issues === undefined) return 0;
  const known = listIds.get(issues);
  if (known !== undefined) return known;
  const joined = issues.join(" ");
  let id = keySetIds.get(joined);
  if (id === undefined) {
    if (keySetIds.size >= KEY_SETS_KEPT) keySetIds.clear();
    lastKeySetId += 1;
    id = lastKeySetId;
    keySetIds.set(joined, id);
  }
  listIds.set(issues, id);
  return id;
}

function readingOf(
  text: string,
  issues: readonly string[] | undefined,
  { wholeText = false }: TextExtent = {}
): Reading {
  const origins = dispatchOrigins();
  if (origins !== readOrigins) {
    readings.clear();
    readOrigins = origins;
  }
  const key = keyListId(issues) * 2 + (wholeText ? 1 : 0);
  let byKeys = readings.get(text);
  if (byKeys === undefined) {
    byKeys = new Map();
    if (readings.size >= READINGS_KEPT) {
      const oldest = readings.keys().next();
      if (oldest.done !== true) readings.delete(oldest.value);
    }
  } else {
    readings.delete(text);
  }
  readings.set(text, byKeys);
  const held = byKeys.get(key);
  if (held !== undefined) {
    byKeys.delete(key);
    byKeys.set(key, held);
    return held;
  }
  const read: Reading = {
    reading: readTextReferences(text, issues === undefined ? { origins } : { issues, origins }, {
      wholeText,
    }),
  };
  if (byKeys.size >= KEY_LISTS_KEPT) {
    const oldest = byKeys.keys().next();
    if (oldest.done !== true) byKeys.delete(oldest.value);
  }
  byKeys.set(key, read);
  return read;
}

export function citedReferences(text: string, extent: TextExtent = {}): string[] {
  if (text === "") return [];
  const { needs, references } = readingOf(text, undefined, extent).reading;
  const cited = new Set<string>();
  for (const found of references) {
    if (found.form !== "address" || found.reference === undefined) continue;
    if (found.route !== undefined && isPartyRoute(found.route)) continue;
    cited.add(found.reference);
  }
  for (const key of needs.keys) cited.add(`dispatch://${key}`);
  return [...cited];
}

export function addAskedReference(asked: Set<string>, reference: string): void {
  const route = parseNodeReference(reference);
  // The server refuses a whole lookup for one address it holds no node for, such as a default task.
  if (route === undefined) return;
  asked.add(reference);
  if (route.kind === "spec" && route.block === undefined) {
    asked.add(buildDispatchReference({ key: route.key, kind: "issue" }));
  }
}

const ISSUE_REFERENCE = /^dispatch:\/\/([A-Z][A-Z0-9]*-[1-9][0-9]*)$/u;

export function knownIssueKeys(names: ReadonlyMap<string, string>): string[] {
  const keys: string[] = [];
  for (const reference of names.keys()) {
    const key = ISSUE_REFERENCE.exec(reference)?.[1];
    if (key !== undefined) keys.push(key);
  }
  return keys;
}

const NO_AMBIGUOUS: ReadonlySet<string> = new Set();

const NO_EDITED: ReadonlySet<string> = new Set();

const NO_UNREAD: ReadonlySet<string> = new Set();

export interface RowReferenceNaming {
  readonly ambiguous?: ReadonlySet<string>;
  readonly edited?: ReadonlySet<string>;
  readonly issues: readonly string[];
  readonly names: ReadonlyMap<string, string>;
  readonly statuses: ReadonlyMap<string, string>;
  readonly unread?: ReadonlySet<string>;
}

export function rowReferences(
  text: string,
  issues: readonly string[],
  ambiguous: ReadonlySet<string> = NO_AMBIGUOUS
): RowReference[] {
  if (text === "") return [];
  const read = readingOf(text, issues);
  read.linked ??= read.reading.references.flatMap((one) => {
    if (one.form === "question" || one.reference === undefined || one.route === undefined) {
      return [];
    }
    const path = referenceHref(one.route);
    return path === undefined && one.route.kind !== "person"
      ? []
      : [
          {
            end: one.end,
            ...(path === undefined ? {} : { path }),
            reference: one.reference,
            route: one.route,
            start: one.start,
            written: text.slice(one.start, one.end),
          },
        ];
  });
  return read.linked.filter((one) => !ambiguous.has(one.reference));
}

type RowReferenceWords =
  | { readonly key: undefined; readonly words: string }
  | { readonly key: string; readonly status: string; readonly title: string };

export function rowReferenceNames(
  found: readonly Pick<RowReference, "reference" | "route">[],
  { cited, deleted, lines }: Pick<KnownReferences, "cited" | "deleted" | "lines">,
  named: (reference: string) => string | undefined,
  issue: string | undefined,
  label: AgentText["author"]
): ReadonlyMap<string, string> {
  const names = new Map<string, string>();
  const text = { author: label, label };
  for (const one of found) {
    const deletion = deleted.get(one.reference);
    const post = cited.get(one.reference);
    const name = citesPost(one.route)
      ? post === undefined && deletion === undefined
        ? named(one.reference)
        : citedPostName(one.route, post, text, { deleted: deletion })
      : (lines.get(one.reference) ??
        (documentWord(one.route, issue) === undefined ? named(one.reference) : undefined));
    if (name !== undefined) names.set(one.reference, name);
  }
  return names;
}

export function rowReferenceWords(
  one: Pick<RowReference, "reference" | "route" | "written">,
  {
    edited = NO_EDITED,
    names,
    statuses,
    unread = NO_UNREAD,
  }: Pick<RowReferenceNaming, "edited" | "names" | "statuses" | "unread">,
  issue: string | undefined
): RowReferenceWords {
  const key = issueOfRoute(one.route);
  if (key === undefined) {
    return { key: undefined, words: otherWords(one, { edited, names, unread }, issue) };
  }
  const title = nameOf(names, one.reference);
  const status = statuses.get(one.reference);
  return title === "" || status === undefined
    ? { key: undefined, words: unread.has(one.reference) ? key : one.written }
    : { key, status, title };
}

function otherWords(
  one: Pick<RowReference, "reference" | "route" | "written">,
  { edited, names, unread }: Required<Pick<RowReferenceNaming, "edited" | "names" | "unread">>,
  issue: string | undefined
): string {
  const name = nameOf(names, one.reference);
  const word = documentWord(one.route, issue);
  if (word !== undefined) return name === "" ? word : name;
  if (name === "") return unread.has(one.reference) ? kindWord(one.route, issue) : one.written;
  if (isPartyRoute(one.route)) return name;
  const cut = citesPost(one.route) ? name : chipName(one.route, name);
  return editedName(cut, edited.has(one.reference));
}

function nameOf(names: ReadonlyMap<string, string>, reference: string): string {
  return (names.get(reference) ?? "").replace(/\s+/gu, " ").trim();
}

export function plainReferenceWords(
  one: Pick<RowReference, "reference" | "route" | "written">,
  {
    edited = NO_EDITED,
    names,
    unread = NO_UNREAD,
  }: Pick<RowReferenceNaming, "edited" | "names" | "unread">,
  issue: string | undefined
): string {
  const key = issueOfRoute(one.route);
  if (key === undefined) return otherWords(one, { edited, names, unread }, issue);
  return nameOf(names, one.reference) === "" && !unread.has(one.reference) ? one.written : key;
}

const ROW_REFERENCE = "data-row-reference";

const ROW_WRITTEN = "data-row-written";

export const ROW_LINK = "underline decoration-page-bullet underline-offset-[3px]";

function nameReference(
  element: HTMLElement,
  one: Pick<RowReference, "reference" | "route" | "written">,
  naming: Pick<RowReferenceNaming, "edited" | "names" | "statuses" | "unread">,
  issue: string | undefined
): void {
  const drawn = rowReferenceWords(one, naming, issue);
  const marked = element.querySelector("svg[data-status-glyph]") !== null;
  if (drawn.key === undefined) {
    if (marked || element.textContent !== drawn.words) element.textContent = drawn.words;
    element.removeAttribute("aria-label");
    return;
  }
  const label = issueReferenceName(drawn.key, drawn.status, drawn.title);
  if (marked && element.getAttribute("aria-label") === label) return;
  const line = document.createElement("span");
  line.className = "whitespace-nowrap";
  line.append(statusGlyphElement(document, drawn.status), " ", drawn.key);
  element.replaceChildren(line);
  element.setAttribute("aria-label", label);
}

export function linkRowReferences(
  root: HTMLElement,
  naming: RowReferenceNaming,
  issue: string | undefined
): void {
  const { ambiguous = NO_AMBIGUOUS, issues } = naming;
  for (const element of root.querySelectorAll<HTMLElement>(`[${ROW_REFERENCE}]`)) {
    const reference = element.getAttribute(ROW_REFERENCE) ?? "";
    const written = element.getAttribute(ROW_WRITTEN) ?? reference;
    if (ambiguous.has(reference)) {
      element.replaceWith(written);
      continue;
    }
    const route = parseNodeReference(reference);
    if (route !== undefined) {
      nameReference(element, { reference, route, written }, naming, issue);
    }
  }
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const texts: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (
      node instanceof Text &&
      node.parentElement?.closest(`a, code, pre, [${ROW_REFERENCE}]`) == null
    ) {
      texts.push(node);
    }
  }
  for (const text of texts) {
    const value = text.data;
    const found = rowReferences(value, issues, ambiguous);
    if (found.length === 0) continue;
    const pieces: (HTMLElement | string)[] = [];
    let at = 0;
    for (const one of found) {
      pieces.push(value.slice(at, one.start));
      const element = document.createElement(one.path === undefined ? "span" : "a");
      if (one.path !== undefined) {
        element.setAttribute("href", one.path);
        element.tabIndex = -1;
      }
      element.setAttribute(ROW_REFERENCE, one.reference);
      element.setAttribute(ROW_WRITTEN, one.written);
      nameReference(element, one, naming, issue);
      pieces.push(element);
      at = one.end;
    }
    pieces.push(value.slice(at));
    text.replaceWith(...pieces);
  }
}

export function drawnRowReferences(root: HTMLElement): CopiedReference[] {
  return Array.from(
    root.querySelectorAll(`[${ROW_REFERENCE}]`),
    (element): CopiedReference => ({
      address: element.getAttribute(ROW_REFERENCE) ?? "",
      element,
      reads: "name",
    })
  );
}
