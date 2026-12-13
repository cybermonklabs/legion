import { createContext, type ReactNode, useContext } from "react";

const TooltipsContext = createContext(true);

export function TooltipsProvider({
  children,
  enabled = true,
}: {
  children: ReactNode;
  enabled?: boolean;
}): ReactNode {
  return <TooltipsContext.Provider value={enabled}>{children}</TooltipsContext.Provider>;
}

export function useTooltips(): boolean {
  return useContext(TooltipsContext);
}
