import {
  attributeValue,
  parseCanonicalBlockReference,
  type TypedBlockOpening,
  typedBlockOpening,
} from "@legion/contracts/dispatch-block-ref";
import { boundBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmTable } from "micromark-extension-gfm-table";

import { codeFenceEnd } from "../../lib/document-blocks";
import type { Line, LineKind, LineOption } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

boundBlockNesting();

export interface PastedRow {
  readonly kind: LineKind;
  readonly text: string;
  readonly negative?: string;
  readonly options?: readonly LineOption[];
  readonly multiple?: boolean;
  readonly children: readonly PastedRow[];
}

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
  return fromMarkdown(text, {
    extensions: [gfmTable()],
    mdastExtensions: [gfmTableFromMarkdown()],
  }).children;
}

function sourceOf(text: string, from: Markdown | Item, to: Markdown | Item = from): string {
  return text.slice(from.position?.start.offset, to.position?.end.offset);
}

function closingLine(lines: readonly string[], start: number, colons: number): number | undefined {
  for (let at = start + 1; at < lines.length; at += 1) {
    const line = lines[at] ?? "";
    const code = codeFenceEnd(lines, at);
    if (code !== undefined) at = code;
    else if (line.trimEnd() === ":".repeat(colons)) return at;
  }
  return undefined;
}

function attributesOf({ attributes }: TypedBlockOpening): ReadonlyMap<string, string> {
  return new Map(
    attributes.map(({ name, quoted, text }) => [
      name,
      quoted === undefined ? text.slice(1) : attributeValue(quoted),
    ])
  );
}

function holdsAsk(text: string): boolean {
  return blocksOf(text.split("\n")).some(({ kind }) => kind === "ask");
}

interface TypedBlock {
  readonly kind: string;
  readonly attributes: ReadonlyMap<string, string>;
  readonly inner: string;
  readonly source: string;
}

type Part = TypedBlock | { readonly kind: undefined; readonly source: string };

function blocksOf(lines: readonly string[]): readonly Part[] {
  const parts: Part[] = [];
  let words: string[] = [];
  const endWords = () => {
    if (words.some((line) => line.trim() !== "")) {
      parts.push({ kind: undefined, source: words.join("\n") });
    }
    words = [];
  };
  for (let at = 0; at < lines.length; at += 1) {
    const line = lines[at] ?? "";
    const code = codeFenceEnd(lines, at);
    const opening = code === undefined ? typedBlockOpening(line.trimEnd()) : undefined;
    const end = opening === undefined ? undefined : closingLine(lines, at, opening.colons);
    if (opening === undefined || end === undefined) {
      words.push(...lines.slice(at, (code ?? at) + 1));
      at = code ?? at;
      continue;
    }
    endWords();
    parts.push({
      attributes: attributesOf(opening),
      inner: lines.slice(at + 1, end).join("\n"),
      kind: opening.type,
      source: lines.slice(at, end + 1).join("\n"),
    });
    at = end;
  }
  endWords();
  return parts;
}

function optionOf(text: string, item: Item): LineOption | undefined {
  const [words] = item.children;
  if (item.children.length !== 1 || words?.type !== "paragraph") return undefined;
  const line = sourceOf(text, words).replace(/\s*\n\s*/gu, " ");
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
  const options = list.children.map((item) => optionOf(inner, item));
  if (options.some((option) => option === undefined)) return whole;
  return { options: options as LineOption[], text: sourceOf(inner, first, before) };
}

function selectedOf(value: string | undefined): readonly string[] {
  try {
    const selected: unknown = JSON.parse(value ?? "[]");
    return Array.isArray(selected) ? selected.map(String) : [];
  } catch {
    return [];
  }
}

function askRow({ attributes, inner: written }: TypedBlock): Row {
  const inner = wordsIn(written);
  if ((attributes.get("state") ?? "open") === "open") {
    return {
      ...questionOf(inner),
      children: [],
      kind: "question",
      ...(attributes.get("multiple") === "true" ? { multiple: true } : {}),
    };
  }
  const answer = [selectedOf(attributes.get("selected")).join(", "), attributes.get("answer") ?? ""]
    .filter((words) => words !== "")
    .join("\n\n");
  return post(inner.trim(), answer === "" ? [] : [post(answer)]);
}

function wordsIn(text: string): string {
  return blocksOf(text.split("\n"))
    .map((part) => (part.kind === undefined ? part.source.trim() : typedWords(part)))
    .filter((words) => words !== "")
    .join("\n\n");
}

function typedWords({ attributes, inner }: TypedBlock): string {
  return [attributes.get("title") ?? "", wordsIn(inner)]
    .filter((words) => words !== "")
    .join("\n\n");
}

function typedBlock(part: TypedBlock): Block {
  const { attributes, inner, kind } = part;
  switch (kind) {
    case "ask":
      return { is: "rows", rows: [askRow(part)] };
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
      const rows = rowsOf(inner);
      const title = attributes.get("title") ?? "";
      return { is: "rows", rows: title === "" ? rows : [post(title, rows)] };
    }
  }
}

function itemRows(text: string, list: List, item: Item): readonly Row[] {
  const start = item.position?.start.offset ?? 0;
  const column = (item.position?.start.column ?? 1) - 1;
  const [mark = ""] = /^(?:[-*+]|\d{1,9}[.)])[ \t]*/u.exec(text.slice(start)) ?? [];
  const inset = item.children[0]?.position?.start.column;
  const width =
    inset === undefined || inset - 1 > column + mark.length ? mark.length : inset - 1 - column;
  const source = sourceOf(text, item);
  const lines = source.slice(width).split("\n");
  const margin = new RegExp(`^ {0,${column + width}}`, "u");
  const inner = lines.map((line, at) => (at === 0 ? line : line.replace(margin, "")));
  const isOneLine = lines.length === 1 && item.children[0]?.type === "paragraph";
  const blocks: readonly Block[] = isOneLine
    ? [{ is: "text", row: post(source.slice(width)) }]
    : blocksIn(inner.join("\n"));
  const at = blocks.findIndex(({ is }) => is === "rows");
  const words = (at === -1 ? blocks : blocks.slice(0, at)).map((block) =>
    block.is === "rows" ? "" : (block.row.source ?? block.row.text)
  );
  const children = under(at === -1 ? [] : blocks.slice(at));
  if (words.length === 0) return children;
  const own = words.join("\n\n");
  const numbered = list.ordered === true;
  const indent = " ".repeat(width);
  return [
    post(numbered ? `${mark.trim()} ${own.replace(/\n(?=.)/gu, `\n${indent}`)}` : own, children),
  ];
}

function blocksIn(text: string): readonly Block[] {
  return blocksOf(text.split("\n")).flatMap((part): readonly Block[] => {
    if (part.kind !== undefined) return [typedBlock(part)];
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
            { is: "rows", rows: node.children.flatMap((item) => itemRows(source, node, item)) },
          ];
        case "blockquote": {
          const quote = sourceOf(source, node);
          const inner = quote.replace(/^ {0,3}> ?/gmu, "");
          if (!holdsAsk(inner)) return [{ is: "text", row: post(quote) }];
          return [{ is: "rows", rows: rowsOf(inner).map(quoted) }];
        }
        default:
          return [{ is: "text", row: post(sourceOf(source, node)) }];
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

const rowsOf = (text: string): Row[] => under(blocksIn(text));

function asWords({ negative = "", text }: Pick<Row, "negative" | "text">): string {
  return negative === "" ? text : `${text}\n\n${TREE_WORDS.failsWhen} ${negative}`;
}

const UNDER_A_POST: readonly LineKind[] = ["post", "question", "requirement"];

function withStanding(rows: readonly Row[], kinds: readonly LineKind[]): Row[] {
  return rows.map((row) => {
    if (row.kind !== "check" && !kinds.includes(row.kind)) return post(asWords(row));
    return { ...row, children: withStanding(row.children, UNDER_A_POST) };
  });
}

function all(rows: readonly Row[]): readonly Row[] {
  return rows.flatMap((row) => [row, ...all(row.children)]);
}

function servedBy(every: readonly Row[], { serves = "" }: Row): Row | undefined {
  const blocks = serves.split(/\s+/u).map((ref) => parseCanonicalBlockReference(ref)?.block);
  return every.find(
    ({ id, kind }) => kind === "requirement" && id !== undefined && blocks.includes(id)
  );
}

function checkRow({ kind, negative = "", text }: Row): PastedRow {
  return negative.trim() === "" ? post(text) : { children: [], kind, negative, text };
}

function withChecks(
  rows: readonly Row[],
  kinds: readonly LineKind[],
  every: readonly Row[]
): PastedRow[] {
  return rows.flatMap((row): PastedRow[] => {
    const { children, id: _id, serves: _serves, source: _source, ...own } = row;
    if (row.kind === "check") {
      if (servedBy(every, row) !== undefined) return [];
      return [kinds.includes("check") ? checkRow(row) : post(asWords(row))];
    }
    const checks = every.filter((each) => each.kind === "check" && servedBy(every, each) === row);
    return [
      {
        ...own,
        children: [...withChecks(children, UNDER_A_POST, every), ...checks.map(checkRow)],
      },
    ];
  });
}

export function pastedRows(
  markdown: string,
  kinds: readonly LineKind[]
): readonly PastedRow[] | undefined {
  const rows = rowsOf(markdown.replace(/\r\n?/gu, "\n"));
  const [first] = rows;
  if (first === undefined) return undefined;
  if (rows.length === 1 && first.kind === "post" && first.children.length === 0) return undefined;
  const standing = withStanding(rows, kinds);
  return withChecks(standing, kinds, all(standing));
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
