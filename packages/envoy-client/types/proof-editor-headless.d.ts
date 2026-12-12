/**
 * The part of `@legion/proof-editor/headless` that `src/markdown.ts` calls, for the type check of
 * a package that compiles this package's sources under compiler options the editor's own sources
 * are not written for: the Oh My Pi plugins and their shared package compile with no DOM library,
 * and claude-envoy with exact optional properties and checked index access. Such a package maps
 * the module to this file in its tsconfig's `paths`. This package's own tsconfig maps nothing, so
 * its type check holds `src/markdown.ts` to the editor's real declarations, and a call there that
 * this file allows and the editor does not fails that check. Bun resolves the module by this
 * package's own tsconfig, so every bundle and every test loads the engine itself.
 */
import type { BlockSchema } from "@legion/contracts";

interface DocumentNode {
  toJSON(): unknown;
}

export interface HeadlessProofEditor {
  readonly schema: { nodeFromJSON(json: unknown): DocumentNode };
  parseMarkdown(
    markdown: string,
    softBreaks?: "space" | "line" | "inline",
    rawHtml?: "refuse" | "text",
    mintIds?: boolean
  ): DocumentNode;
  parseSyntax(
    markdown: string,
    softBreaks?: "space" | "line" | "inline",
    rawHtml?: "refuse" | "text",
    typedBlocks?: "none"
  ): unknown;
  serializeMarkdown(doc: DocumentNode): string;
}

export function createHeadlessProof(options?: {
  readonly blockId?: null;
  readonly blockSchema?: BlockSchema;
  readonly typedBlocks?: "live";
}): Promise<HeadlessProofEditor>;

export interface AskBlockTree {
  readonly type: string;
  readonly name?: string;
  readonly attributes?: Readonly<Record<string, string | null | undefined>>;
  readonly children?: readonly AskBlockTree[];
}

export function askBlockNodes<Node extends AskBlockTree & { readonly children?: readonly Node[] }>(
  tree: Node,
  schema: BlockSchema
): Node[];

interface SpanFacts {
  readonly start: number;
  readonly end: number;
}

export interface DirectiveAttributesFacts extends SpanFacts {
  readonly attributes: readonly {
    readonly name: string;
    readonly nameSpan: SpanFacts;
    readonly separator?: SpanFacts;
    readonly value?: SpanFacts;
  }[];
}
