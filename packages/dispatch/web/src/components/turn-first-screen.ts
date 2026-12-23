import { createContext, useContext } from "react";

export const TurnFirstScreen = createContext<string | undefined>(undefined);

export function useTurnFirstScreen(): { elementtiming?: string } {
  const mark = useContext(TurnFirstScreen);
  return mark === undefined ? {} : { elementtiming: mark };
}
