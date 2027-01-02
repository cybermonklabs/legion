import { abortOnReaderAct, claimUnacted } from "../components/reader-acts";

export const COPY_FALLBACK_ATTRIBUTE = "data-copy-fallback";

export async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard !== undefined) {
    const acted = abortOnReaderAct();
    try {
      await navigator.clipboard.writeText(text);
      acted.abort();
      return true;
    } catch {}
    if (!claimUnacted(acted)) return false;
  }

  const giveBack = keepFocusAndSelection();
  // biome-ignore lint/plugin/native-control: an off-screen textarea that holds the text execCommand copies, never a control on the page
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
