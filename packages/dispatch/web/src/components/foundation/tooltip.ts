import type { ReactElement, ReactNode } from "react";

import { TooltipBaseUi } from "./base-ui/tooltip";
import { TooltipMantine } from "./mantine/tooltip";
import { TooltipRadix } from "./radix/tooltip";
import { TooltipReactAria } from "./react-aria/tooltip";
import { TooltipToday } from "./today/tooltip";

/** A control's tooltip: its words, or none (inside `NoTooltips`), and the one focusable element
 *  it names, which takes a ref. */
export interface TooltipProps {
  readonly children: ReactElement;
  readonly label: string | undefined;
}

/** The tooltip on the build's foundation (`foundation.ts`): today's `title`, or a library's
 *  tooltip. */
export const FoundationTooltip: (props: TooltipProps) => ReactNode =
  import.meta.env.VITE_FOUNDATION === "radix"
    ? TooltipRadix
    : import.meta.env.VITE_FOUNDATION === "base-ui"
      ? TooltipBaseUi
      : import.meta.env.VITE_FOUNDATION === "react-aria"
        ? TooltipReactAria
        : import.meta.env.VITE_FOUNDATION === "mantine"
          ? TooltipMantine
          : TooltipToday;
