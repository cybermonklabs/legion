import {
  FIELD_ERROR_INPUT_CLASS,
  FIELD_ERROR_TEXT_CLASS,
  FIELD_INPUT_CLASS,
  FIELD_LABEL_CLASS,
} from "../components/recipes";

export interface DomFieldOptions {
  id?: string;
  label?: string;
  type?: "text" | "url" | "search";
  placeholder?: string;
  value?: string;
  ariaLabel?: string;
  className?: string;
}

export interface DomFieldParts {
  root: HTMLDivElement;
  label?: HTMLLabelElement;
  input: HTMLInputElement;
  error: HTMLParagraphElement;
  setError(message: string | null): void;
}

let nextFieldId = 0;

/** Groups the label, edit box and its current error in that order. */
export function createField(doc: Document, options: DomFieldOptions): DomFieldParts {
  const root = doc.createElement("div");
  const own = "flex min-w-0 flex-col gap-1";
  root.className = options.className ? `${own} ${options.className}` : own;
  const input = doc.createElement("input");
  input.id = options.id ?? `design-field-${++nextFieldId}`;
  input.type = options.type ?? "text";
  input.className = FIELD_INPUT_CLASS;
  if (options.placeholder !== undefined) input.placeholder = options.placeholder;
  if (options.value !== undefined) input.value = options.value;
  if (options.ariaLabel !== undefined) input.setAttribute("aria-label", options.ariaLabel);
  const label = options.label === undefined ? undefined : doc.createElement("label");
  if (label) {
    label.htmlFor = input.id;
    label.textContent = options.label ?? "";
    label.className = FIELD_LABEL_CLASS;
    root.append(label);
  }
  const error = doc.createElement("p");
  error.id = `${input.id}-error`;
  error.className = FIELD_ERROR_TEXT_CLASS;
  error.hidden = true;
  input.setAttribute("aria-invalid", "false");
  root.append(input, error);
  return {
    root,
    label,
    input,
    error,
    setError(message) {
      const invalid = message !== null && message !== "";
      error.textContent = message ?? "";
      error.hidden = !invalid;
      input.setAttribute("aria-invalid", String(invalid));
      // Replace the resting boundary: two border colours must never coexist.
      if (invalid) input.classList.replace("border-border-strong", FIELD_ERROR_INPUT_CLASS);
      else input.classList.replace(FIELD_ERROR_INPUT_CLASS, "border-border-strong");
      if (invalid) input.setAttribute("aria-describedby", error.id);
      else input.removeAttribute("aria-describedby");
    },
  };
}
