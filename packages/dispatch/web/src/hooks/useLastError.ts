import { useState } from "react";

export function useLastError(error: unknown): unknown {
  const [last, setLast] = useState(error);
  if (error != null && error !== last) setLast(error);
  return error ?? last;
}
