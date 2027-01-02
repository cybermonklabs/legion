import { type MouseEvent, useEffect, useLayoutEffect, useRef, useState } from "react";
import { usePaletteMark } from "./PaletteScope";
import { READER_ACTS } from "./reader-acts";
import { useTooltipsOn } from "./TooltipsOff";

export type CopyState = { readonly pending: boolean } & (
  | { readonly failedText?: undefined; readonly status: "idle" | "copied" }
  | { readonly failedText: string | undefined; readonly status: "failed" }
);

export const COPY_FALLBACK_ATTRIBUTE = "data-copy-fallback";
export const COPY_HEARD_ATTRIBUTE = "data-copy-heard";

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

const NOTHING_SAID: CopyState = { pending: false, status: "idle" };

export function useCopy() {
  const [state, setState] = useState(NOTHING_SAID);
  const { status } = state;
  const newest = useRef(0);

  useEffect(() => {
    if (status !== "copied") return;
    const timeout = window.setTimeout(() => setState(NOTHING_SAID), 1500);
    return () => window.clearTimeout(timeout);
  }, [status]);

  const copy = (text: string | undefined, press?: MouseEvent<HTMLElement>) => {
    newest.current += 1;
    const mine = newest.current;
    const pointed = press !== undefined && press.detail > 0 ? press.currentTarget : undefined;
    setState((now) => ({ ...(now.status === "failed" ? now : NOTHING_SAID), pending: true }));
    const done = text === undefined ? Promise.resolve(false) : copyText(text, pointed);
    void done.then((copied) => {
      if (mine !== newest.current) return;
      setState(
        copied
          ? { pending: false, status: "copied" }
          : { failedText: text, pending: false, status: "failed" }
      );
    });
  };
  const reset = () => {
    newest.current += 1;
    setState(NOTHING_SAID);
  };

  return { copy, reset, state, status };
}

const HEARD = { copied: "Copied to the clipboard", failed: "Copy failed" } as const;

let pageLine: HTMLElement | undefined;

function heardLine(): HTMLElement {
  if (pageLine?.isConnected) return pageLine;
  pageLine = document.createElement("div");
  pageLine.className = "sr-only top-0";
  pageLine.setAttribute("aria-live", "polite");
  pageLine.setAttribute(COPY_HEARD_ATTRIBUTE, "");
  document.body.append(pageLine);
  return pageLine;
}

export function useCopyHeard({ pending, status }: CopyState): void {
  useLayoutEffect(() => {
    const line = heardLine();
    if (pending || status === "idle") return;
    const words = document.createTextNode(HEARD[status]);
    line.replaceChildren(words);
    return () => words.remove();
  }, [pending, status]);
}

export function CopyResult({
  className = "",
  marked = false,
  state: { failedText, status },
}: {
  readonly className?: string;
  readonly marked?: boolean;
  readonly state: CopyState;
}) {
  const palette = usePaletteMark();
  const wrap = useTooltipsOn() ? "" : "max-w-full wrap-anywhere";
  const failed = status === "failed";
  if (!failed && (marked || status !== "copied")) return null;
  return (
    <span
      {...palette}
      className={`text-xs font-medium ${failed ? "text-danger" : "text-success"} ${className}`}
      data-copy-status={status}
    >
      {failed ? "Copy failed" : "Copied"}
      {failedText === undefined ? null : (
        <>
          {" - "}
          <code className={`font-mono select-all ${wrap}`}>{failedText}</code>
        </>
      )}
    </span>
  );
}
