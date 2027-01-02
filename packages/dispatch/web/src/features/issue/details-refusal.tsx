import { createContext, type ReactNode, useContext, useEffect } from "react";

const RowFailure = createContext<((failure: string | null) => void) | null>(null);

export function useDetailsRefusal(words: string | null): void {
  const reportFailure = useContext(RowFailure);
  useEffect(() => {
    reportFailure?.(words);
  }, [reportFailure, words]);
}

export function RowFailureReport({
  children,
  onFailure,
}: {
  children: ReactNode;
  onFailure: (failure: string | null) => void;
}): ReactNode {
  return <RowFailure.Provider value={onFailure}>{children}</RowFailure.Provider>;
}
