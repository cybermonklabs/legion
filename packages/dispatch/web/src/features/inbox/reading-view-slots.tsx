import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

/** Set by the phone reading view so card heads use its issue strip. */
export const ReadingViewSlotsContext = createContext<true | null>(null);

/** The phone strip's place for the item's marks, beside its title: a completed record's
 *  urgency (`UrgencyNotch`). Null outside a phone reading view and while the strip is not drawn. */
export const StripMarkHost = createContext<HTMLElement | null>(null);

/** Draws `children` among the phone strip's marks, so the item's words start under the strip;
 *  where there is no strip, nothing. */
export function StripMark({ children }: { children: ReactNode }): ReactNode {
  const host = useContext(StripMarkHost);
  return host === null ? null : createPortal(children, host);
}
