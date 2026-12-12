export interface DomCheckboxOptions {
  checked?: boolean;
  disabled?: boolean;
  ariaLabel?: string;
  className?: string;
}

/** Creates a native checkbox element for non-React DOM hosts (such as rendered markdown tasks). */
export function createCheckbox(doc: Document, options: DomCheckboxOptions = {}): HTMLInputElement {
  const input = doc.createElement("input");
  input.type = "checkbox";
  input.defaultChecked = Boolean(options.checked);
  input.disabled = Boolean(options.disabled);
  if (options.ariaLabel !== undefined) {
    input.setAttribute("aria-label", options.ariaLabel);
  }
  if (options.className !== undefined && options.className !== "") {
    input.className = options.className;
  }
  return input;
}
