import { IconButton, PaletteScope } from "@legion/design/ui";
import { type MouseEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { focusOnDocument, watchFocusLeaving } from "../features/shell/roving";
import { useCopyFeedback } from "../hooks/useCopyFeedback";
import { COPY_FALLBACK_ATTRIBUTE } from "../lib/clipboard";
import { pageFailedText, pageStatusDoneText, successText } from "../theme/classes";
import { dangerText } from "../theme/shell-classes";
import { useTooltips } from "./tooltips";

export function CopyButton({
  className,
  copiedMark = false,
  failureIn,
  label,
  role,
  statusIn,
  value,
  what,
}: {
  className?: string;
  copiedMark?: boolean;
  failureIn?: Element | null;
  label?: string;
  role?: "menuitem";
  statusIn?: Element | null;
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
  const statusHost =
    typeof status === "object" && failureIn != null ? failureIn : (statusIn ?? null);
  const marked = copiedMark && status === "copied";
  const tone =
    status === "copied"
      ? tooltips
        ? successText
        : pageStatusDoneText
      : tooltips
        ? dangerText
        : pageFailedText;
  const statusNote =
    status === "idle" ? null : (
      <span
        aria-live="polite"
        className={
          marked ? "sr-only" : `${statusHost == null ? "ml-1 " : ""}text-xs font-medium ${tone}`
        }
        data-copy-status={status === "copied" ? "copied" : "failed"}
      >
        {status === "copied" ? (
          "Copied"
        ) : (
          <>
            Copy failed -{" "}
            <code
              className={`select-all font-mono${tooltips && statusIn == null ? "" : " max-w-full [overflow-wrap:anywhere]"}`}
            >
              {status.failed}
            </code>
          </>
        )}
      </span>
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
            role={role}
            title={tooltips ? name : undefined}
          />
        </PaletteScope>
      </span>
      {statusHost == null ? statusNote : createPortal(statusNote, statusHost)}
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
