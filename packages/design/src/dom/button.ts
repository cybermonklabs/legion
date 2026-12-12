import { type ButtonVariant, buttonClassName } from "../components/recipes";

export interface DomButtonOptions {
  variant?: ButtonVariant;
  label?: string;
  ariaLabel?: string;
  iconOnly?: boolean;
  tabIndex?: number;
  keepFocus?: boolean;
  held?: boolean;
  pressed?: boolean;
  haspopup?: "menu" | "listbox" | "dialog";
  expanded?: boolean;
  className?: string;
  controlName?: string;
  dataset?: Record<string, string>;
  onClick?: (event: MouseEvent) => void;
}

/** Cancels both press defaults without stopping the editor's event listeners. */
export function keepEditorFocus(button: HTMLButtonElement): void {
  const keep = (event: Event) => event.preventDefault();
  button.addEventListener("pointerdown", keep);
  button.addEventListener("mousedown", keep);
}

export function createButton(doc: Document, options: DomButtonOptions): HTMLButtonElement {
  if (options.iconOnly && !options.ariaLabel?.trim()) {
    throw new Error("An icon-only button requires ariaLabel.");
  }
  const button = doc.createElement("button");
  button.type = "button";
  button.className = buttonClassName(options);
  if (options.dataset) Object.assign(button.dataset, options.dataset);
  button.dataset.control = options.controlName ?? "button";
  if (options.label !== undefined) button.textContent = options.label;
  if (options.ariaLabel !== undefined) button.setAttribute("aria-label", options.ariaLabel);
  if (options.tabIndex !== undefined) button.tabIndex = options.tabIndex;
  if (options.held) button.setAttribute("aria-disabled", "true");
  if (options.pressed !== undefined) button.setAttribute("aria-pressed", String(options.pressed));
  if (options.haspopup !== undefined) button.setAttribute("aria-haspopup", options.haspopup);
  if (options.expanded !== undefined)
    button.setAttribute("aria-expanded", String(options.expanded));
  if (options.keepFocus) keepEditorFocus(button);
  if (options.onClick) {
    const onClick = options.onClick;
    button.addEventListener("click", (event) => {
      if (button.getAttribute("aria-disabled") === "true" || button.disabled) {
        event.preventDefault();
        return;
      }
      onClick(event);
    });
  }
  return button;
}
