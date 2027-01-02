import type { AskOption } from "@legion/contracts";
import {
  directiveAttributeValue,
  parseCanonicalBlockReference,
  readAskBlocks,
  typedBlockOpening,
} from "@legion/contracts/dispatch-block-ref";
import { boundBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown } from "mdast-util-from-markdown";

import { bodyMarkdown } from "../../lib/body-markdown";
import { kindsUnder, type Line, type LineKind } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

boundBlockNesting();

export interface PastedRow {
  readonly kind: LineKind;
  readonly text: string;
  readonly negative?: string;
  readonly options?: readonly AskOption[];
  readonly multiple?: boolean;
  readonly children: readonly PastedRow[];
}

export interface PastedAsk {
  readonly id: string;
  readonly answeredAt?: string;
  readonly answeredBy?: string;
}

type AnswerOf = (ask: PastedAsk) => string | undefined;

interface Row extends PastedRow {
  readonly id?: string;
  readonly serves?: string;
  readonly source?: string;
  readonly children: Row[];
}

type Markdown = ReturnType<typeof fromMarkdown>["children"][number];
type List = Extract<Markdown, { type: "list" }>;
type Item = List["children"][number];

type Block =
  | { readonly is: "heading"; readonly depth: number; readonly row: Row }
  | { readonly is: "text"; readonly row: Row }
  | { readonly is: "rows"; readonly rows: readonly Row[] };

const post = (text: string, children: Row[] = []): Row => ({ children, kind: "post", text });

function parsed(text: string): readonly Markdown[] {
  return fromMarkdown(text, bodyMarkdown).children;
}

function sourceOf(text: string, from: Markdown | Item, to: Markdown | Item = from): string {
  return text.slice(from.position?.start.offset, to.position?.end.offset);
}

function fencedCode(source: string, node: Markdown): string | undefined {
  if (node.type !== "code" || /^ {0,3}(?:`{3}|~{3})/u.test(sourceOf(source, node))) {
    return undefined;
  }
  const runs = [...node.value.matchAll(/`+/gu)].map(([run]) => run.length + 1);
  const fence = "`".repeat(Math.max(3, ...runs));
  return `${fence}\n${node.value}\n${fence}`;
}

function typedOpener(line: string) {
  const opening = typedBlockOpening(line.replace(/[ \t]+$/u, ""));
  return (
    opening && {
      attributes: new Map(
        opening.attributes.map(({ name, quoted, text }) => [
          name,
          quoted === undefined ? text.slice(1) : directiveAttributeValue(quoted),
        ])
      ),
      colons: opening.colons,
      name: "ask",
      type: opening.type,
    }
  );
}

const typedBlocks = (text: string, wholeText: boolean) =>
  readAskBlocks(text.split("\n"), {
    bodies: true,
    frontMatter: wholeText,
    typedOpener,
    wholeText,
  });

function holdsAsk(text: string): boolean {
  return typedBlocks(text, false).some(
    ({ end, frame }) => frame.type === "ask" && end !== undefined
  );
}

interface TypedBlock {
  readonly kind: string;
  readonly attributes: ReadonlyMap<string, string>;
  readonly inner: string;
}

type Part = TypedBlock | { readonly kind: undefined; readonly source: string };

function blocksOf(text: string, wholeText: boolean): readonly Part[] {
  const lines = text.split("\n");
  const parts: Part[] = [];
  let next = 0;
  const wordsUpTo = (to: number) => {
    const source = lines
      .slice(next, to)
      .join("\n")
      .replace(/^\uFEFF+/u, "");
    if (source.trim() !== "") parts.push({ kind: undefined, source });
  };
  for (const { body, contained, end, frame, line } of typedBlocks(text, wholeText)) {
    if (contained || end === undefined || line < next) continue;
    wordsUpTo(line);
    parts.push({ attributes: frame.attributes, inner: body.join("\n"), kind: frame.type });
    next = end + 1;
  }
  wordsUpTo(lines.length);
  return parts;
}

type Phrasing = Extract<Markdown, { type: "paragraph" }>["children"][number];

function textOf(node: Phrasing): string {
  switch (node.type) {
    case "text":
    case "inlineCode":
      return node.value;
    case "break":
      return "\n";
    case "html":
      return "";
    default:
      return "children" in node ? node.children.map(textOf).join("") : "";
  }
}

function optionOf(item: Item): AskOption | undefined {
  const [words] = item.children;
  if (item.children.length !== 1 || words?.type !== "paragraph") return undefined;
  const line = words.children
    .map(textOf)
    .join("")
    .trim()
    .replace(/\s*\n\s*/gu, " ");
  const at = line.indexOf(": ");
  return at === -1
    ? { label: line }
    : { description: line.slice(at + 2).trim(), label: line.slice(0, at).trim() };
}

function questionOf(inner: string): Pick<Row, "options" | "text"> {
  const blocks = parsed(inner);
  const whole = { text: inner.trim() };
  const list = blocks.at(-1);
  const [first] = blocks;
  const before = blocks.at(-2);
  if (list?.type !== "list" || list.ordered === true || first === undefined) return whole;
  if (before === undefined || blocks.slice(0, -1).some(({ type }) => type === "list")) return whole;
  const options = list.children.map((item) => optionOf(item));
  if (options.some((option) => option === undefined)) return whole;
  return { options: options as AskOption[], text: sourceOf(inner, first, before) };
}

function selectedOf(value: string | undefined): readonly string[] {
  try {
    const selected: unknown = JSON.parse(value ?? "[]");
    return Array.isArray(selected) ? selected.map(String) : [];
  } catch {
    return [];
  }
}

export function answerWords(selected: readonly string[], text: string): string {
  return [selected.join(", "), text].filter((words) => words.trim() !== "").join("\n\n");
}

function answerOnPage(attributes: ReadonlyMap<string, string>, answerOf: AnswerOf): string {
  const id = attributes.get("id");
  if (id === undefined) return "";
  const answeredAt = attributes.get("answered_at");
  const answeredBy = attributes.get("answered_by");
  return (
    answerOf({
      id,
      ...(answeredAt === undefined ? {} : { answeredAt }),
      ...(answeredBy === undefined ? {} : { answeredBy }),
    }) ?? ""
  );
}

function askRow({ attributes, inner: written }: TypedBlock, answerOf: AnswerOf): Row {
  const inner = wordsIn(written);
  if ((attributes.get("state") ?? "open") === "open") {
    return {
      ...questionOf(inner),
      children: [],
      kind: "question",
      ...(attributes.get("multiple") === "true" ? { multiple: true } : {}),
    };
  }
  const held = answerWords(selectedOf(attributes.get("selected")), attributes.get("answer") ?? "");
  const answer = held === "" ? answerOnPage(attributes, answerOf) : held;
  return post(inner.trim(), answer.trim() === "" ? [] : [post(answer)]);
}

function trimmedWords(source: string): string {
  const [first] = parsed(source);
  const fenced = first === undefined ? undefined : fencedCode(source, first);
  if (fenced === undefined) return source.trim();
  const rest = source.slice(first?.position?.end.offset).trim();
  return rest === "" ? fenced : `${fenced}\n\n${rest}`;
}

function wordsIn(text: string): string {
  return blocksOf(text, false)
    .map((part) => (part.kind === undefined ? trimmedWords(part.source) : typedWords(part)))
    .filter((words) => words !== "")
    .join("\n\n");
}

function typedWords({ attributes, inner }: TypedBlock): string {
  return [attributes.get("title") ?? "", wordsIn(inner)]
    .filter((words) => words !== "")
    .join("\n\n");
}

function typedBlock(part: TypedBlock, answerOf: AnswerOf): Block {
  const { attributes, inner, kind } = part;
  switch (kind) {
    case "ask":
      return { is: "rows", rows: [askRow(part, answerOf)] };
    case "requirement":
      return {
        is: "rows",
        rows: [{ children: [], id: attributes.get("id"), kind, text: wordsIn(inner) }],
      };
    case "check":
      return {
        is: "rows",
        rows: [
          {
            children: [],
            kind,
            negative: attributes.get("negative_control"),
            serves: attributes.get("serves") ?? "",
            text: wordsIn(inner),
          },
        ],
      };
    default: {
      if (!holdsAsk(inner)) return { is: "text", row: post(typedWords(part)) };
      const rows = rowsOf(inner, answerOf);
      const title = attributes.get("title") ?? "";
      return { is: "rows", rows: title === "" ? rows : [post(title, rows)] };
    }
  }
}

function withoutColumns(line: string, columns: number): string {
  let column = 0;
  let at = 0;
  while (column < columns && (line[at] === " " || line[at] === "\t")) {
    column += line[at] === "\t" ? 4 - (column % 4) : 1;
    at += 1;
  }
  return " ".repeat(Math.max(0, column - columns)) + line.slice(at);
}

function itemRows(text: string, list: List, item: Item, answerOf: AnswerOf): readonly Row[] {
  const start = item.position?.start.offset ?? 0;
  const column = (item.position?.start.column ?? 1) - 1;
  const [mark = ""] = /^(?:[-*+]|\d{1,9}[.)])[ \t]*/u.exec(text.slice(start)) ?? [];
  const first = item.children[0]?.position?.start;
  const inset = first?.line === item.position?.start.line ? first?.column : undefined;
  const width =
    inset === undefined || inset - 1 > column + mark.length ? mark.length : inset - 1 - column;
  const content = inset === undefined ? mark.trimEnd().length + 1 : width;
  const source = sourceOf(text, item);
  const lines = source.slice(width).split("\n");
  const inner = lines.map((line, at) => (at === 0 ? line : withoutColumns(line, column + content)));
  const isOneLine = lines.length === 1 && item.children[0]?.type === "paragraph";
  const blocks: readonly Block[] = isOneLine
    ? [{ is: "text", row: post(source.slice(width)) }]
    : blocksIn(inner.join("\n"), answerOf);
  const at = blocks.findIndex(({ is }) => is === "rows");
  const words = (at === -1 ? blocks : blocks.slice(0, at))
    .map((block) => (block.is === "rows" ? "" : (block.row.source ?? block.row.text)))
    .filter((each) => each.trim() !== "");
  const children = under(at === -1 ? [] : blocks.slice(at));
  if (words.length === 0) return children;
  const own = words.join("\n\n");
  const numbered = list.ordered === true;
  const indent = " ".repeat(content);
  return [
    post(numbered ? `${mark.trim()} ${own.replace(/\n(?=.)/gu, `\n${indent}`)}` : own, children),
  ];
}

function holderBlock(
  written: string,
  inner: string,
  shown: (row: Row) => Row,
  answerOf: AnswerOf
): Block {
  if (!holdsAsk(inner)) return { is: "text", row: post(written) };
  return { is: "rows", rows: rowsOf(inner, answerOf).map(shown) };
}

function blocksIn(text: string, answerOf: AnswerOf, wholeText = false): readonly Block[] {
  return blocksOf(text, wholeText).flatMap((part): readonly Block[] => {
    if (part.kind !== undefined) return [typedBlock(part, answerOf)];
    const { source } = part;
    return parsed(source).flatMap((node): readonly Block[] => {
      switch (node.type) {
        case "thematicBreak":
          return [];
        case "heading": {
          const [first] = node.children;
          const last = node.children.at(-1);
          if (first === undefined || last === undefined) return [];
          const text = sourceOf(source, first as Markdown, last as Markdown);
          return [
            {
              depth: node.depth,
              is: "heading",
              row: { ...post(text), source: sourceOf(source, node) },
            },
          ];
        }
        case "list":
          return [
            {
              is: "rows",
              rows: node.children.flatMap((item) => itemRows(source, node, item, answerOf)),
            },
          ];
        case "blockquote": {
          const quote = sourceOf(source, node);
          return [holderBlock(quote, quote.replace(/^ {0,3}> ?/gmu, ""), quoted, answerOf)];
        }
        case "footnoteDefinition": {
          const note = sourceOf(source, node);
          const inner = note
            .replace(/^[ \t]*\[\^(?:\\.|[^\]\\])*\]:[ \t]*/u, "")
            .replace(/^ {4}/gmu, "");
          return [holderBlock(note, inner, (row) => row, answerOf)];
        }
        default:
          return [{ is: "text", row: post(fencedCode(source, node) ?? sourceOf(source, node)) }];
      }
    });
  });
}

function quoted(row: Row): Row {
  if (row.kind !== "post") return row;
  return { ...row, children: row.children.map(quoted), text: row.text.replace(/^/gmu, "> ") };
}

function under(blocks: readonly Block[]): Row[] {
  const top: Row[] = [];
  const open: { readonly depth: number; readonly rows: Row[] }[] = [{ depth: 0, rows: top }];
  for (const block of blocks) {
    if (block.is === "rows") {
      open.at(-1)?.rows.push(...block.rows);
      continue;
    }
    if (block.is === "heading") {
      while ((open.at(-1)?.depth ?? 0) >= block.depth) open.pop();
    }
    open.at(-1)?.rows.push(block.row);
    if (block.is === "heading") open.push({ depth: block.depth, rows: block.row.children });
  }
  return top;
}

function worded(rows: readonly Row[]): Row[] {
  return rows.flatMap((row) => {
    const children = worded(row.children);
    return row.text.trim() === "" ? children : [{ ...row, children }];
  });
}

const rowsOf = (text: string, answerOf: AnswerOf): Row[] => worded(under(blocksIn(text, answerOf)));

function asWords({ negative = "", text }: Pick<Row, "negative" | "text">): string {
  return negative === "" ? text : `${text}\n\n${TREE_WORDS.failsWhen} ${negative}`;
}

const kindsBelow = ({ kind, text }: Row): readonly LineKind[] =>
  kindsUnder(undefined, { after: null, key: "", kind, parent: null, text });

function withStanding(rows: readonly Row[], kinds: readonly LineKind[]): Row[] {
  return rows.map((row) => {
    const standing =
      row.kind === "check" || kinds.includes(row.kind) ? row : post(asWords(row), row.children);
    return { ...standing, children: withStanding(standing.children, kindsBelow(standing)) };
  });
}

function all(rows: readonly Row[]): readonly Row[] {
  return rows.flatMap((row) => [row, ...all(row.children)]);
}

function servedChecks(every: readonly Row[]) {
  const checks = new Map<string, Row[]>();
  for (const { id, kind } of every) {
    if (kind === "requirement" && id !== undefined) checks.set(id, []);
  }
  const moved = new Set<Row>();
  for (const row of every) {
    if (row.kind !== "check") continue;
    const served = (row.serves ?? "")
      .split(/\s+/u)
      .map((ref) => checks.get(parseCanonicalBlockReference(ref)?.block ?? ""))
      .find((held) => held !== undefined);
    if (served === undefined) continue;
    served.push(row);
    moved.add(row);
  }
  return { checks, moved };
}

function checkRow({ kind, negative = "", text }: Row): PastedRow {
  return negative.trim() === "" ? post(text) : { children: [], kind, negative, text };
}

function withChecks(
  rows: readonly Row[],
  kinds: readonly LineKind[],
  served: ReturnType<typeof servedChecks>
): PastedRow[] {
  return rows.flatMap((row): PastedRow[] => {
    const { children, id, serves: _serves, source: _source, ...own } = row;
    if (row.kind === "check") {
      if (served.moved.has(row)) return [];
      return [kinds.includes("check") ? checkRow(row) : post(asWords(row))];
    }
    const checks = (id === undefined ? undefined : served.checks.get(id)) ?? [];
    if (id !== undefined) served.checks.delete(id);
    return [
      {
        ...own,
        children: [...withChecks(children, kindsBelow(row), served), ...checks.map(checkRow)],
      },
    ];
  });
}

function onePlainParagraph(text: string): boolean {
  const parts = blocksOf(text, true);
  const [part] = parts;
  if (parts.length !== 1 || part === undefined || part.kind !== undefined) return false;
  const nodes = parsed(part.source);
  return nodes.length === 1 && nodes[0]?.type === "paragraph";
}

export function pastedRows(
  markdown: string,
  kinds: readonly LineKind[],
  answerOf: AnswerOf = () => undefined
): readonly PastedRow[] | undefined {
  const text = markdown.replace(/\r\n?/gu, "\n");
  const read = under(blocksIn(text, answerOf, true));
  const [first] = read;
  const lone = read.length === 1 && first?.kind === "post" && first.children.length === 0;
  if (lone && onePlainParagraph(text)) return undefined;
  const rows = worded(read);
  if (rows.length === 0) return undefined;
  const standing = withStanding(rows, kinds);
  return withChecks(standing, kinds, servedChecks(all(standing)));
}

export function linesOfPaste(
  rows: readonly PastedRow[],
  place: Pick<Line, "after" | "parent">,
  newKey: () => string
): readonly Line[] {
  let { after } = place;
  return rows.flatMap(({ children, ...row }) => {
    const key = newKey();
    const line: Line = { ...row, after, key, parent: place.parent };
    after = key;
    return [line, ...linesOfPaste(children, { after: null, parent: key }, newKey)];
  });
}
