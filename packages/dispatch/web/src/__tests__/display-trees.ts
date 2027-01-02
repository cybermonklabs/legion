import type { DisplayTree } from "@legion/contracts";
import { snippetSegments } from "@legion/contracts/dispatch-snippet";
import { loadedEngine, type MarkdownEngine } from "../features/refs/markdown-engine";

export function displayTree(markdown: string): DisplayTree | undefined {
  return loadedEngine()?.parse(markdown)?.toJSON() as DisplayTree | undefined;
}

export interface EngineParses {
  readonly count: () => number;
  readonly restore: () => void;
}

export function countEngineParses(): EngineParses {
  const engine = loadedEngine();
  if (engine === undefined) {
    throw new Error("the Markdown engine did not load");
  }
  const own = engine.parse;
  const counted: { parse: MarkdownEngine["parse"] } = engine;
  let parses = 0;
  counted.parse = (...args) => {
    parses += 1;
    return own.apply(engine, args);
  };
  return {
    count: () => parses,
    restore: () => {
      counted.parse = own;
    },
  };
}

export function snippetSource(markdown: string): string {
  return markdown.replaceAll("\uE000", "").replaceAll("\uE001", "");
}

export function snippetTree(snippet: string): DisplayTree {
  const content = snippetSegments(snippet)
    .filter((segment) => segment.text !== "")
    .map((segment) =>
      segment.mark
        ? { marks: [{ type: "searchHighlight" }], text: segment.text, type: "text" }
        : { text: segment.text, type: "text" }
    );
  return {
    content: [{ attrs: { blockId: "b-000001" }, content, type: "paragraph" }],
    type: "doc",
  };
}
