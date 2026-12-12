/** The attribute that marks the temporary text box `copyText`'s fallback copies through. The box
 *  takes the focus, and as the box leaves the page the fallback gives the focus back to the
 *  element that had it; it leaves the focus on the body where the focus was on the body or on an
 *  element that has left the page. A copy control tells these moves, its copy's own, from any
 *  other by this mark (`CopyButton`). */
export const COPY_FALLBACK_ATTRIBUTE = "data-copy-fallback";

export async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard !== undefined) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fall through to the legacy path, which also works on non-secure origins.
    }
  }

  const textarea = document.createElement("textarea");
  textarea.value = text;
  textarea.setAttribute("readonly", "");
  textarea.setAttribute(COPY_FALLBACK_ATTRIBUTE, "");
  textarea.style.left = "-9999px";
  textarea.style.position = "fixed";
  textarea.style.top = "0";
  document.body.append(textarea);
  // Chromium's `select()` moves the focus into the box, and the box's removal leaves it on the
  // body, so the focus is given back to the element that had it before the copy.
  const focused = document.activeElement;
  textarea.select();

  try {
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    textarea.remove();
    if (focused instanceof HTMLElement && focused !== document.body && focused.isConnected) {
      focused.focus({ preventScroll: true });
    }
  }
}
