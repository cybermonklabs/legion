/** The attribute that marks the temporary text box `copyText`'s fallback copies through. The box
 *  takes the focus and leaves the page, which drops the focus to the body, and a copy control
 *  tells that loss, its copy's own, from any other by this mark (`CopyButton`). */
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
  textarea.select();

  try {
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    textarea.remove();
  }
}
