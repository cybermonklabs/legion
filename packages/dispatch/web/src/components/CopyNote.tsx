import type { ReactNode } from "react";

import type { CopyStatus } from "../hooks/useCopyFeedback";
import { pageFailedText, pageStatusDoneText, successText } from "../theme/classes";
import { dangerText } from "../theme/shell-classes";
import { useTooltips } from "./tooltips";

export function CopyNote({
  className = "",
  marked = false,
  showsValue = false,
  status,
}: {
  readonly className?: string;
  readonly marked?: boolean;
  readonly showsValue?: boolean;
  readonly status: CopyStatus;
}): ReactNode {
  const tooltips = useTooltips();
  if (status === "idle") return null;
  const copied = status === "copied";
  const done = tooltips ? successText : pageStatusDoneText;
  const failed = tooltips ? dangerText : pageFailedText;
  return (
    <span
      aria-live="polite"
      className={
        marked && copied
          ? "sr-only"
          : `${className} text-xs font-medium ${copied ? done : failed}`.trimStart()
      }
      data-copy-status={copied ? "copied" : "failed"}
    >
      {copied ? (
        "Copied"
      ) : showsValue ? (
        "Copy failed - select the text"
      ) : (
        <>
          Copy failed -{" "}
          <code
            className={`select-all font-mono${tooltips ? "" : " max-w-full [overflow-wrap:anywhere]"}`}
          >
            {status.failed}
          </code>
        </>
      )}
    </span>
  );
}
