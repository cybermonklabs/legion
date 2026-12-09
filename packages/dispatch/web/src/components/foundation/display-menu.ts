import type { ReactNode } from "react";

import { DisplayMenu, type DisplayMenuProps } from "../DisplayMenu";
import { DisplayMenuBaseUi } from "./base-ui/display-menu";
import { DisplayMenuMantine } from "./mantine/display-menu";
import { DisplayMenuRadix } from "./radix/display-menu";
import { DisplayMenuReactAria } from "./react-aria/display-menu";

/**
 * The display menu (`DisplayMenu`'s props: sections of radio choices under a trigger) on the
 * build's foundation (`foundation.ts`): the Inbox's **View**, wherever the control bar draws a
 * page's display menu in its own place (`ControlRow`).
 */
export const FoundationDisplayMenu: (props: DisplayMenuProps) => ReactNode =
  import.meta.env.VITE_FOUNDATION === "radix"
    ? DisplayMenuRadix
    : import.meta.env.VITE_FOUNDATION === "base-ui"
      ? DisplayMenuBaseUi
      : import.meta.env.VITE_FOUNDATION === "react-aria"
        ? DisplayMenuReactAria
        : import.meta.env.VITE_FOUNDATION === "mantine"
          ? DisplayMenuMantine
          : DisplayMenu;
