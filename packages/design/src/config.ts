import type { RefObject } from "react";

import type { KeyBinding } from "./shell/keymap";

/** Application values read by the shared controls, installed before the first render. */
export interface DesignConfig {
  readonly actionBounds: { readonly sendMs: number; readonly requestMs: number };
  readonly searchMaxLength: number | null;
  readonly hoverCard?: {
    readonly contains: (target: EventTarget | null) => boolean;
    readonly openedIn: (row: Element) => boolean;
  };
  /** The keys an app's selected words' bar binds on its page (Dispatch's Quote reply `q` and
   *  Define `d`), which the innermost open dialog registers in its own scope for the words
   *  selected inside it (`components/Dialog.tsx`). Without it, a dialog registers none. */
  readonly selectionKeys?: () => readonly KeyBinding[];
  /** The app's folds of a document's blocks: the element whose box stands for an element they
   *  hide (`anchor`), and the attribute they put on each block they hide. The reader's place is
   *  read and kept outside them (`shell/readers-place.ts`). Without it, nothing is folded. */
  readonly folds?: {
    readonly anchor: (element: Element) => Element;
    readonly hiddenAttribute: string;
  };
  /** The app's naming of a box that scrolls, a React hook: `TableShell` calls it on its own box,
   *  `enabled` while the box holds no control, so a box that keeps the browser's own Tab stop
   *  carries a name while its content runs past it. Without it, that box stays unnamed. */
  readonly useNamedScrollers?: (box: RefObject<HTMLElement | null>, enabled: boolean) => void;
}

export class DesignNotConfigured extends Error {
  constructor() {
    super("Call configureDesign before using the shared controls.");
    this.name = "DesignNotConfigured";
  }
}

let config: DesignConfig | undefined;

/** Installs the application's bounds and its optional hover-card predicates, selection keys,
 *  folds and scroller naming in this realm. */
export function configureDesign(value: DesignConfig): void {
  config = value;
}

export function designConfig(): DesignConfig {
  if (config === undefined) throw new DesignNotConfigured();
  return config;
}
