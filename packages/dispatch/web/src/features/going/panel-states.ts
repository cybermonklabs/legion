export type PanelPlace = "closed" | "over" | "side";

export type PanelEvent =
  | { readonly kind: "mod_k" }
  | { readonly kind: "mod_shift_k" }
  | { readonly kind: "keep_at_side" }
  | { readonly kind: "esc_full" }
  | { readonly kind: "esc_empty"; readonly working: boolean }
  | { readonly kind: "navigation" }
  | { readonly kind: "page_click" };

export interface PanelTransition {
  readonly place: PanelPlace;
  readonly stopRun?: true;
  readonly context?: true;
}

export interface PanelKeys {
  readonly sideByModK: boolean;
}

const PANEL_KEYS: PanelKeys = { sideByModK: false };

/** Firefox keeps Ctrl-Shift-K for its Web Console. */
export const BROWSER_PANEL_KEYS: PanelKeys = {
  sideByModK: typeof navigator !== "undefined" && /Firefox\//u.test(navigator.userAgent),
};

/** The next place and any action the shell should take. This does not move or stop a run. */
export function panelNext(
  place: PanelPlace,
  event: PanelEvent,
  keys: PanelKeys = PANEL_KEYS
): PanelTransition {
  switch (place) {
    case "closed":
      if (event.kind === "mod_k") return { place: "over" };
      if (event.kind === "mod_shift_k") return { place: "side" };
      break;
    case "over":
      switch (event.kind) {
        case "mod_k":
          return { place: keys.sideByModK ? "side" : "closed" };
        case "mod_shift_k":
        case "keep_at_side":
          return { place: "side" };
        case "esc_empty":
          return event.working ? { place, stopRun: true } : { place: "closed" };
        case "esc_full":
        case "navigation":
        case "page_click":
          return { place: "closed" };
      }
      break;
    case "side":
      if (event.kind === "mod_k") return { place: "over" };
      if (event.kind === "mod_shift_k") return { place: "closed" };
      if (event.kind === "esc_empty" && event.working) return { place, stopRun: true };
      if (event.kind === "page_click") return { context: true, place };
      break;
  }
  return { place };
}
