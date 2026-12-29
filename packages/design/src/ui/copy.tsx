import { useEffect, useState } from "react";
import { usePaletteMark } from "./PaletteScope";

export type CopyStatus = "idle" | "pending" | "copied" | "failed";

function keepSelection(): () => void {
  const selection = window.getSelection();
  if (selection === null) return () => {};
  const ranges = Array.from({ length: selection.rangeCount }, (_, index) =>
    selection.getRangeAt(index).cloneRange()
  );
  return () => {
    if (
      ranges.some((range) => !range.startContainer.isConnected || !range.endContainer.isConnected)
    )
      return;
    selection.removeAllRanges();
    for (const range of ranges) selection.addRange(range);
  };
}

function copyFromSelection(text: string): boolean {
  const focused = document.activeElement;
  const restoreSelection = keepSelection();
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
    restoreSelection();
    if (focusMoved && focused instanceof HTMLElement && focused.isConnected) {
      focused.focus({ preventScroll: true });
    }
  }
}

export function useCopy(text: string) {
  const [status, setStatus] = useState<CopyStatus>("idle");

  useEffect(() => {
    if (status !== "copied") return;
    const timeout = window.setTimeout(() => setStatus("idle"), 1500);
    return () => window.clearTimeout(timeout);
  }, [status]);

  async function copy() {
    setStatus("pending");
    const pressedFrom = document.activeElement;
    try {
      await navigator.clipboard.writeText(text);
      setStatus("copied");
    } catch {
      const focusStayed = document.activeElement === pressedFrom;
      setStatus(focusStayed && copyFromSelection(text) ? "copied" : "failed");
    }
  }

  return { copy, status };
}

export function CopyNote({
  className,
  status,
}: {
  readonly className: string;
  readonly status: CopyStatus;
}) {
  return (
    <span
      {...usePaletteMark()}
      className={`text-xs whitespace-nowrap ${status === "failed" ? "text-danger" : "text-success"} ${className}`}
      role="status"
    >
      {status === "copied" ? "Copied" : status === "failed" ? "Copy failed" : null}
    </span>
  );
}
