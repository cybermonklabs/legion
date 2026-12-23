import { abortOnReaderAct, claimUnacted } from "../components/reader-acts";

/** The attribute that marks the temporary text box `copyText`'s fallback copies through. The box
 *  takes the focus, and as the box leaves the page the fallback gives the focus back to the
 *  element that had it; it leaves the focus on the body where the focus was on the body or on an
 *  element that has left the page. A copy control tells these moves, its copy's own, from any
 *  other by this mark (`CopyButton`). */
export const COPY_FALLBACK_ATTRIBUTE = "data-copy-fallback";

export async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard !== undefined) {
    // The clipboard answers after a wait, and the fallback below takes the page's selection and,
    // in a browser, the focus, and gives both back as it ends. A reader who acts in that wait
    // (`READER_ACTS`) - a press in a field, and words typed there - has put the focus and the
    // caret where they want them, so a refusal then copies nothing and says so, and the caller
    // offers the words to copy by hand. The fallback's taking and giving back would blur and
    // focus the reader's field again, which ends what its focus holds open - an edit, a picker, a
    // word being composed.
    const acted = abortOnReaderAct();
    try {
      await navigator.clipboard.writeText(text);
      acted.abort();
      return true;
    } catch {
      // Fall through to the legacy path, which also works on non-secure origins.
    }
    if (!claimUnacted(acted)) return false;
  }

  const giveBack = keepFocusAndSelection();
  // design-allow nativeControl: an off-screen textarea that holds the text execCommand copies, never a control on the page
  const textarea = document.createElement("textarea");
  textarea.value = text;
  textarea.setAttribute("readonly", "");
  textarea.setAttribute(COPY_FALLBACK_ATTRIBUTE, "");
  textarea.style.left = "-9999px";
  textarea.style.position = "fixed";
  textarea.style.top = "0";
  document.body.append(textarea);
  textarea.select();

  try {
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    textarea.remove();
    giveBack();
  }
}

/**
 * Reads where the focus and the page's selection are, and returns what puts them back there. The
 * selection goes back first: focusing a field moves the page's selection into it, so a selection
 * set after the focus would take the field's caret from it.
 */
function keepFocusAndSelection(): () => void {
  const focused = document.activeElement;
  const selection = window.getSelection();
  const ranges =
    selection === null
      ? []
      : Array.from({ length: selection.rangeCount }, (_, index) =>
          selection.getRangeAt(index).cloneRange()
        );
  return () => {
    if (
      selection !== null &&
      ranges.every((range) => range.startContainer.isConnected && range.endContainer.isConnected)
    ) {
      selection.removeAllRanges();
      for (const range of ranges) selection.addRange(range);
    }
    if (focused instanceof HTMLElement && focused !== document.body && focused.isConnected) {
      focused.focus({ preventScroll: true });
    }
  };
}
