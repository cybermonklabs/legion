import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

export const ReadingViewSlotsContext = createContext<true | null>(null);

export const StripMarkHost = createContext<HTMLElement | null>(null);

export function StripMark({ children }: { children: ReactNode }): ReactNode {
  const host = useContext(StripMarkHost);
  return host === null ? null : createPortal(children, host);
}
