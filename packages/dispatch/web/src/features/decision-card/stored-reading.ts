import type { DisplayTree } from "@legion/contracts";
import { boundBlockNesting } from "@legion/proof-editor/block-nesting";
import { taskCheckOutsideItemFromMarkdown } from "@legion/proof-editor/task-check-outside-item";
import { fromMarkdown, type Options } from "mdast-util-from-markdown";
import { frontmatterFromMarkdown } from "mdast-util-frontmatter";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmStrikethroughFromMarkdown } from "mdast-util-gfm-strikethrough";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { frontmatter } from "micromark-extension-frontmatter";
import { gfmFootnote } from "micromark-extension-gfm-footnote";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { gfmTable } from "micromark-extension-gfm-table";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

boundBlockNesting();

type ParsedRoot = ReturnType<typeof fromMarkdown>;

type Parsed = ParsedRoot["children"][number];

type ParsedRow = Extract<Parsed, { type: "tableRow" }>;

const STORED_TEXT_PARSE: Options = {
  extensions: [
    gfmFootnote(),
    gfmStrikethrough(),
    gfmTable(),
    gfmTaskListItem(),
    frontmatter(["yaml"]),
  ],
  mdastExtensions: [
    gfmFootnoteFromMarkdown(),
    gfmStrikethroughFromMarkdown(),
    gfmTableFromMarkdown(),
    gfmTaskListItemFromMarkdown(),
    taskCheckOutsideItemFromMarkdown(),
    frontmatterFromMarkdown(["yaml"]),
  ],
};

interface HeldReading {
  readonly reading: DisplayTree;
  holders: number;
}

const readings = new Map<string, HeldReading>();

const held = new WeakMap<object, { readonly markdown: string; readonly reading: DisplayTree }>();

const releases = new FinalizationRegistry<string>((markdown) => {
  const entry = readings.get(markdown);
  if (entry === undefined) return;
  entry.holders -= 1;
  if (entry.holders === 0) readings.delete(markdown);
});

const NO_MARKS: readonly DisplayTree[] = [];

export const LINE_FEED = /\r\n?|\n/gu;

const MARKUP = /[\\`*_[\]<>&|~\0\uFEFF]|^[ \t]*(?:[#+:=-]|\d{1,9}[.)])|^ {0,3}\t|^ {4}/mu;

function withoutEdgeSpace(line: string): string {
  let start = 0;
  for (; start < line.length; start++) {
    if (line[start] !== " " && line[start] !== "\t") break;
  }
  let end = line.length;
  for (; end > start; end--) {
    if (line[end - 1] !== " " && line[end - 1] !== "\t") break;
  }
  return line.slice(start, end);
}

export function storedReading(markdown: string, holder?: object): DisplayTree {
  const own = holder === undefined ? undefined : held.get(holder);
  if (own?.markdown === markdown) return own.reading;
  if (isPlainText(markdown)) return plainReading(markdown);
  if (holder === undefined) return readings.get(markdown)?.reading ?? parsedReading(markdown);
  let entry = readings.get(markdown);
  if (entry === undefined) {
    entry = { holders: 0, reading: parsedReading(markdown) };
    readings.set(markdown, entry);
  }
  entry.holders += 1;
  releases.register(holder, markdown);
  held.set(holder, { markdown, reading: entry.reading });
  return entry.reading;
}

export function isPlainText(markdown: string): boolean {
  return !MARKUP.test(markdown);
}

export function plainReading(markdown: string): DisplayTree {
  const paragraphs: DisplayTree[] = [];
  let lines: string[] = [];
  for (const line of markdown.split(LINE_FEED)) {
    const words = withoutEdgeSpace(line);
    if (words !== "") {
      lines.push(words);
    } else if (lines.length > 0) {
      paragraphs.push(paragraphOf(lines));
      lines = [];
    }
  }
  if (lines.length > 0) paragraphs.push(paragraphOf(lines));
  return withContent("doc", paragraphs);
}

function paragraphOf(lines: readonly string[]): DisplayTree {
  return { content: [{ text: lines.join(" "), type: "text" }], type: "paragraph" };
}

export function parsedReading(markdown: string): DisplayTree {
  const root = fromMarkdown(markdown, STORED_TEXT_PARSE);
  let defined: ReadonlyMap<string, DisplayTree> | undefined;
  const links: DefinedLinks = (identifier) => {
    defined ??= definedLinks(root.children, new Map());
    return defined.get(identifier);
  };
  return withContent("doc", blocksOf(root.children, links));
}

type DefinedLinks = (identifier: string) => DisplayTree | undefined;

function definedLinks(
  nodes: readonly Parsed[],
  links: Map<string, DisplayTree>
): Map<string, DisplayTree> {
  for (const node of nodes) {
    switch (node.type) {
      case "definition":
        if (!links.has(node.identifier)) {
          links.set(node.identifier, linkMark(node.url, node.title));
        }
        break;
      case "blockquote":
      case "list":
      case "listItem":
      case "footnoteDefinition":
        definedLinks(node.children, links);
        break;
      case "break":
      case "code":
      case "containerDirective":
      case "delete":
      case "emphasis":
      case "footnoteReference":
      case "heading":
      case "html":
      case "image":
      case "imageReference":
      case "inlineCode":
      case "leafDirective":
      case "link":
      case "linkReference":
      case "paragraph":
      case "strong":
      case "table":
      case "tableCell":
      case "tableRow":
      case "text":
      case "textDirective":
      case "thematicBreak":
      case "yaml":
        break;
    }
  }
  return links;
}

function blocksOf(nodes: readonly Parsed[], links: DefinedLinks): DisplayTree[] {
  const blocks: DisplayTree[] = [];
  for (const node of nodes) {
    const block = blockOf(node, links);
    if (block !== undefined) blocks.push(block);
  }
  return blocks;
}

function blockOf(node: Parsed, links: DefinedLinks): DisplayTree | undefined {
  switch (node.type) {
    case "paragraph":
    case "heading":
      return withContent(node.type, runsOf(node.children, links));
    case "blockquote":
      return withContent("blockquote", blocksOf(node.children, links));
    case "list": {
      if (node.ordered !== true) return withContent("bullet_list", blocksOf(node.children, links));
      const list = withContent("ordered_list", blocksOf(node.children, links));
      if (node.start != null && node.start !== 1) return { attrs: { order: node.start }, ...list };
      return list;
    }
    case "listItem":
      return withContent("list_item", blocksOf(node.children, links));
    case "code": {
      const runs: DisplayTree[] = [];
      addText(runs, node.value, NO_MARKS);
      return withContent("code_block", runs);
    }
    case "thematicBreak":
      return { type: "hr" };
    case "html":
      return { content: [{ type: "html" }], type: "paragraph" };
    case "table":
      return withContent(
        "table",
        node.children.map((row, at) => rowOf(row, at === 0, links))
      );
    case "footnoteDefinition":
      return withContent("footnote_definition", blocksOf(node.children, links));
    case "yaml": {
      const text = node.value === "" ? "---\n---" : `---\n${node.value}\n---`;
      return { content: [{ text, type: "text" }], type: "frontmatter" };
    }
    case "break":
    case "containerDirective":
    case "definition":
    case "delete":
    case "emphasis":
    case "footnoteReference":
    case "image":
    case "imageReference":
    case "inlineCode":
    case "leafDirective":
    case "link":
    case "linkReference":
    case "strong":
    case "tableCell":
    case "tableRow":
    case "text":
    case "textDirective":
      return undefined;
  }
}

function rowOf(row: ParsedRow, header: boolean, links: DefinedLinks): DisplayTree {
  const cell = header ? "table_header" : "table_cell";
  return withContent(
    header ? "table_header_row" : "table_row",
    row.children.map((each) => ({
      content: [withContent("paragraph", runsOf(each.children, links))],
      type: cell,
    }))
  );
}

function runsOf(nodes: readonly Parsed[], links: DefinedLinks): DisplayTree[] {
  const runs: DisplayTree[] = [];
  addRuns(runs, nodes, NO_MARKS, links);
  return runs;
}

function addRuns(
  runs: DisplayTree[],
  nodes: readonly Parsed[],
  marks: readonly DisplayTree[],
  links: DefinedLinks
): void {
  for (const node of nodes) {
    switch (node.type) {
      case "text":
        addText(runs, node.value.replace(LINE_FEED, " "), marks);
        break;
      case "inlineCode":
        addText(runs, node.value, withMark(marks, "inlineCode"));
        break;
      case "strong":
        addRuns(runs, node.children, withMark(marks, "strong"), links);
        break;
      case "emphasis":
        addRuns(runs, node.children, withMark(marks, "emphasis"), links);
        break;
      case "delete":
        addRuns(runs, node.children, withMark(marks, "strike_through"), links);
        break;
      case "link":
      case "linkReference": {
        const link = node.type === "link" ? linkMark(node.url, node.title) : links(node.identifier);
        const linked =
          link === undefined ? marks : [...marks.filter((mark) => mark.type !== "link"), link];
        addRuns(runs, node.children, linked, links);
        break;
      }
      case "break":
        runs.push({ type: "hardbreak" });
        break;
      case "image":
      case "imageReference":
        runs.push({ type: "image" });
        break;
      case "footnoteReference":
        runs.push({ type: "footnote_reference" });
        break;
      case "html":
        runs.push({ type: "html" });
        break;
      case "blockquote":
      case "code":
      case "containerDirective":
      case "definition":
      case "footnoteDefinition":
      case "heading":
      case "leafDirective":
      case "list":
      case "listItem":
      case "paragraph":
      case "table":
      case "tableCell":
      case "tableRow":
      case "textDirective":
      case "thematicBreak":
      case "yaml":
        break;
    }
  }
}

function withMark(marks: readonly DisplayTree[], type: string): readonly DisplayTree[] {
  return marks.some((mark) => mark.type === type) ? marks : [...marks, { type }];
}

function linkMark(url: string, title: string | null | undefined): DisplayTree {
  return {
    attrs: title === null || title === undefined ? { href: url } : { href: url, title },
    type: "link",
  };
}

function addText(runs: DisplayTree[], text: string, marks: readonly DisplayTree[]): void {
  if (text === "") return;
  runs.push(marks.length === 0 ? { text, type: "text" } : { marks, text, type: "text" });
}

function withContent(type: string, content: readonly DisplayTree[]): DisplayTree {
  return content.length === 0 ? { type } : { content, type };
}
