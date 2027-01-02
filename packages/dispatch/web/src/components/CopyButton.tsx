import { IconButton, PaletteScope } from "@legion/design/ui";
import { type MouseEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { focusOnDocument, watchFocusLeaving } from "../features/shell/roving";
import { useCopyFeedback } from "../hooks/useCopyFeedback";
import { COPY_FALLBACK_ATTRIBUTE } from "../lib/clipboard";
import { CopyNote } from "./CopyNote";
import { useTooltips } from "./tooltips";

export function CopyButton({
  className,
  copiedMark = false,
  failureIn,
  label,
  value,
  what,
}: {
  className?: string;
  copiedMark?: boolean;
  failureIn?: Element | null;
  label?: string;
  value: string | ((event: MouseEvent<HTMLButtonElement>) => string);
  what: string;
}): ReactNode {
  const tooltips = useTooltips();
  const { copy, reset, status } = useCopyFeedback();
  const trail = useRef<FocusTrail | null>(null);
  const [copyOut, setCopyOut] = useState(false);
  useEffect(() => {
    if (status === "idle" || trail.current === null) return;
    returnFocus(trail.current);
    trail.current.stop();
    trail.current = null;
    setCopyOut(false);
  }, [status]);
  useEffect(() => () => trail.current?.stop(), []);
  const name = label ?? (typeof value === "string" ? `Copy ${what} ${value}` : `Copy ${what}`);
  const statusHost = typeof status === "object" ? (failureIn ?? null) : null;
  const marked = copiedMark && status === "copied";
  const statusNote = (
    <CopyNote className={statusHost === null ? "ml-1" : ""} marked={copiedMark} status={status} />
  );

  return (
    <>
      <span
        className={`inline-flex size-(--copy-box) shrink-0 items-center justify-center *:max-h-full *:max-w-full ${className ?? ""}`}
      >
        <PaletteScope name={tooltips ? null : "page"}>
          <IconButton
            data-copy-mark={marked ? "" : undefined}
            icon={marked ? "check" : "copy"}
            label={name}
            onClick={(event) => {
              const text = typeof value === "string" ? value : value(event);
              if (tooltips) {
                copy(text);
                return;
              }
              trail.current = followFocus(event.currentTarget);
              setCopyOut(true);
              reset();
              copy(text);
              returnFocus(trail.current);
            }}
            pending={copyOut}
            title={tooltips ? name : undefined}
          />
        </PaletteScope>
      </span>
      {statusHost === null ? statusNote : createPortal(statusNote, statusHost)}
    </>
  );
}

interface FocusTrail {
  readonly box: HTMLElement | null;
  readonly from: HTMLElement | null;
  readonly last: HTMLElement | null;
  readonly taken: HTMLElement | null;
  readonly stop: () => void;
}

function followFocus(button: HTMLElement): FocusTrail {
  let box: HTMLElement | null = null;
  let from: HTMLElement | null = null;
  let last: HTMLElement | null = null;
  let taken: HTMLElement | null = null;
  let moved = false;
  const record = (event: FocusEvent) => {
    const target = event.target;
    if (!(target instanceof HTMLElement)) return;
    last = target;
    if (!target.hasAttribute(COPY_FALLBACK_ATTRIBUTE)) return;
    const named = event.relatedTarget;
    const held = named instanceof HTMLElement && named.isConnected ? named : null;
    box = target;
    taken = held;
    from = !moved && (held === null || held.contains(button)) ? button : null;
  };
  document.addEventListener("focusin", record);
  const endWatch = watchFocusLeaving(
    (into) =>
      button.contains(into) ||
      (into instanceof Element && into.hasAttribute(COPY_FALLBACK_ATTRIBUTE)),
    () => {
      moved = true;
    }
  );
  return {
    get box() {
      return box;
    },
    get from() {
      return from;
    },
    get last() {
      return last;
    },
    get taken() {
      return taken;
    },
    stop: () => {
      document.removeEventListener("focusin", record);
      endWatch();
    },
  };
}

function returnFocus(trail: FocusTrail): void {
  const { box, from, last, taken } = trail;
  if (box === null || box.isConnected || from === null || !from.isConnected) return;
  if (last !== box && last !== taken) return;
  const active = document.activeElement;
  if (active !== from && (focusOnDocument() || active === taken)) from.focus();
}
