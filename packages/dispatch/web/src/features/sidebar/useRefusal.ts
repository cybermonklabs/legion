import { useState } from "react";

export function useRefusal(refusal: string | undefined, onRefused: () => void): void {
  const [shown, setShown] = useState(refusal);
  if (shown === refusal) return;
  setShown(refusal);
  if (refusal !== undefined) onRefused();
}
