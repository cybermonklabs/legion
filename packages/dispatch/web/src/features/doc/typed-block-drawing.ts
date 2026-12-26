import {
  askOpenerAttributes,
  askOpenerLines,
  askOpeners,
  parseBlockPointerValue,
} from "@legion/contracts/dispatch-block-ref";
import type { DOMOutputSpec, ProseMirrorNode } from "@legion/proof-editor/display";

import type { Ask, AskOption, AskUrgency, BlockTypeSchema, TextAsk } from "../../api/types";
import {
  URGENCY_LABELS,
  type UrgencyMarks,
  urgencyAccent,
  urgencyMarks,
  urgencyTint,
} from "../../components/list/urgency-words";
import { textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import {
  type DispatchReferenceRoute,
  parseNodeReference,
  referenceHref,
  shortForm,
} from "../refs/routes";

const BLOCK_IDENTITY_ATTRIBUTE = "blockId";

export const TYPED_BLOCK_TYPE_ATTRIBUTE = "data-proof-block-type";

const NAMED_BY_IDENTITY: Readonly<Record<string, true>> = { plan_role: true };

function attributeValue(value: unknown): string {
  return Array.isArray(value) ? JSON.stringify(value) : String(value);
}

function pointerWords(
  reference: string,
  route: DispatchReferenceRoute | undefined = parseNodeReference(reference)
): string {
  return route === undefined ? reference : shortForm(route);
}

function pointerLink(reference: string): DOMOutputSpec {
  const route = parseNodeReference(reference);
  const words = pointerWords(reference, route);
  const href = route === undefined ? undefined : referenceHref(route);
  return href === undefined
    ? ["span", {}, words]
    : ["a", { "data-dispatch-href": reference, href }, words];
}

export type HeaderValue = { readonly text: string } | { readonly pointers: readonly string[] };

export interface HeaderAttribute {
  readonly name: string;
  readonly value: HeaderValue;
}

export interface TypedBlockHeader {
  readonly name: string;
  readonly identity: string | undefined;
  readonly kind: HeaderAttribute | undefined;
  readonly title: HeaderAttribute | undefined;
  readonly others: readonly HeaderAttribute[];
}

export function typedBlockHeader(
  typeName: string,
  attrs: Readonly<Record<string, unknown>>,
  type?: Pick<BlockTypeSchema, "attributes"> | undefined
): TypedBlockHeader {
  const shown = Object.entries(attrs).flatMap(([name, value]): HeaderAttribute[] => {
    if (
      name === BLOCK_IDENTITY_ATTRIBUTE ||
      type?.attributes[name]?.server === true ||
      value === null ||
      value === undefined ||
      value === ""
    ) {
      return [];
    }
    if (type?.attributes[name]?.kind !== "block[]") {
      return [{ name, value: { text: attributeValue(value) } }];
    }
    const pointers =
      parseBlockPointerValue(Array.isArray(value) ? value.join(" ") : String(value)) ?? [];
    return pointers.length === 0 ? [] : [{ name, value: { pointers } }];
  });
  const identity = attrs[BLOCK_IDENTITY_ATTRIBUTE];
  return {
    identity:
      NAMED_BY_IDENTITY[typeName] === true && typeof identity === "string" && identity !== ""
        ? identity
        : undefined,
    kind: shown.find((attribute) => attribute.name === "kind"),
    name: typeName.replaceAll("_", " "),
    others: shown.filter((attribute) => attribute.name !== "title" && attribute.name !== "kind"),
    title: shown.find((attribute) => attribute.name === "title"),
  };
}

function valueWords(value: HeaderValue): string {
  return "text" in value
    ? value.text
    : value.pointers.map((reference) => pointerWords(reference)).join(" ");
}

export function typedBlockHeaderWords(header: TypedBlockHeader): string[] {
  return [
    header.name,
    ...(header.identity === undefined ? [] : [header.identity]),
    ...[header.kind, header.title].flatMap((part) =>
      part === undefined ? [] : [valueWords(part.value)]
    ),
    ...header.others.map(({ name, value }) => `${name} ${valueWords(value)}`),
  ];
}

function valueChildren(value: HeaderValue): (DOMOutputSpec | string)[] {
  return "text" in value
    ? [value.text]
    : value.pointers.flatMap((reference, index) =>
        index === 0 ? [pointerLink(reference)] : [" ", pointerLink(reference)]
      );
}

export function renderTypedBlock(
  node: ProseMirrorNode,
  type?: Pick<BlockTypeSchema, "attributes"> | undefined
): DOMOutputSpec {
  const { identity, kind, name, others, title } = typedBlockHeader(
    node.type.name,
    node.attrs,
    type
  );
  const naming: DOMOutputSpec[] =
    identity === undefined ? [] : [["span", { "data-proof-block-title": "" }, identity]];
  const badge: DOMOutputSpec[] =
    kind === undefined
      ? []
      : [
          [
            "span",
            { "data-proof-block-attribute": "kind", "data-proof-block-badge": "" },
            ...valueChildren(kind.value),
          ],
        ];
  const heading: DOMOutputSpec[] =
    title === undefined
      ? []
      : [
          [
            "span",
            { "data-proof-block-attribute": "title", "data-proof-block-title": "" },
            ...valueChildren(title.value),
          ],
        ];
  const rest: DOMOutputSpec[] =
    others.length === 0
      ? []
      : [
          [
            "dl",
            { "data-proof-block-attributes": "" },
            ...others.flatMap((attribute) => [
              ["dt", {}, attribute.name],
              [
                "dd",
                { "data-proof-block-attribute": attribute.name },
                ...valueChildren(attribute.value),
              ],
            ]),
          ],
        ];
  return [
    "section",
    {
      class: `proof-typed-block proof-typed-block-${node.type.name}`,
      [TYPED_BLOCK_TYPE_ATTRIBUTE]: node.type.name,
    },
    [
      "header",
      { contenteditable: "false", "data-proof-block-summary": "" },
      ["span", { "data-proof-block-name": "" }, name],
      ...naming,
      ...badge,
      ...heading,
      ...rest,
    ],
    ["div", { "data-proof-block-content": "" }, 0],
  ];
}

export interface AskBlockFacts {
  readonly answerText: string;
  readonly answeredAt: string | undefined;
  readonly answeredBy: string;
  readonly blockId: string;
  readonly copiedFrom: { readonly ask: string; readonly document: string } | undefined;
  readonly malformedReason: string | undefined;
  readonly multiple: boolean;
  readonly options: AskOption[];
  readonly question: string;
  readonly selected: string[];
  readonly state: string;
  readonly urgency: AskUrgency;
}

export type ServedAsk =
  | { readonly ask: Ask; readonly copiedFrom?: string }
  | { readonly rendered: AnswerFacts };

export function askBlockFacts(node: ProseMirrorNode, served?: ServedAsk): AskBlockFacts {
  const options: AskOption[] = [];
  let blankOption: number | undefined;
  const own = node.children.filter(
    (child) => (child.type.spec.parents as readonly string[] | undefined)?.includes("ask") !== true
  );
  const list = own.at(-1);
  if (list?.type.name === "bullet_list") {
    list.forEach((item, _offset, index) => {
      const text = item.textContent;
      const separator = text.indexOf(": ");
      const label = (separator < 0 ? text : text.slice(0, separator)).trim();
      const description = separator < 0 ? "" : text.slice(separator + 2).trim();
      if (label === "") {
        blankOption ??= index + 1;
        return;
      }
      options.push(description === "" ? { label } : { description, label });
    });
  }
  const invalid =
    typeof node.attrs.invalid === "string" && node.attrs.invalid.trim() !== ""
      ? node.attrs.invalid.trim()
      : undefined;
  const question =
    node.firstChild?.type.name === "bullet_list" ? "" : (node.firstChild?.textContent.trim() ?? "");
  const recorded =
    served === undefined
      ? recordedAnswer(node.attrs)
      : "rendered" in served
        ? served.rendered
        : servedAnswer(served);
  return {
    ...recorded,
    blockId: String(node.attrs.blockId),
    malformedReason:
      invalid ??
      (question === ""
        ? "The question is empty"
        : blankOption === undefined
          ? undefined
          : `Option ${blankOption} has no label`),
    multiple: node.attrs.multiple === true,
    options,
    question,
    urgency: node.attrs.urgency in URGENCY_LABELS ? (node.attrs.urgency as AskUrgency) : "med",
  };
}

type AnswerFacts = Pick<
  AskBlockFacts,
  "answerText" | "answeredAt" | "answeredBy" | "copiedFrom" | "selected" | "state"
>;

function servedAnswer({ ask, copiedFrom }: Extract<ServedAsk, { ask: Ask }>): AnswerFacts {
  const answer = ask.state === "answered" ? ask.answer : null;
  return {
    answerText: answer?.text?.trim() ?? "",
    answeredAt: answer?.at,
    answeredBy: answer?.user ?? "",
    copiedFrom: copiedFrom === undefined ? undefined : { ask: ask.id, document: copiedFrom },
    selected: answer?.selected ?? [],
    state: ask.state,
  };
}

function recordedAnswer(attrs: Readonly<Record<string, unknown>>): AnswerFacts {
  return {
    answerText: typeof attrs.answer === "string" ? attrs.answer.trim() : "",
    answeredAt: typeof attrs.answered_at === "string" ? attrs.answered_at : undefined,
    answeredBy: String(attrs.answered_by ?? ""),
    copiedFrom:
      typeof attrs.copied_from === "string" &&
      attrs.copied_from !== "" &&
      typeof attrs.copied_from_document === "string" &&
      attrs.copied_from_document !== ""
        ? { ask: attrs.copied_from, document: attrs.copied_from_document }
        : undefined,
    selected: Array.isArray(attrs.selected)
      ? attrs.selected.filter((value): value is string => typeof value === "string")
      : [],
    state: typeof attrs.state === "string" ? attrs.state : "open",
  };
}

export function servedAskOf(
  asks: readonly Ask[],
  artifactId: string,
  blockId: string
): ServedAsk | undefined {
  const own = asks.find(
    (candidate) => candidate.block_id === blockId && candidate.block_artifact?.id === artifactId
  );
  return own === undefined ? undefined : { ask: own };
}

// kept for one release: release-before-text
export function renderedAskOf(
  markdown: string | undefined,
  blockId: string
): ServedAsk | undefined {
  const openers = markdown === undefined ? [] : askOpeners(askOpenerLines(markdown), blockId);
  const ask = openers.length === 1 ? askOpenerAttributes(openers[0]) : undefined;
  return ask?.state === undefined ? undefined : { rendered: recordedAnswer(ask) };
}

function liveAskOf(
  text: { readonly markdown: string; readonly asks?: readonly TextAsk[] | null } | undefined,
  blockId: string
): ServedAsk | undefined {
  // kept for one release: release-before-text
  if (text?.asks === undefined || text.asks === null) {
    return renderedAskOf(text?.markdown, blockId);
  }
  const entries = text.asks.filter((entry) => entry.block_id === blockId);
  const entry = entries.length === 1 ? entries[0] : undefined;
  if (entry?.state === undefined) {
    return undefined;
  }
  return {
    rendered: {
      answerText: entry.answer?.trim() ?? "",
      answeredAt: entry.answered_at,
      answeredBy: entry.answered_by ?? "",
      copiedFrom:
        entry.copied_from === undefined || entry.copied_from_document === undefined
          ? undefined
          : { ask: entry.copied_from, document: entry.copied_from_document },
      selected: entry.selected ?? [],
      state: entry.state,
    },
  };
}

export function servedAskOfBlock(
  asks: readonly Ask[],
  text: { readonly markdown: string; readonly asks?: readonly TextAsk[] | null } | undefined,
  artifactId: string,
  blockId: string
): ServedAsk | undefined {
  const own = servedAskOf(asks, artifactId, blockId);
  if (own !== undefined) return own;
  const live = liveAskOf(text, blockId);
  const copied = live !== undefined && "rendered" in live ? live.rendered.copiedFrom : undefined;
  if (copied === undefined) return live;
  const source = asks.find((ask) => ask.id === copied.ask);
  return source === undefined ? live : { ask: source, copiedFrom: copied.document };
}

export function sameServedAsk(
  previous: ServedAsk | undefined,
  next: ServedAsk | undefined
): boolean {
  if (previous === next) return true;
  if (previous === undefined || next === undefined) return false;
  if ("ask" in previous || "ask" in next) {
    return (
      "ask" in previous &&
      "ask" in next &&
      previous.ask === next.ask &&
      previous.copiedFrom === next.copiedFrom
    );
  }
  const before = previous.rendered;
  const after = next.rendered;
  return (
    before.answerText === after.answerText &&
    before.answeredAt === after.answeredAt &&
    before.answeredBy === after.answeredBy &&
    before.state === after.state &&
    before.copiedFrom?.ask === after.copiedFrom?.ask &&
    before.copiedFrom?.document === after.copiedFrom?.document &&
    before.selected.length === after.selected.length &&
    before.selected.every((choice, index) => choice === after.selected[index])
  );
}

export function recordsAnswerState(attrs: Readonly<Record<string, unknown>>): boolean {
  return (
    typeof attrs.state === "string" &&
    (attrs.state !== "answered" ||
      Array.isArray(attrs.selected) ||
      typeof attrs.answer === "string")
  );
}

export interface AskBlockHost {
  readonly key: number;
  readonly node: ProseMirrorNode;
  readonly header: HTMLElement;
  readonly footer: HTMLElement;
}

type AskBlockStamps = UrgencyMarks & {
  readonly "data-dispatch-ask-urgency": AskUrgency;
  readonly "data-dispatch-ask-state": string;
  readonly "data-dispatch-ask-malformed": "true" | undefined;
};

interface AskBlockShell {
  readonly frameClass: string;
  readonly contentClass: string;
  readonly stamps: AskBlockStamps;
  readonly foldsOptions: boolean;
}

function askBlockShell(facts: AskBlockFacts): AskBlockShell {
  const malformed = facts.malformedReason !== undefined;
  return {
    contentClass: malformed ? textMutedOnSurfaceMuted : textPrimaryOnSurface,
    foldsOptions: !malformed,
    frameClass: `proof-typed-block proof-typed-block-ask my-5 rounded-xl border border-l-4 px-4 pt-3 pb-4 shadow-sm ${borderDefault} ${urgencyAccent(facts.urgency, "main")} ${urgencyTint(facts.urgency)}`,
    stamps: {
      "data-dispatch-ask-urgency": facts.urgency,
      "data-dispatch-ask-state": facts.state,
      "data-dispatch-ask-malformed": malformed ? "true" : undefined,
      ...urgencyMarks("accent"),
    },
  };
}

export function renderAskBlockShell(node: ProseMirrorNode): DOMOutputSpec {
  const shell = askBlockShell(askBlockFacts(node));
  return [
    "section",
    { class: shell.frameClass, [TYPED_BLOCK_TYPE_ATTRIBUTE]: "ask", ...shell.stamps },
    ["div", { class: "not-prose", contenteditable: "false", "data-dispatch-ask-header": "" }],
    ["div", { class: shell.contentClass, "data-proof-block-content": "" }, 0],
    ["div", { class: "not-prose", contenteditable: "false", "data-dispatch-ask-footer": "" }],
  ];
}

export interface AskShellSlots {
  readonly header: HTMLElement;
  readonly content: HTMLElement;
  readonly footer: HTMLElement;
}

export function askShellSlots(frame: HTMLElement): AskShellSlots | undefined {
  const header = frame.querySelector<HTMLElement>(":scope > [data-dispatch-ask-header]");
  const content = frame.querySelector<HTMLElement>(":scope > [data-proof-block-content]");
  const footer = frame.querySelector<HTMLElement>(":scope > [data-dispatch-ask-footer]");
  if (header === null || content === null || footer === null) {
    return undefined;
  }
  return { content, footer, header };
}

export function applyAskBlockShell(
  frame: HTMLElement,
  content: HTMLElement,
  node: ProseMirrorNode
): void {
  const shell = askBlockShell(askBlockFacts(node));
  frame.className = shell.frameClass;
  for (const [name, value] of Object.entries(shell.stamps)) {
    if (value === undefined) {
      frame.removeAttribute(name);
    } else {
      frame.setAttribute(name, value);
    }
  }
  if (shell.foldsOptions) {
    frame.setAttribute("data-dispatch-ask-options", "rows");
  } else {
    frame.removeAttribute("data-dispatch-ask-options");
  }
  content.className = shell.contentClass;
}
