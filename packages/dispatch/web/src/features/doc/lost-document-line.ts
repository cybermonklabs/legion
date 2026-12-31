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

let region: HTMLElement | undefined;

export function drawLostDocumentLine(): void {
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
  const words = lost ? wordsOf(pageStillDraws() ? "coming back" : "closed") : "";
  if (region.textContent === words) return;
  const line = document.createElement("p");
  line.textContent = words;
  region.replaceChildren(...(lost ? [line] : []));
}
