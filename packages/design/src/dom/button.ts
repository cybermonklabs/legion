import {
  buttonLook,
  type SquareButtonVariant,
  type StandardButtonVariant,
} from "../ui/button-look";
import { DOT_STROKE, ICONS, type IconName, SOLID_ICONS } from "../ui/icons";

const SVG = "http://www.w3.org/2000/svg";

const OWN_LOOK = {
  "selection-bar":
    "cursor-pointer border-none bg-transparent px-1.5 py-0.5 text-(length:--text-xs) hover:rounded-full hover:bg-white/12 in-data-[touch=true]:min-h-11 in-data-[touch=true]:min-w-11 in-data-[touch=true]:px-3.5 in-data-[touch=true]:py-0 in-data-[touch=true]:text-(length:--text-sm)",
  "outline-handle":
    "inline-flex cursor-pointer items-center justify-center rounded-sm border-none bg-transparent p-0 text-text-muted hover:bg-surface-hover hover:outline-2 hover:-outline-offset-2 hover:outline-current focus-visible:bg-surface-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-current [&[draggable=true]]:cursor-grab [&>svg]:hidden [&:not([aria-expanded])>[data-icon=grip]]:block [&[aria-expanded=true]>[data-icon=chevron-down]]:block [&[aria-expanded=false]>[data-icon=chevron-right]]:block",
} as const;

const OUTLINE_SIGNS = [
  "grip",
  "chevron-down",
  "chevron-right",
] as const satisfies readonly IconName[];

interface DomButtonType {
  readonly type?: "button" | "submit";
}

export type DomButtonOptions = DomButtonType &
  (
    | {
        readonly look?: StandardButtonVariant;
        readonly label: string;
        readonly icon?: IconName;
        readonly name?: never;
      }
    | {
        readonly look?: SquareButtonVariant;
        readonly label?: never;
        readonly icon: IconName;
        readonly name: string;
      }
    | {
        readonly look: "selection-bar";
        readonly label: string;
        readonly icon?: never;
        readonly name?: never;
      }
    | {
        readonly look: "outline-handle";
        readonly label?: never;
        readonly icon?: never;
        readonly name?: never;
      }
  );

function createIcon(doc: Document, name: IconName): SVGSVGElement {
  const svg = doc.createElementNS(SVG, "svg");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", "size-4 shrink-0");
  svg.setAttribute("data-icon", name);
  const solid = SOLID_ICONS.has(name);
  svg.setAttribute("fill", solid ? "currentColor" : "none");
  svg.setAttribute("stroke", solid ? "none" : "currentColor");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("stroke-width", String(DOT_STROKE[name] ?? 1.5));
  svg.setAttribute("viewBox", "0 0 16 16");
  for (const d of ICONS[name]) {
    const path = doc.createElementNS(SVG, "path");
    path.setAttribute("d", d);
    svg.append(path);
  }
  return svg;
}

export function createButton(doc: Document, options: DomButtonOptions): HTMLButtonElement {
  const { label, name, icon, type = "button" } = options;
  const look = options.look ?? (label === undefined ? "ghost" : "secondary");
  const button = doc.createElement("button");
  if (name !== undefined) button.setAttribute("aria-label", name);
  if (look === "selection-bar" || look === "outline-handle") {
    button.className = OWN_LOOK[look];
  } else {
    button.className = buttonLook(look, label === undefined);
    button.setAttribute("data-design-focus", "");
  }
  button.type = type;
  button.addEventListener("keydown", (event) => {
    if (event.repeat && event.key === "Enter") event.preventDefault();
  });
  if (icon !== undefined) button.append(createIcon(doc, icon));
  if (look === "outline-handle") {
    for (const sign of OUTLINE_SIGNS) button.append(createIcon(doc, sign));
  }
  if (label !== undefined) button.append(label);
  return button;
}
