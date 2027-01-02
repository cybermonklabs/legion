import { inputMethodKey } from "../../hooks/inputMethodKey";
import { LINK_COPY_KEY } from "../../hooks/keymap-catalogue";
import { copyText } from "../../lib/clipboard";
import { linkAddress } from "./link-address";

export function copyFocusedLink(event: KeyboardEvent): boolean {
  if (
    event.defaultPrevented ||
    inputMethodKey(event) ||
    event.key !== LINK_COPY_KEY ||
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    event.shiftKey
  ) {
    return false;
  }
  const link = document.activeElement;
  if (
    !(link instanceof HTMLElement) ||
    link.isContentEditable ||
    !link.matches("a[href], [role='link']")
  ) {
    return false;
  }
  const address = linkAddress(link);
  if (address === undefined) return false;
  event.preventDefault();
  if (!event.repeat) void copyText(address);
  return true;
}
