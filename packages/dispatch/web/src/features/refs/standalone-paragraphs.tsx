import { blockIdOf, type ProseMirrorNode, paragraphSource } from "@legion/proof-editor/display";
import { createContext, type ReactNode } from "react";

export interface StandaloneParagraph {
  readonly kind: string;
  readonly placement: "after" | "replace";
  readonly waitForEdits?: boolean;
  readonly children: (ordinal: number, readAfter?: number) => ReactNode;
}

export type ClassifyStandaloneParagraph = (
  paragraphSource: string
) => StandaloneParagraph | undefined;
export const StandaloneParagraphClassifier = createContext<ClassifyStandaloneParagraph | undefined>(
  undefined
);

interface ParagraphLine {
  readonly blockId?: string;
  readonly element: HTMLElement;
  readonly source: string;
}

export interface StandaloneParagraphHost extends ParagraphLine {
  readonly paragraph: StandaloneParagraph;
  readonly ordinal: number;
}

export interface TimedParagraphHost extends StandaloneParagraphHost {
  readonly readAfter: number;
}

export const NO_PARAGRAPH_HOSTS: readonly [] = [];

const portalKeys = new WeakMap<HTMLElement, number>();
let nextPortalKey = 0;

export function portalKey(element: HTMLElement): number {
  let key = portalKeys.get(element);
  if (key === undefined) {
    key = nextPortalKey++;
    portalKeys.set(element, key);
  }
  return key;
}

const QUERY_EDIT_QUIET_MS = 1_000;
type ParagraphKey = string | HTMLElement;

export class ParagraphReadTiming {
  private owner: object | undefined;
  private hosts = new Map<ParagraphKey, TimedParagraphHost>();

  draw(
    owner: object,
    hosts: readonly StandaloneParagraphHost[],
    keyOf?: (host: StandaloneParagraphHost) => ParagraphKey
  ): readonly TimedParagraphHost[] {
    const initial = this.owner !== owner;
    const deadline = Date.now() + QUERY_EDIT_QUIET_MS;
    const entries = hosts.map((host) => ({ host, key: keyOf?.(host) ?? host.element }));
    const departed = new Map<string, TimedParagraphHost[]>();
    if (!initial && keyOf !== undefined) {
      const current = new Set(entries.map(({ key }) => key));
      for (const [key, previous] of this.hosts) {
        if (current.has(key) || previous.paragraph.waitForEdits !== true) continue;
        const matches = departed.get(previous.source);
        if (matches === undefined) departed.set(previous.source, [previous]);
        else matches.push(previous);
      }
    }
    const next = new Map<ParagraphKey, TimedParagraphHost>();
    const timed = entries.map(({ host, key }) => {
      const prior = this.hosts.get(key);
      const previous =
        prior ??
        (host.paragraph.waitForEdits === true ? departed.get(host.source)?.shift() : undefined);
      const readAfter =
        initial || host.paragraph.waitForEdits !== true
          ? 0
          : previous?.source === host.source && previous.paragraph.kind === host.paragraph.kind
            ? previous.readAfter
            : deadline;
      const entry = { ...host, readAfter };
      next.set(key, entry);
      return entry;
    });
    this.owner = owner;
    this.hosts = next;
    return timed;
  }

  clear(): void {
    this.hosts.clear();
  }
}

export function classifyParagraphHosts(
  lines: readonly ParagraphLine[],
  classify: ClassifyStandaloneParagraph
): readonly StandaloneParagraphHost[] {
  const ordinals = new Map<string, number>();
  const hosts = [];
  for (const line of lines) {
    const paragraph = classify(line.source);
    if (paragraph === undefined) continue;
    const ordinal = (ordinals.get(paragraph.kind) ?? 0) + 1;
    ordinals.set(paragraph.kind, ordinal);
    hosts.push({ ...line, paragraph, ordinal });
  }
  return hosts.length === 0 ? NO_PARAGRAPH_HOSTS : hosts;
}

export function collectParagraphHosts(
  root: HTMLElement,
  parsed: ProseMirrorNode,
  classify: ClassifyStandaloneParagraph,
  keepsBlockIds: boolean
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
      const blockId = keepsBlockIds ? blockIdOf(block) : null;
      return [blockId === null ? { element, source } : { blockId, element, source }];
    }),
    classify
  );
  for (const { element, paragraph } of hosts) {
    const line = replacements.get(element);
    if (paragraph.placement === "replace") line?.replaceWith(element);
    else line?.after(element);
  }
  return hosts;
}
