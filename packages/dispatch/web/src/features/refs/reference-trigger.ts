// In a module of its own, away from the card that reads the attribute (`RefPreview.tsx`'s, drawn
// by the shell's `RefPreviewHost`), so that a link can name its target without importing the card.
import { buildDispatchReference, type DispatchReferenceRoute } from "./routes";

/** The attribute a React-rendered link spreads to become a hover-card trigger; the Markdown and
 * Proof surfaces carry the same attributes on the anchors they render themselves. */
export function referenceTriggerProps(route: DispatchReferenceRoute): {
  "data-dispatch-ref": string;
} {
  return { "data-dispatch-ref": buildDispatchReference(route) };
}
