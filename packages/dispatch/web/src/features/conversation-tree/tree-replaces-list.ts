import { createContext, useContext, useState } from "react";
import { useLocation, useNavigationType } from "react-router-dom";

export const TreeReplacesListContext = createContext(false);

export const VisitFocusContext = createContext<Element | null | undefined>(undefined);

export function useTreeReplacesList(listDrawn: boolean): boolean {
  const { key } = useLocation();
  const [listAt, setListAt] = useState(listDrawn ? key : undefined);
  if (listDrawn && listAt !== key) setListAt(key);
  return listAt === key;
}

export function useReplacesList(): boolean {
  return useContext(TreeReplacesListContext);
}

export function useFocusAtVisit(): Element | null {
  const { key } = useLocation();
  const how = useNavigationType();
  const [visit, setVisit] = useState(() => ({ focus: document.activeElement, key }));
  if (visit.key === key) return visit.focus;
  const next = { focus: how === "REPLACE" ? visit.focus : document.activeElement, key };
  setVisit(next);
  return next.focus;
}

export function useVisitFocus(): Element | null | undefined {
  return useContext(VisitFocusContext);
}
