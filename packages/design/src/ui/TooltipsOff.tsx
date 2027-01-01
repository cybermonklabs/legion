import { createContext, type ReactNode, useContext } from "react";

const TooltipsOn = createContext(true);

/** `off={false}` leaves the tooltips on, so that a page can change its mind with what it holds kept. */
export function TooltipsOff({
  children,
  off = true,
}: {
  readonly children: ReactNode;
  readonly off?: boolean;
}) {
  return <TooltipsOn.Provider value={!off}>{children}</TooltipsOn.Provider>;
}

export function useTooltipsOn(): boolean {
  return useContext(TooltipsOn);
}
