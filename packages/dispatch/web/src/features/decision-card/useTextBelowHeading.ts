import { useMemo } from "react";

import { useLoadedMarkdownEngine } from "../refs/markdown-engine";
import { textBelowHeading } from "./adapters";
import type { DecisionText } from "./DecisionCard";

/** A decision's text below the heading the card draws (`textBelowHeading`), for the renderer
 *  that a card's host hands the card: the margin's and the Dashboard's. The card hands its
 *  renderer a new text object on each of its renders, so the body is made again only when the
 *  words, their reading or the name change, or the engine that reads a text with no reading
 *  loads: a body made from a reading holds a new copy of it (`tree`), which paints the text again
 *  and replaces the nodes a reader has scrolled, selected or focused in. */
export function useTextBelowHeading(
  { markdown, tree }: DecisionText,
  name: string | undefined
): DecisionText {
  const engine = useLoadedMarkdownEngine();
  // biome-ignore lint/correctness/useExhaustiveDependencies: the engine's load is a trigger; `blocksBelowHeading` reads the loaded engine itself
  return useMemo(() => textBelowHeading({ markdown, tree }, name), [engine, markdown, tree, name]);
}
