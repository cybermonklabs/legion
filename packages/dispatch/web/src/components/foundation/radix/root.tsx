import * as Tooltip from "@radix-ui/react-tooltip";
import type { ReactNode } from "react";

/** Radix's tooltip provider around the app, as shadcn/ui puts it at the root. */
export function RootRadix({ children }: { children: ReactNode }): ReactNode {
  return <Tooltip.Provider>{children}</Tooltip.Provider>;
}
