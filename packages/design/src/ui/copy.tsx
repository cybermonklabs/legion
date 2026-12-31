import { type MouseEvent, useEffect, useState } from "react";
import { usePaletteMark } from "./PaletteScope";

export type CopyStatus = "idle" | "pending" | "copied" | "failed";

const READER_ACTS = ["keydown", "pointerdown", "touchstart", "wheel"] as const;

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

function copyFromSelection(text: string, pressed: HTMLElement): boolean {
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
    const boxHeldFocus = document.activeElement === field;
    field.remove();
    restoreSelection();
    const holder = focused instanceof HTMLElement && !focused.contains(pressed) ? focused : pressed;
    if (boxHeldFocus && holder.isConnected) holder.focus({ preventScroll: true });
  }
}

export function useCopy(text: string) {
  const [press, setPress] = useState<{ status: CopyStatus; text: string }>({
    status: "idle",
    text: "",
  });
  const { status } = press;

  useEffect(() => {
    if (status !== "copied") return;
    const timeout = window.setTimeout(() => setPress({ status: "idle", text: "" }), 1500);
    return () => window.clearTimeout(timeout);
  }, [status]);

  async function copy(event: MouseEvent<HTMLElement>) {
    const pressed = event.currentTarget;
    const pressedText = text;
    const pressedFrom = document.activeElement;
    let acted = false;
    const note = () => {
      acted = true;
    };
    for (const act of READER_ACTS) window.addEventListener(act, note, { capture: true });
    setPress({ status: "pending", text: pressedText });
    try {
      await navigator.clipboard.writeText(pressedText);
      setPress({ status: "copied", text: pressedText });
    } catch {
      const stillThere = !acted && document.activeElement === pressedFrom;
      setPress({
        status: stillThere && copyFromSelection(pressedText, pressed) ? "copied" : "failed",
        text: pressedText,
      });
    } finally {
      for (const act of READER_ACTS) window.removeEventListener(act, note, { capture: true });
    }
  }

  return { copy, failedText: status === "failed" ? press.text : "", status };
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
