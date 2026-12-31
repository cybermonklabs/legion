import { NOTICE_LAYER } from "@legion/design/ui";

import { borderStrong, surfaceBg, textSecondaryOnSurface } from "../../theme/shell-classes";
import {
  DOCUMENT_PLACE,
  HELD_KEYS_LINE,
  held,
  heldKeysNow,
  onHeldKeys,
  pageStillDraws,
  shownPlaceOf,
} from "../shell/typing-hold";
import { wordsOf } from "./HeldKeysLine";

const LOOK = `fixed inset-x-2 top-2 ${NOTICE_LAYER} mx-auto w-fit max-w-md rounded-lg border p-3 text-sm shadow-lg ${surfaceBg} ${borderStrong} ${textSecondaryOnSurface}`;

const LOOK_AGAIN_MS = 500;

let region: HTMLElement | undefined;
let again: ReturnType<typeof setTimeout> | undefined;

/** Shows the line of a hold at the head of the page where its document has left the page whole, and
 *  its own line with it. The region stands before that, while a document or a hold does, because a
 *  screen reader reads out only what changes in a region that it already knows. */
export function drawLostDocumentLine(): void {
  clearTimeout(again);
  if (region === undefined) {
    region = document.createElement("div");
    region.setAttribute("aria-atomic", "true");
    region.setAttribute("aria-live", "polite");
    onHeldKeys(drawLostDocumentLine);
  }
  if (!held() && document.querySelector(`[${DOCUMENT_PLACE}]`) === null) {
    region.remove();
    return;
  }
  if (!region.isConnected) document.body.append(region);
  const keys = heldKeysNow();
  const lost = keys !== undefined && shownPlaceOf(keys.document) === undefined;
  region.className = lost ? LOOK : "sr-only";
  region.toggleAttribute(HELD_KEYS_LINE, lost);
  if (lost) region.setAttribute("role", "status");
  else region.removeAttribute("role");
  const draws = pageStillDraws();
  const words = lost ? wordsOf(draws ? "coming back" : "closed") : "";
  if (lost && draws) again = setTimeout(drawLostDocumentLine, LOOK_AGAIN_MS);
  if (region.textContent === words) return;
  const line = document.createElement("p");
  line.textContent = words;
  region.replaceChildren(...(lost ? [line] : []));
}
