import { useCallback, useState } from "react";

export function useToldRow(
  selected: string | null
): readonly [string | undefined, (row: string | null) => void] {
  const [told, setTold] = useState<{ readonly row: string; readonly held?: true } | null>(null);
  if (told !== null && told.held === undefined) {
    setTold(told.row === selected ? { ...told, held: true } : null);
  }
  const tell = useCallback((row: string | null) => setTold(row === null ? null : { row }), []);
  return [told?.row, tell];
}
