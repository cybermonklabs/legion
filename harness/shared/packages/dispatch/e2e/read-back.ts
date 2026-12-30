import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { DocumentReading } from "@legion/proof-editor/reading";

import { createIssue, getArtifactText } from "./api";
import type { DocumentShape } from "./engine-reading";

export type { DocumentShape };

export async function uploadedDocument(
  markdown: string,
  options?: Parameters<typeof getArtifactText>[1]
) {
  const issue = await createIssue({
    force: true,
    project: "CORE",
    spec: markdown,
    title: "Read back",
  });
  return getArtifactText(issue.primary_artifact_id, options);
}

export async function goReadBack(markdown: string): Promise<string> {
  return (await uploadedDocument(markdown)).markdown;
}

const ENGINE_SCRIPT = fileURLToPath(new URL("./engine-reading.ts", import.meta.url));

function runEngine(input: string, args: readonly string[], timeout?: number): unknown {
  return JSON.parse(
    execFileSync("bun", [ENGINE_SCRIPT, ...args], { encoding: "utf8", input, timeout })
  );
}

function engineReading(markdown: string): DocumentReading {
  return runEngine(markdown, []) as DocumentReading;
}

export function engineDocument(markdown: string): DocumentJSON {
  return runEngine(markdown, ["document"]) as DocumentJSON;
}

export function engineShapes(trees: readonly DocumentJSON[], timeout?: number): DocumentShape[] {
  return runEngine(JSON.stringify(trees), ["shapes"], timeout) as DocumentShape[];
}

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

export function engineTables(markdown: string): string[][][] {
  return engineReading(markdown).tables;
}

export function engineParagraphs(markdown: string): string[] {
  return engineReading(markdown).paragraphs.map(({ text }) => text);
}
