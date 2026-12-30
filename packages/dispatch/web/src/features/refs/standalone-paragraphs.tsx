import { type ProseMirrorNode, paragraphSource } from "@legion/proof-editor/display";
import { createContext, type ReactNode } from "react";

export interface StandaloneParagraph {
  readonly kind: string;
  readonly placement: "after" | "replace";
  readonly children: (ordinal: number) => ReactNode;
}

export type ClassifyStandaloneParagraph = (
  paragraphSource: string
) => StandaloneParagraph | undefined;
export const StandaloneParagraphClassifier = createContext<ClassifyStandaloneParagraph | undefined>(
  undefined
);

export interface StandaloneParagraphHost {
  readonly element: HTMLElement;
  readonly paragraph: StandaloneParagraph;
  readonly ordinal: number;
}

export const NO_PARAGRAPH_HOSTS: readonly StandaloneParagraphHost[] = [];

export function classifyParagraphHosts(
  lines: readonly { readonly element: HTMLElement; readonly source: string }[],
  classify: ClassifyStandaloneParagraph
): readonly StandaloneParagraphHost[] {
  const ordinals = new Map<string, number>();
  const hosts = [];
  for (const { element, source } of lines) {
    const paragraph = classify(source);
    if (paragraph === undefined) continue;
    const ordinal = (ordinals.get(paragraph.kind) ?? 0) + 1;
    ordinals.set(paragraph.kind, ordinal);
    hosts.push({ element, paragraph, ordinal });
  }
  return hosts.length === 0 ? NO_PARAGRAPH_HOSTS : hosts;
}

export function collectParagraphHosts(
  root: HTMLElement,
  parsed: ProseMirrorNode,
  classify: ClassifyStandaloneParagraph
): readonly StandaloneParagraphHost[] {
  const lines = [...root.children].filter((child) => child.tagName === "P");
  const blocks: ProseMirrorNode[] = [];
  parsed.forEach((node) => {
    if (node.type.name === "paragraph") blocks.push(node);
  });
  if (blocks.length !== lines.length) return NO_PARAGRAPH_HOSTS;
  const replacements = new Map<HTMLElement, Element>();
  const hosts = classifyParagraphHosts(
    blocks.flatMap((block, index) => {
      const source = paragraphSource(block);
      const line = lines[index];
      if (source === undefined || line === undefined || line.textContent?.trim() !== source)
        return [];
      const element = root.ownerDocument.createElement("div");
      replacements.set(element, line);
      return [{ element, source }];
    }),
    classify
  );
  for (const { element, paragraph, ordinal } of hosts) {
    element.dataset.standaloneParagraph = `${paragraph.kind}-${ordinal}`;
    const line = replacements.get(element);
    if (paragraph.placement === "replace") line?.replaceWith(element);
    else line?.after(element);
  }
  return hosts;
}
