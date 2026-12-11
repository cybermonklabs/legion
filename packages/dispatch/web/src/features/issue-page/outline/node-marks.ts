import { pageFailedText, pageStatusProgressText } from "../../../theme/classes";
import { pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import { OUTLINE_GLYPH_NAMES } from "../page-words";
import { type NodeMarkWord, nodeRenderers, type OutlineKind } from "./node-kind-tables";

export interface NeutralKindMark {
  readonly word: string;
  readonly glyph: string;
  readonly tone: "neutral";
  readonly className: string;
}

/** A kind never selects a colour. Its recorded kind word and shape carry that distinction. */
export function neutralKindMark(kind: OutlineKind): NeutralKindMark {
  const renderer = nodeRenderers[kind];
  return { word: renderer.label, glyph: renderer.glyph, tone: "neutral", className: pageMutedText };
}

export interface NodeMark {
  readonly word: NodeMarkWord;
  readonly glyph: "proposed" | "overtaken" | "only-you" | "gone";
  readonly tone: "progress" | "muted" | "private" | "danger";
  readonly className: string;
}

const PROPOSED: NodeMark = {
  word: OUTLINE_GLYPH_NAMES.proposed,
  glyph: "proposed",
  tone: "progress",
  className: pageStatusProgressText,
};
const OVERTAKEN: NodeMark = {
  word: OUTLINE_GLYPH_NAMES.overtaken,
  glyph: "overtaken",
  tone: "muted",
  className: pageMutedText,
};
const ONLY_YOU: NodeMark = {
  word: OUTLINE_GLYPH_NAMES["only-you"],
  glyph: "only-you",
  tone: "private",
  className: pageQuietText,
};
const GONE: NodeMark = {
  word: OUTLINE_GLYPH_NAMES.gone,
  glyph: "gone",
  tone: "danger",
  className: pageFailedText,
};
const LIFE_MARKS: Readonly<Record<string, NodeMark>> = {
  proposed: PROPOSED,
  overtaken: OVERTAKEN,
  gone: GONE,
};
const NO_MARKS: readonly NodeMark[] = [];

/** Only read fields determine these marks; pending writes do not change either field. */
export function resolveNodeMarks(state: string, visibility: string): readonly NodeMark[] {
  const life = LIFE_MARKS[state];
  if (visibility === "author") return life === undefined ? [ONLY_YOU] : [life, ONLY_YOU];
  return life === undefined ? NO_MARKS : [life];
}

export type NodeMarkPlace = "state-line" | "chip" | "parent-line";
export const NODE_MARK_PLACES: readonly NodeMarkPlace[] = ["state-line", "chip", "parent-line"];
export const RESERVED_LINES_BELOW_PX = 900;
export const NODE_ROW_SEPARATION_PX = 16;

/** The caller passes its allocated frame, not the browser window's width. */
export function usesReservedLines(allocatedFrameWidthPx: number): boolean {
  return allocatedFrameWidthPx < RESERVED_LINES_BELOW_PX;
}

export const RESERVED_LINE_ORDER = ["words", "attribution", "context", "status"] as const;
