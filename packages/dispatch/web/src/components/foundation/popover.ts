import type { ReactNode } from "react";

import { PopoverBaseUi } from "./base-ui/popover";
import { PopoverMantine } from "./mantine/popover";
import { PopoverRadix } from "./radix/popover";
import { PopoverReactAria } from "./react-aria/popover";
import { PopoverToday } from "./today/popover";

/** A button that opens a panel of content hung off it: the ask card's asker popover. */
export interface PopoverProps {
  readonly children: ReactNode;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  /** The panel's box. */
  readonly panelClassName: string;
  /** The panel's accessible name. */
  readonly panelLabel: string;
  /** What the trigger draws. */
  readonly trigger: ReactNode;
  readonly triggerClassName: string;
}

/** The popover on the build's foundation (`foundation.ts`): today's `PanelTrigger`, or a
 *  library's popover. */
export const FoundationPopover: (props: PopoverProps) => ReactNode =
  import.meta.env.VITE_FOUNDATION === "radix"
    ? PopoverRadix
    : import.meta.env.VITE_FOUNDATION === "base-ui"
      ? PopoverBaseUi
      : import.meta.env.VITE_FOUNDATION === "react-aria"
        ? PopoverReactAria
        : import.meta.env.VITE_FOUNDATION === "mantine"
          ? PopoverMantine
          : PopoverToday;
