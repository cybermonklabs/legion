import type { ReactNode, RefObject } from "react";

import type { SplitButtonItem } from "../SplitButton";
import { ActionMenuBaseUi } from "./base-ui/action-menu";
import { ActionMenuMantine } from "./mantine/action-menu";
import { ActionMenuRadix } from "./radix/action-menu";
import { ActionMenuReactAria } from "./react-aria/action-menu";

/** The ask card's **More actions** menu as `SplitButton` hands it to a library's menu. */
export interface ActionMenuProps {
  /** The chevron's glyph. */
  readonly children: ReactNode;
  /** The menu's items, each group under a rule from the one before; no group is empty. */
  readonly groups: readonly (readonly SplitButtonItem[])[];
  /** Each item's classes, without the library's mark of the row the keys are on. */
  readonly itemClassName: string;
  /** The classes of each item's key. */
  readonly keyClassName: string;
  readonly onOpenChange: (open: boolean) => void;
  /** Runs an item that can run: the focus back on the chevron, the menu closed, the item run
   *  (`SplitButton`'s `run`). */
  readonly onRun: (item: SplitButtonItem) => void;
  readonly open: boolean;
  /** The menu's box, without a layer. */
  readonly popupClassName: string;
  /** The rule between two groups. */
  readonly ruleClassName: string;
  readonly triggerClassName: string;
  /** The chevron, which the card's keys and a run hand the focus back to. */
  readonly triggerRef: RefObject<HTMLButtonElement | null>;
  readonly triggerTitle?: string;
  /** The mark of the words of each item's label (`SplitButton`'s `wordsMark`). */
  readonly wordsMark?: Readonly<Record<string, string>>;
}

/**
 * The ask card's **More actions** menu on the build's foundation (`foundation.ts`), or undefined
 * on today's components, where `SplitButton` draws its own chevron and `AnchoredPanel` menu.
 */
export const FoundationActionMenu: ((props: ActionMenuProps) => ReactNode) | undefined =
  import.meta.env.VITE_FOUNDATION === "radix"
    ? ActionMenuRadix
    : import.meta.env.VITE_FOUNDATION === "base-ui"
      ? ActionMenuBaseUi
      : import.meta.env.VITE_FOUNDATION === "react-aria"
        ? ActionMenuReactAria
        : import.meta.env.VITE_FOUNDATION === "mantine"
          ? ActionMenuMantine
          : undefined;
