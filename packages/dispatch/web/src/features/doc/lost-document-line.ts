import { NOTICE_LAYER } from "@legion/design/ui";

import { borderStrong, surfaceBg, textSecondaryOnSurface } from "../../theme/shell-classes";
import { DOCUMENT_PLACE, HELD_KEYS_LINE, heldKeysNow, onHeldKeys } from "../shell/typing-hold";
import { wordsOf } from "./HeldKeysLine";

const LOOK = `fixed inset-x-2 top-2 ${NOTICE_LAYER} mx-auto w-fit max-w-md rounded-lg border p-3 text-sm shadow-lg ${surfaceBg} ${borderStrong} ${textSecondaryOnSurface}`;

let region: HTMLElement | undefined;

/** Shows the line of a hold at the head of the page where its document has left the page whole, and
 *  its own line with it. The region outlives every document, because a screen reader reads out only
 *  what changes in a region that it already knows. */
export function drawLostDocumentLine(): void {
  if (region === undefined) {
    region = document.createElement("div");
    region.setAttribute("aria-atomic", "true");
    region.setAttribute("aria-live", "polite");
    onHeldKeys(drawLostDocumentLine);
  }
  if (!region.isConnected) document.body.append(region);
  const held = heldKeysNow();
  const lost =
    held !== undefined &&
    document.querySelector(`[${DOCUMENT_PLACE}="${CSS.escape(held.document)}"]`) === null;
  region.className = lost ? LOOK : "sr-only";
  region.toggleAttribute(HELD_KEYS_LINE, lost);
  if (lost) region.setAttribute("role", "status");
  else region.removeAttribute("role");
  const words = document.createElement("p");
  words.textContent = wordsOf("closed");
  region.replaceChildren(...(lost ? [words] : []));
}
