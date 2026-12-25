import { createContext, useContext } from "react";

export const ContentsChosen = createContext<() => void>(() => {});

export function useContentsChosen(): () => void {
  return useContext(ContentsChosen);
}
