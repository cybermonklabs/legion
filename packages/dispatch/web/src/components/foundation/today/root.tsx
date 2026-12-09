import type { ReactNode } from "react";

/** Today's components need nothing around the app. */
export function RootToday({ children }: { children: ReactNode }): ReactNode {
  return children;
}
