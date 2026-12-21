import { AGENT_STREAM_LIMITS } from "@legion/contracts/agent-stream";
import type { AgentStreamQuestion, AgentStreamToolCallView } from "@legion/contracts/agent-stream-tools";

const NON_ANSWER_INPUTS: Record<string, true> = {
  button: true,
  file: true,
  hidden: true,
  image: true,
  reset: true,
  submit: true,
};
const TAG_KIND: Readonly<Record<string, "block" | "inline">> = {
  address: "block",
  article: "block",
  aside: "block",
  blockquote: "block",
  br: "block",
  caption: "block",
  dd: "block",
  details: "block",
  div: "block",
  dl: "block",
  dt: "block",
  fieldset: "block",
  figcaption: "block",
  figure: "block",
  footer: "block",
  h1: "block",
  h2: "block",
  h3: "block",
  h4: "block",
  h5: "block",
  h6: "block",
  header: "block",
  hr: "block",
  label: "block",
  legend: "block",
  li: "block",
  main: "block",
  nav: "block",
  ol: "block",
  optgroup: "block",
  option: "block",
  p: "block",
  pre: "block",
  section: "block",
  select: "block",
  summary: "block",
  table: "block",
  tbody: "block",
  td: "block",
  tfoot: "block",
  th: "block",
  thead: "block",
  tr: "block",
  ul: "block",
  a: "inline",
  abbr: "inline",
  b: "inline",
  cite: "inline",
  code: "inline",
  del: "inline",
  em: "inline",
  i: "inline",
  ins: "inline",
  kbd: "inline",
  mark: "inline",
  q: "inline",
  s: "inline",
  samp: "inline",
  small: "inline",
  span: "inline",
  strong: "inline",
  sub: "inline",
  sup: "inline",
  time: "inline",
  u: "inline",
  var: "inline",
};

/**
 * Read the native form's words, not its values or controls.
 * The terminal parser does not use style, hidden or aria-hidden attributes to decide what to draw.
 */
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
  if (form !== null && !(form instanceof HTMLFormElement)) return undefined;

  const root = form ?? template.content;
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT);
  let hasField = false;
  const blocks: string[] = [];
  let text = "";
  let labelTargets: Set<string> | undefined;

  function hasDetachedLabel(id: string): boolean {
    if (id === "") return false;
    if (labelTargets === undefined) {
      // A control's DOM labels list need not find labels in inert template contents.
      labelTargets = new Set();
      for (const label of template.content.querySelectorAll("label[for]")) {
        if (label instanceof HTMLLabelElement && Node.prototype.contains.call(root, label)) {
          labelTargets.add(label.htmlFor);
        }
      }
    }
    return labelTargets.has(id);
  }

  function flush(preformatted: boolean): void {
    const block = preformatted ? text.trimEnd() : text.replace(/\s+/g, " ").trim();
    if (block !== "") blocks.push(block);
    text = "";
  }

  function readChildren(preformatted: boolean, insideLabel: boolean): void {
    if (walker.firstChild() === null) return;
    do {
      const node = walker.currentNode;
      if (node instanceof Text) {
        text += node.data;
        continue;
      }
      if (!(node instanceof HTMLElement) || node instanceof HTMLFormElement) continue;
      if (insideLabel && node instanceof HTMLImageElement) {
        text += node.alt;
        continue;
      }
      const textField = node instanceof HTMLInputElement || node instanceof HTMLTextAreaElement;
      if (textField || node instanceof HTMLSelectElement) {
        const supported =
          node.name.trim() !== "" &&
          (textField ? !Object.hasOwn(NON_ANSWER_INPUTS, node.type) : node.options.length > 0);
        if (supported) {
          hasField = true;
          if (!insideLabel) {
            const label = node.getAttribute("aria-label") ?? node.getAttribute("title");
            if (label?.trim() && !hasDetachedLabel(node.id)) {
              flush(preformatted);
              text = label;
              flush(preformatted);
            }
          }
        }
        if (textField) continue;
      }
      const tag = node.localName;
      if (!Object.hasOwn(TAG_KIND, tag)) continue;
      const separate = TAG_KIND[tag] === "block";
      if (separate) flush(preformatted);
      const preserve = preformatted || tag === "pre";
      readChildren(preserve, insideLabel || tag === "label");
      if (separate) flush(preserve);
    } while (walker.nextSibling() !== null);
    walker.parentNode();
  }

  readChildren(false, false);
  flush(false);
  return hasField && blocks.length > 0 ? blocks.join("\n") : undefined;
}

/** A form's questions in its order, and how many more its publisher left out. */
export interface QuestionForm {
  readonly questions: readonly AgentStreamQuestion[];
  readonly omitted?: number;
}

/**
 * The form a call puts to the person: its `question` view, or, for an older Oh My Pi plugin's
 * `ask` call (`byName`, `AgentToolArtifact.question`), which sends no kind, the words its terminal
 * draws of the form in its arguments (`readNativeQuestion`), whose choices are among those words.
 */
export function callQuestions(call: {
  readonly argsText: string;
  readonly byName: boolean;
  readonly view: AgentStreamToolCallView | undefined;
}): QuestionForm | undefined {
  const { view } = call;
  if (view?.kind === "question") {
    const { more = [], omitted, question } = view;
    return { questions: [question, ...more], ...(omitted === undefined ? {} : { omitted }) };
  }
  if (!call.byName) return undefined;
  const words = readNativeQuestion(call.argsText);
  return words === undefined ? undefined : { questions: [{ choices: [], question: words }] };
}
