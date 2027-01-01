import type { TextRange } from "@legion/proof-editor/textarea-history";

export type TextareaEdit = "made" | "refused" | "unavailable";

export function refusesTyping(field: HTMLTextAreaElement): boolean {
  return field.disabled || field.readOnly || field.closest('[aria-disabled="true"]') !== null;
}

export function selectionOf(field: HTMLTextAreaElement): TextRange {
  const { length } = field.value;
  const start = Math.min(field.selectionStart, length);
  const end = Math.min(field.selectionEnd, length);
  const direction = field.selectionDirection;
  return direction !== "none" && start < end ? { direction, end, start } : { end, start };
}

export function takeNormalized(
  field: HTMLTextAreaElement,
  normalize: (text: string) => string
): string {
  const { value } = field;
  const text = normalize(value);
  if (text === value) return text;
  const { direction, end, start } = selectionOf(field);
  const [from, to] = [start, end].map((offset) => normalize(value.slice(0, offset)).length);
  field.value = text;
  field.setSelectionRange(from, to, direction);
  return text;
}

interface NativeEdit {
  readonly found: TextRange;
  readonly settled?: TextRange;
}

let nativeEdit: (NativeEdit & { readonly field: HTMLTextAreaElement }) | undefined;

export function nativeEditOf(field: HTMLTextAreaElement): NativeEdit | undefined {
  return nativeEdit?.field === field ? nativeEdit : undefined;
}

function insertTextCommand(
  field: HTMLTextAreaElement,
  found: TextRange,
  text: string,
  settled?: TextRange
): boolean {
  const outer = nativeEdit;
  nativeEdit = { field, found, settled };
  try {
    return field.ownerDocument.execCommand("insertText", false, text);
  } finally {
    nativeEdit = outer;
  }
}

interface HostEdit {
  readonly edit: (text: string) => string;
  readonly found: TextRange;
  readonly order: number;
}

const hostEdits = new WeakMap<HTMLTextAreaElement, HostEdit[]>();

let hostEditOrder = 0;

export function markHostEdit(
  field: HTMLTextAreaElement | null,
  edit: (text: string) => string
): void {
  if (field === null) return;
  const note = { edit, found: selectionOf(field), order: ++hostEditOrder };
  const edits = hostEdits.get(field);
  if (edits === undefined) hostEdits.set(field, [note]);
  else edits.push(note);
}

export function forgetHostEdits(fields: Iterable<HTMLTextAreaElement>): void {
  for (const field of fields) hostEdits.delete(field);
}

export interface TakenHostEdits {
  readonly found: TextRange;
  readonly texts: readonly string[];
}

export function takeHostEdits(
  fields: Iterable<HTMLTextAreaElement>,
  text: string
): TakenHostEdits | undefined {
  const notes: HostEdit[] = [];
  for (const field of fields) {
    const edits = hostEdits.get(field);
    if (edits === undefined) continue;
    hostEdits.delete(field);
    notes.push(...edits);
  }
  notes.sort((left, right) => left.order - right.order);
  const [first] = notes;
  if (first === undefined) return undefined;
  const texts: string[] = [];
  let edited = text;
  for (const { edit } of notes) {
    edited = edit(edited);
    texts.push(edited);
  }
  return { found: first.found, texts };
}

export const HOST_WRITES_ATTRIBUTE = "data-host-writes";

export function replaceInTextarea(
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  settled?: TextRange
): TextareaEdit {
  if (field.closest(`[${HOST_WRITES_ATTRIBUTE}]`) !== null) {
    return refusesTyping(field) ? "refused" : "unavailable";
  }
  return replaceNatively(field, start, end, text, settled);
}

export function replaceNatively(
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  settled?: TextRange
): TextareaEdit {
  if (refusesTyping(field)) return "refused";
  const owner = field.ownerDocument;
  if (!field.isConnected || typeof owner.execCommand !== "function") return "unavailable";
  const found = selectionOf(field);
  const { selectionDirection, selectionEnd, selectionStart } = field;
  if (owner.activeElement !== field) field.focus({ preventScroll: true });
  if (owner.activeElement !== field) return "unavailable";
  const bound = field.getAttribute("maxlength");
  if (bound !== null) field.removeAttribute("maxlength");
  let made = false;
  try {
    field.setSelectionRange(start, end);
    made = insertTextCommand(field, found, text, settled);
  } finally {
    if (bound !== null) field.setAttribute("maxlength", bound);
  }
  if (!made) {
    field.setSelectionRange(selectionStart, selectionEnd, selectionDirection);
    return "unavailable";
  }
  if (settled !== undefined) {
    field.setSelectionRange(settled.start, settled.end, settled.direction ?? "none");
  }
  return "made";
}

export function spliceText(text: string, start: number, end: number, insert: string): string {
  return text.slice(0, start) + insert + text.slice(end);
}

export type TextareaEditor = (
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  settled?: TextRange
) => TextareaEdit;

export function replaceInTextareaOrNote(
  field: HTMLTextAreaElement | null,
  start: number,
  end: number,
  text: string,
  settled?: TextRange,
  edit: TextareaEditor = replaceInTextarea
): TextareaEdit {
  const made = field === null ? "unavailable" : edit(field, start, end, text, settled);
  if (made === "unavailable") {
    markHostEdit(field, (current) => spliceText(current, start, end, text));
  }
  return made;
}

export function replaceInTextareaByOwner(
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  commit: () => void
): TextareaEdit {
  const beforeInput = (event: Event) => event.stopImmediatePropagation();
  let committed = false;
  const input = (event: Event) => {
    event.stopImmediatePropagation();
    commit();
    committed = true;
  };
  field.addEventListener("beforeinput", beforeInput, true);
  field.addEventListener("input", input, true);
  try {
    const edit = replaceInTextarea(field, start, end, text);
    if (edit !== "made") return edit;
    if (!committed) commit();
    const value = field.value;
    field.value = value;
    return "made";
  } finally {
    field.removeEventListener("beforeinput", beforeInput, true);
    field.removeEventListener("input", input, true);
  }
}

function takesFocusedAppend(
  field: HTMLTextAreaElement | null,
  current: string,
  next: string
): field is HTMLTextAreaElement {
  return (
    field?.isConnected === true &&
    field.ownerDocument.activeElement === field &&
    field.ownerDocument.hasFocus() &&
    field.ownerDocument.visibilityState !== "hidden" &&
    !refusesTyping(field) &&
    field.closest('[hidden], [inert], [aria-hidden="true"]') === null &&
    field.getClientRects().length > 0 &&
    field.ownerDocument.defaultView?.getComputedStyle(field).visibility === "visible" &&
    field.value === current.replace(/\r\n?/g, "\n") &&
    next.startsWith(current)
  );
}

export function appendInFocusedTextarea(
  field: HTMLTextAreaElement | null,
  current: string,
  next: string,
  commit: () => void
): boolean {
  if (!takesFocusedAppend(field, current, next)) return false;
  const end = field.value.length;
  return replaceInTextareaByOwner(field, end, end, next.slice(current.length), commit) === "made";
}

export function appendToDraft(draft: string, text: string): string {
  return `${draft}${draft.length === 0 || /\s$/.test(draft) ? "" : " "}${text}`;
}

export function appendUploadText(
  field: HTMLTextAreaElement | null,
  draft: string,
  text: string,
  write: () => void
): void {
  if (appendInFocusedTextarea(field, draft, appendToDraft(draft, text), write)) return;
  markHostEdit(field, (current) => appendToDraft(current, text));
  write();
}

export function appendAsTypedInFocusedTextarea(
  field: HTMLTextAreaElement | null,
  current: string,
  next: string
): boolean {
  if (!takesFocusedAppend(field, current, next)) return false;
  const end = field.value.length;
  return replaceInTextarea(field, end, end, next.slice(current.length)) === "made";
}

const TEXT_LAYOUT = [
  "fontFamily",
  "fontSize",
  "fontStyle",
  "fontWeight",
  "letterSpacing",
  "lineHeight",
  "overflowWrap",
  "paddingTop",
  "tabSize",
  "textIndent",
  "textTransform",
  "whiteSpace",
  "wordBreak",
  "wordSpacing",
] as const;

export function caretLine(
  node: HTMLTextAreaElement
): { readonly bottom: number; readonly top: number } | undefined {
  const page = node.ownerDocument;
  const layout = page.defaultView?.getComputedStyle(node);
  if (layout === undefined) return undefined;
  const caret = node.selectionDirection === "backward" ? node.selectionStart : node.selectionEnd;
  const mirror = page.createElement("div");
  for (const property of TEXT_LAYOUT) mirror.style[property] = layout[property];
  const sides = Number.parseFloat(layout.paddingLeft) + Number.parseFloat(layout.paddingRight);
  mirror.style.boxSizing = "content-box";
  mirror.style.left = "-10000px";
  mirror.style.position = "absolute";
  mirror.style.top = "0";
  mirror.style.visibility = "hidden";
  mirror.style.width = `${Math.max(0, node.clientWidth - sides)}px`;
  mirror.textContent = node.value.slice(0, caret);
  const mark = page.createElement("span");
  mark.style.display = "inline-block";
  mark.style.height = "1lh";
  mark.style.verticalAlign = "top";
  mark.style.width = "0";
  mirror.append(mark);
  page.body.append(mirror);
  const top = mark.offsetTop;
  const bottom = top + mark.offsetHeight;
  mirror.remove();
  return { bottom, top };
}

export function revealCaret(node: HTMLTextAreaElement): void {
  if (node.scrollHeight <= node.clientHeight) return;
  const line = caretLine(node);
  if (line === undefined) return;
  const { bottom, top } = line;
  const scroll = top < node.scrollTop ? top : Math.max(node.scrollTop, bottom - node.clientHeight);
  if (scroll !== node.scrollTop) node.scrollTop = scroll;
}
