import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { SyntaxTree } from "@legion/proof-editor/headless";
import type { DocumentReading } from "@legion/proof-editor/reading";

import { createIssue, getArtifactText } from "./api";
import type { DocumentShape } from "./engine-reading";

export type { DocumentShape };

/** `markdown` uploaded as a new issue's spec, which the server's reader parses and stores, and
 *  the server's text of that document read back with `options`. */
export async function uploadedDocument(
  markdown: string,
  options?: Parameters<typeof getArtifactText>[1]
) {
  const issue = await createIssue({ project: "CORE", spec: markdown, title: "Read back" });
  return getArtifactText(issue.primary_artifact_id, options);
}

/** Go's reading of stored markdown: written as a new issue's spec, parsed and rendered again. */
export async function goReadBack(markdown: string): Promise<string> {
  return (await uploadedDocument(markdown)).markdown;
}

/** engine-reading.ts, which runs the headless engine under bun. */
const ENGINE_SCRIPT = fileURLToPath(new URL("./engine-reading.ts", import.meta.url));

/** engine-reading.ts's answer for `input`, its standard input, given `args` on its command line.
 *  With `timeout`, the runner kills the run once that many milliseconds pass and throws: the run
 *  is synchronous, so a timer of this process could not end it. */
function runEngine(input: string, args: readonly string[], timeout?: number): unknown {
  return JSON.parse(
    execFileSync("bun", [ENGINE_SCRIPT, ...args], { encoding: "utf8", input, timeout })
  );
}

/** The headless engine's reading of stored markdown, from engine-reading.ts. */
function engineReading(markdown: string): DocumentReading {
  return runEngine(markdown, []) as DocumentReading;
}

/** The headless engine's parse of stored markdown, from engine-reading.ts, as
 *  `ProseMirrorNode.toJSON()` writes it: the form of a pmdoc fixture's `pm_json`, with block ids
 *  of its own. */
export function engineDocument(markdown: string): DocumentJSON {
  return runEngine(markdown, ["document"]) as DocumentJSON;
}

/** The headless engine's syntax tree of stored markdown, with the places and facts the parse
 *  records, read by `engine-reading.ts` under Bun rather than Playwright's Node. */
export function engineSyntax(markdown: string): SyntaxTree {
  return runEngine(markdown, ["syntax"]) as SyntaxTree;
}

/** The shape of each of `trees` (`DocumentShape`), each rebuilt against the headless engine's
 *  schema, from engine-reading.ts's `shapes`. With `timeout`, a run past that many milliseconds
 *  is killed and throws. */
export function engineShapes(trees: readonly DocumentJSON[], timeout?: number): DocumentShape[] {
  return runEngine(JSON.stringify(trees), ["shapes"], timeout) as DocumentShape[];
}

/** The shape of `tree` and the shape of the headless engine's parse of `markdown`, in one run of
 *  engine-reading.ts's `read-back`: the shapes `engineShapes` answers for `tree` and for
 *  `engineDocument(markdown)`, since the parse goes through JSON text before it is shaped. With
 *  `timeout`, a run past that many milliseconds is killed and throws. */
export function engineReadBack(
  tree: DocumentJSON,
  markdown: string,
  timeout?: number
): [DocumentShape, DocumentShape] {
  return runEngine(JSON.stringify([tree, markdown]), ["read-back"], timeout) as [
    DocumentShape,
    DocumentShape,
  ];
}

/** The Markdown the headless engine's writer (`createHeadlessProof`'s `serializeMarkdown`) writes
 *  for its own parse of `markdown`, from engine-reading.ts. */
export function engineWriting(markdown: string): string {
  return runEngine(markdown, ["writing"]) as string;
}

/** The Markdown the headless engine's writer writes for `doc`, a document as JSON in the form
 *  `engineDocument` answers, from engine-reading.ts: a tree no Markdown spelling reads as can be
 *  written all the same. */
export function engineDocumentWriting(doc: DocumentJSON): string {
  return runEngine(JSON.stringify(doc), ["document-writing"]) as string;
}

/** The headless engine's reading of stored markdown: each table's rows, as their cells' text. */
export function engineTables(markdown: string): string[][][] {
  return engineReading(markdown).tables;
}

/** The headless engine's reading of each paragraph of stored markdown, as `readDocument` reads it
 *  (`@legion/proof-editor/reading`, `document-reading.ts:67`): the text of the DOM the serializer
 *  draws, with every run of whitespace collapsed to one space and the ends trimmed. What a `<br>`
 *  and a `hardbreak` each contribute to that text is `document-reading.ts:15-16`; what that does
 *  to a reading is the stored reading of `pmdoc/testdata/corpus/softbreak.md`, which reads
 *  `two spaces aloneare` where two spaces end the line and `a backslash keeps` where a tab stands
 *  before the backslash. The text of an inline `html` node and of a footnote reference's label,
 *  which the schema draws and no text node carries, is in it too. A row that holds Go's spelling
 *  of a body against the engine's, where the whitespace between its words is the point, reads the
 *  stored bytes (`goReadBack`) or `engineTables` instead; this answers what a reader sees. */
export function engineParagraphs(markdown: string): string[] {
  return engineReading(markdown).paragraphs.map(({ text }) => text);
}
