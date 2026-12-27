import { createContext, type ReactNode, useContext } from "react";

const TooltipsOn = createContext(true);

export function TooltipsOff({ children }: { readonly children: ReactNode }) {
  return <TooltipsOn.Provider value={false}>{children}</TooltipsOn.Provider>;
}

export function useTooltipsOn(): boolean {
  return useContext(TooltipsOn);
}
