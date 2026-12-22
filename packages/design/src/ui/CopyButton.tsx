import { useEffect, useState } from "react";
import { IconButton } from "./IconButton";
import { Tooltip } from "./Tooltip";

export interface CopyButtonProps {
  readonly label: string;
  readonly text: string;
}

type CopyStatus = "idle" | "pending" | "copied" | "failed";

/** Keep the browser's current focus if the selection API temporarily moves it to the copy field. */
function copyFromSelection(text: string): boolean {
  const focused = document.activeElement;
  const field = document.createElement("textarea");
  field.className = "sr-only";
  field.readOnly = true;
  field.tabIndex = -1;
  field.value = text;
  document.body.append(field);
  try {
    field.select();
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    const focusMoved = document.activeElement === field;
    field.remove();
    if (focusMoved && focused instanceof HTMLElement && focused.isConnected) {
      focused.focus({ preventScroll: true });
    }
  }
}

/** The button keeps its name and focus; its feedback has a place even before a copy. */
export function CopyButton({ label, text }: CopyButtonProps) {
  const [status, setStatus] = useState<CopyStatus>("idle");

  useEffect(() => {
    if (status !== "copied") return;
    const timeout = window.setTimeout(() => setStatus("idle"), 1500);
    return () => window.clearTimeout(timeout);
  }, [status]);

  async function copy() {
    setStatus("pending");
    try {
      await navigator.clipboard.writeText(text);
      setStatus("copied");
    } catch {
      setStatus(copyFromSelection(text) ? "copied" : "failed");
    }
  }

  return (
    <span className="relative inline-flex shrink-0 items-center">
      <Tooltip label={label}>
        <IconButton icon="copy" label={label} onClick={copy} pending={status === "pending"} />
      </Tooltip>
      <span
        className={`absolute end-0 top-full text-xs whitespace-nowrap ${status === "failed" ? "text-danger" : "text-success"}`}
        role="status"
      >
        {status === "copied" ? "Copied" : status === "failed" ? "Copy failed" : null}
      </span>
    </span>
  );
}
