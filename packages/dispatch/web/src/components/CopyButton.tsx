import { type MouseEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { focusOnDocument, watchFocusLeaving } from "../features/shell/roving";
import { useCopyFeedback } from "../hooks/useCopyFeedback";
import { COPY_FALLBACK_ATTRIBUTE } from "../lib/clipboard";
import { pageFailedText, pageRowAct, pageStatusDoneText, successText } from "../theme/classes";
import { dangerText, linkHoverText, linkText, pageMutedText } from "../theme/shell-classes";
import { copyBoxClassName, copyIconBoxClassName } from "./copy-button-classes";
import { useTooltips } from "./tooltips";

export function CopyButton({
  children,
  className,
  copiedMark = false,
  failureIn,
  label,
  look = "value",
  role,
  showsValue = false,
  statusIn,
  value,
  what,
}: {
  children?: ReactNode;
  className?: string;
  copiedMark?: boolean;
  failureIn?: Element | null;
  label?: string;
  look?: "row" | "value";
  role?: "menuitem";
  showsValue?: boolean;
  statusIn?: Element | null;
  value: string | ((event: MouseEvent<HTMLButtonElement>) => string);
  what: string;
}): ReactNode {
  const tooltips = useTooltips();
  const words =
    look === "row"
      ? "hover:underline"
      : tooltips
        ? `${linkText} ${linkHoverText}`
        : `${pageMutedText} ${pageRowAct}`;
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
  const box =
    children === undefined
      ? copyIconBoxClassName
      : `${copyBoxClassName} ${tooltips ? "shrink-0" : "min-w-0"} max-w-full gap-1 ${look === "row" ? "text-sm" : "px-1 text-xs"} font-medium select-text`;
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
        ) : showsValue ? (
          "Copy failed - select the text"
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
      {/* biome-ignore lint/plugin/native-control: this copy control gives its box of 32 px, 44 px on a phone, to the heads and rows laid out around it (--copy-box), in the link's colour, and its icon turns into a check in the colour of the answer; the shared IconButton is a square of 28 px in the text's colour and draws one icon */}
      <button
        aria-disabled={copyOut || undefined}
        aria-label={name}
        className={`${box} ${words} ${className ?? ""}`}
        onClick={(event) => {
          if (!tooltips && trail.current !== null) return;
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
        role={role}
        title={tooltips ? name : undefined}
        type="button"
      >
        {children === undefined ? null : (
          <span className={tooltips ? undefined : "min-w-0 max-w-full [overflow-wrap:anywhere]"}>
            {children}
          </span>
        )}
        <svg
          aria-hidden="true"
          className={`${children === undefined ? "size-4" : "size-3"} shrink-0${marked ? ` ${tone}` : ""}`}
          data-copy-mark={marked ? "" : undefined}
          fill="none"
          viewBox="0 0 20 20"
        >
          {marked ? (
            <path
              d="M4 10.5l4 4 8-9"
              stroke="currentColor"
              strokeLinecap="round"
              strokeLinejoin="round"
              strokeWidth="1.75"
            />
          ) : (
            <>
              <rect
                height="10"
                rx="1"
                stroke="currentColor"
                strokeWidth="1.5"
                width="8"
                x="7"
                y="7"
              />
              <path
                d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1"
                stroke="currentColor"
                strokeWidth="1.5"
              />
            </>
          )}
        </svg>
      </button>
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
