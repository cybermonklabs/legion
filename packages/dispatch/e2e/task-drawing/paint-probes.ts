import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { BrowserContext, Page } from "../test";

export type ProbedFunction =
  | "paintInlineMarkdown"
  | "paintBlock"
  | "replaceBlockInSlices"
  | "buildBlockInSlices"
  | "plainLines";

export interface PaintInput {
  readonly name: ProbedFunction;
  readonly before: DocumentJSON;
  readonly after: DocumentJSON;
  readonly scope:
    | { readonly kind: "whole" }
    | { readonly kind: "cut"; readonly eligible: readonly number[] };
}

interface PaintReading {
  readonly inputs: PaintInput[];
  readonly errors: string[];
}

type PaintDocument = { toJSON(): DocumentJSON };

interface ProbePage {
  __taskDrawingProbe?: (
    name: ProbedFunction,
    doc: PaintDocument,
    scope: PaintInput["scope"]
  ) => void;
  __readTaskDrawingProbe?: () => PaintReading;
}

export function probePaintInputs(context: BrowserContext, words: readonly string[]): Promise<void> {
  return context.addInitScript((kept) => {
    const inputs: (Omit<PaintInput, "after"> & { readonly doc: PaintDocument })[] = [];
    const errors: string[] = [];
    const page = window as unknown as ProbePage;
    page.__taskDrawingProbe = (name, doc, scope) => {
      try {
        const json = JSON.stringify(doc.toJSON());
        if (!kept.some((word) => json.includes(word))) return;
        inputs.push({
          before: JSON.parse(json) as DocumentJSON,
          doc,
          name,
          scope: structuredClone(scope),
        });
      } catch (error) {
        errors.push(`${name}: ${String(error)}`);
      }
    };
    page.__readTaskDrawingProbe = () => ({
      errors,
      inputs: inputs.map(({ doc, ...input }) => ({ ...input, after: doc.toJSON() })),
    });
  }, words);
}

export function readPaintInputs(page: Page): Promise<PaintReading> {
  return page.evaluate(() => {
    const probe = (window as unknown as ProbePage).__readTaskDrawingProbe;
    return probe?.() ?? { errors: ["the page ran no probe's setup"], inputs: [] };
  });
}
