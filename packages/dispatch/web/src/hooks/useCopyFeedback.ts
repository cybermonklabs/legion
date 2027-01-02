import { useEffect, useRef, useState } from "react";

import { copyText } from "../lib/clipboard";

export type CopyStatus = "idle" | "copied" | { failed: string };

export function useCopyFeedback(): {
  copy: (text: string) => void;
  reset: () => void;
  status: CopyStatus;
} {
  const [status, setStatus] = useState<CopyStatus>("idle");
  useEffect(() => {
    if (status !== "copied") {
      return;
    }
    const timeout = window.setTimeout(() => setStatus("idle"), 1500);
    return () => window.clearTimeout(timeout);
  }, [status]);
  const presses = useRef(0);
  const copy = (text: string) => {
    presses.current += 1;
    const press = presses.current;
    void copyText(text).then((copied) => {
      if (press === presses.current) setStatus(copied ? "copied" : { failed: text });
    });
  };
  const reset = () => setStatus("idle");
  return { copy, reset, status };
}
