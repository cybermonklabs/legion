import { type ControlSize, controlPadding } from "../components/control-names";

export function drawnSize(control: Element): ControlSize | "a size of its own" {
  const drawn = control.className.split(/\s+/);
  const sizes: ControlSize[] = ["compact", "comfortable"];
  return (
    sizes.find((size) => controlPadding[size].split(" ").every((name) => drawn.includes(name))) ??
    "a size of its own"
  );
}

export const SIZE_CSS =
  ".min-h-11{min-height:2.75rem}.min-w-11{min-width:2.75rem}.p-1{padding:0.25rem}" +
  ".px-2{padding-left:0.5rem;padding-right:0.5rem}.px-3{padding-left:0.75rem;padding-right:0.75rem}" +
  ".px-4{padding-left:1rem;padding-right:1rem}.py-1{padding-top:0.25rem;padding-bottom:0.25rem}" +
  ".py-2{padding-top:0.5rem;padding-bottom:0.5rem}";

export const MOUSE_CSS = String.raw`.md\:min-h-8{min-height:2rem}.md\:min-w-8{min-width:2rem}`;

export interface DrawnSize {
  readonly minHeight: string;
  readonly minWidth: string;
  readonly padding: string;
}

export function sizeUnder(element: Element, css: string): DrawnSize {
  const sheet = document.createElement("style");
  sheet.textContent = css;
  document.head.appendChild(sheet);
  try {
    const style = getComputedStyle(element);
    return {
      minHeight: style.minHeight,
      minWidth: style.minWidth,
      padding: [style.paddingTop, style.paddingRight, style.paddingBottom, style.paddingLeft].join(
        " "
      ),
    };
  } finally {
    sheet.remove();
  }
}
