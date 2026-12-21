import { createContext } from "react";

/** Set by the phone reading view so card heads use its issue strip. */
export const ReadingViewSlotsContext = createContext<true | null>(null);
