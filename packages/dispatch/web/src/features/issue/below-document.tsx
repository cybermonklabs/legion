import { createContext, type ReactNode, useContext } from "react";

const DocumentSettled = createContext(true);

export function BelowDocument({
  children,
  settled,
}: {
  children: ReactNode;
  settled: boolean;
}): ReactNode {
  return <DocumentSettled.Provider value={settled}>{children}</DocumentSettled.Provider>;
}

export function useDocumentSettled(): boolean {
  return useContext(DocumentSettled);
}
