import { useEffect, useRef, useState } from "react";
import { usePaletteMark } from "./PaletteScope";
import { useTooltipsOn } from "./TooltipsOff";

export type CopyStatus = "idle" | "pending" | "copied" | "failed";

export interface CopyState {
  readonly failedText: string;
  readonly status: CopyStatus;
}

export const COPY_FALLBACK_ATTRIBUTE = "data-copy-fallback";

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

function copyFromSelection(text: string, pressed: HTMLElement | undefined): boolean {
  const focused = document.activeElement;
  const restoreSelection = keepSelection();
  const field = document.createElement("textarea");
  field.className = "sr-only";
  field.setAttribute(COPY_FALLBACK_ATTRIBUTE, "");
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
    const holder =
      focused instanceof HTMLElement && (pressed === undefined || !focused.contains(pressed))
        ? focused
        : pressed;
    if (boxHeldFocus && holder?.isConnected) holder.focus({ preventScroll: true });
  }
}

export async function copyText(text: string, pressed?: HTMLElement): Promise<boolean> {
  const pressedFrom = document.activeElement;
  let acted = false;
  const note = () => {
    acted = true;
  };
  for (const act of READER_ACTS) window.addEventListener(act, note, { capture: true });
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    const held = document.activeElement === pressedFrom ? pressed : undefined;
    return !acted && copyFromSelection(text, held);
  } finally {
    for (const act of READER_ACTS) window.removeEventListener(act, note, { capture: true });
  }
}

const NO_PRESS: { readonly status: CopyStatus; readonly text: string } = {
  status: "idle",
  text: "",
};

export function useCopy() {
  const [press, setPress] = useState(NO_PRESS);
  const { status } = press;
  const newest = useRef(0);

  useEffect(() => {
    if (status !== "copied") return;
    const timeout = window.setTimeout(() => setPress(NO_PRESS), 1500);
    return () => window.clearTimeout(timeout);
  }, [status]);

  const copy = (text: string, pressed?: HTMLElement) => {
    newest.current += 1;
    const mine = newest.current;
    setPress({ status: "pending", text });
    void copyText(text, pressed).then((copied) => {
      if (mine === newest.current) setPress({ status: copied ? "copied" : "failed", text });
    });
  };

  return {
    copy,
    failedText: status === "failed" ? press.text : "",
    reset: () => setPress(NO_PRESS),
    status,
  };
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

export function CopyResult({
  className = "",
  failedText,
  marked = false,
  status,
}: CopyState & { readonly className?: string; readonly marked?: boolean }) {
  const palette = usePaletteMark();
  const wrap = useTooltipsOn() ? "" : "max-w-full wrap-anywhere";
  const failed = status === "failed";
  if (!failed && status !== "copied") return null;
  const look = `text-xs font-medium ${failed ? "text-danger" : "text-success"} ${className}`;
  return (
    <span
      {...palette}
      className={marked && !failed ? "sr-only" : look}
      data-copy-status={status}
      role="status"
    >
      {failed ? (
        <>
          Copy failed - <code className={`font-mono select-all ${wrap}`}>{failedText}</code>
        </>
      ) : (
        "Copied"
      )}
    </span>
  );
}
