import { FIELD_LABEL, FIELD_STACK, INPUT_FRAME, INPUT_LOOK } from "../ui/field-look";

export interface DomFieldOptions {
  readonly label: string;
  readonly type?: "text" | "search" | "email" | "url" | "number" | "date" | "password";
  readonly inputMode?: "text" | "search" | "email" | "url" | "numeric" | "decimal" | "tel";
  readonly autocomplete?: string;
  readonly required?: boolean;
}

export interface DomField {
  readonly root: HTMLDivElement;
  readonly label: HTMLLabelElement;
  readonly input: HTMLInputElement;
}

let fields = 0;

export function createField(doc: Document, options: DomFieldOptions): DomField {
  fields += 1;
  const id = `design-field-${fields}`;
  const root = doc.createElement("div");
  root.className = FIELD_STACK;
  const label = doc.createElement("label");
  label.className = FIELD_LABEL;
  label.htmlFor = id;
  label.textContent = options.label;
  const frame = doc.createElement("span");
  frame.className = INPUT_FRAME;
  const input = doc.createElement("input");
  if (options.inputMode !== undefined) input.inputMode = options.inputMode;
  if (options.autocomplete !== undefined) input.setAttribute("autocomplete", options.autocomplete);
  if (options.required) input.required = true;
  input.className = INPUT_LOOK;
  input.id = id;
  input.type = options.type ?? "text";
  frame.addEventListener("mousedown", (event) => {
    if (event.target === input) return;
    event.preventDefault();
    input.focus();
  });
  frame.append(input);
  root.append(label, frame);
  return { root, label, input };
}

export function createFileInput(
  doc: Document,
  options: { readonly accept: string }
): HTMLInputElement {
  const input = doc.createElement("input");
  input.type = "file";
  input.accept = options.accept;
  input.hidden = true;
  return input;
}
