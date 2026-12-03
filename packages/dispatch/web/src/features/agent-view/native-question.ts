import { AGENT_STREAM_LIMITS } from "@legion/contracts";

const HIDDEN = "[hidden], [aria-hidden='true' i], [style]";
const NON_ANSWER_INPUTS: Record<string, true> = {
  button: true,
  file: true,
  hidden: true,
  image: true,
  reset: true,
  submit: true,
};
const BLOCKS =
  "address, article, aside, blockquote, br, caption, dd, details, div, dl, dt, fieldset, " +
  "figcaption, figure, footer, h1, h2, h3, h4, h5, h6, header, hr, label, legend, li, main, nav, " +
  "ol, optgroup, option, p, pre, section, select, summary, table, tbody, td, tfoot, th, thead, tr, ul";
const INLINE =
  "a, abbr, b, cite, code, del, em, i, ins, kbd, mark, q, s, samp, small, span, strong, sub, sup, time, u, var";

/** Read the visible words of the native form, not the form's values or its controls. */
export function readNativeQuestion(argsText: string): string | undefined {
  if (argsText.length > AGENT_STREAM_LIMITS.toolChars) return undefined;
  let args: unknown;
  try {
    args = JSON.parse(argsText);
  } catch {
    return undefined;
  }
  if (typeof args !== "object" || args === null || !("html" in args)) return undefined;
  const { html } = args;
  if (typeof html !== "string") return undefined;

  // Template contents are inert. Never attach the template or copy its nodes into the page.
  const template = document.createElement("template");
  template.innerHTML = html;
  const form = template.content.querySelector("form");
  // The parser repairs an open form in an incomplete snapshot. Do not preview it as ready.
  if (form !== null) {
    // A control's name can shadow a method on the form itself.
    if (
      !(form instanceof HTMLFormElement) ||
      !/<\/form\s*>/i.test(html) ||
      Element.prototype.closest.call(form, HIDDEN) !== null
    ) {
      return undefined;
    }
  }

  const walker = document.createTreeWalker(
    form ?? template.content,
    NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT
  );
  const blocks: string[] = [];
  let text = "";
  let hasField = false;

  function flush(preformatted: boolean): void {
    const block = preformatted ? text.trimEnd() : text.replace(/\s+/g, " ").trim();
    if (block !== "") blocks.push(block);
    text = "";
  }

  function readChildren(preformatted: boolean): void {
    if (walker.firstChild() === null) return;
    do {
      const node = walker.currentNode;
      if (node instanceof Text) {
        text += node.data;
        continue;
      }
      if (
        !(node instanceof HTMLElement) ||
        node instanceof HTMLFormElement ||
        node.matches(HIDDEN)
      ) {
        continue;
      }
      if (node instanceof HTMLInputElement || node instanceof HTMLTextAreaElement) {
        hasField ||= node.name.trim() !== "" && !Object.hasOwn(NON_ANSWER_INPUTS, node.type);
        continue;
      }
      if (node instanceof HTMLSelectElement) {
        hasField ||= node.name.trim() !== "" && node.options.length > 0;
      }
      const tag = node.localName;
      const separate = node.matches(BLOCKS);
      if (!separate && !node.matches(INLINE)) continue;
      if (separate) flush(preformatted);
      const preserve = preformatted || tag === "pre";
      readChildren(preserve);
      if (separate) flush(preserve);
    } while (walker.nextSibling() !== null);
    walker.parentNode();
  }

  readChildren(false);
  flush(false);
  return hasField && blocks.length > 0 ? blocks.join("\n") : undefined;
}
