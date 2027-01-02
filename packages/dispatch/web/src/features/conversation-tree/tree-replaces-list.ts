import { createContext, useContext, useState } from "react";
import { useLocation } from "react-router-dom";

export const TreeReplacesListContext = createContext(false);

export function useTreeReplacesList(listDrawn: boolean): boolean {
  const { key } = useLocation();
  const [listAt, setListAt] = useState(listDrawn ? key : undefined);
  if (listDrawn && listAt !== key) setListAt(key);
  return listAt === key;
}

export function useReplacesList(): boolean {
  return useContext(TreeReplacesListContext);
}
