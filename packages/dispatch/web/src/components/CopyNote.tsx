import type { ReactNode } from "react";

import type { CopyStatus } from "../hooks/useCopyFeedback";
import { pageFailedText } from "../theme/classes";
import { dangerText } from "../theme/shell-classes";
import { useTooltips } from "./tooltips";

export function CopyNote({
  seen = false,
  status,
}: {
  readonly seen?: boolean;
  readonly status: CopyStatus;
}): ReactNode {
  const tooltips = useTooltips();
  if (status === "idle") return null;
  if (status === "copied") {
    return (
      <span aria-live="polite" className={seen ? undefined : "sr-only"} data-copy-status="copied">
        Copied
      </span>
    );
  }
  return (
    <span
      aria-live="polite"
      className={`block max-w-64 px-2 text-xs font-medium [overflow-wrap:anywhere] ${tooltips ? dangerText : pageFailedText}`}
      data-copy-status="failed"
    >
      Copy failed - <code className="font-mono select-all">{status.failed}</code>
    </span>
  );
}
