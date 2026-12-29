import { useEffect, useState } from "react";
import { PressButton } from "./Button";
import { Icon } from "./Icon";
import { IconButton } from "./IconButton";
import { usePaletteMark } from "./PaletteScope";
import { Tooltip } from "./Tooltip";

interface CopyWords {
  readonly text: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
}

export interface CopyButtonProps {
  readonly label: string;
  readonly text: string;
  readonly words?: CopyWords;
}

type CopyStatus = "idle" | "pending" | "copied" | "failed";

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

export function CopyButton({ label, text, words }: CopyButtonProps) {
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

  const pending = status === "pending";
  return (
    <span
      className={`relative inline-flex items-center ${words === undefined ? "shrink-0" : "min-w-0 max-w-full flex-wrap gap-1"}`}
    >
      <Tooltip label={label}>
        {words === undefined ? (
          <IconButton icon="copy" label={label} onClick={copy} pending={pending} />
        ) : (
          <PressButton
            aria-label={label}
            onClick={copy}
            pending={pending}
            square={false}
            variant="ghost"
            wrap
          >
            <Icon name="copy" />
            <span {...words.marks} className="select-text">
              {words.text}
            </span>
          </PressButton>
        )}
      </Tooltip>
      {words !== undefined && status === "failed" ? (
        <code className="min-w-0 font-mono text-xs wrap-anywhere select-all">{text}</code>
      ) : null}
      <span
        {...usePaletteMark()}
        className={`absolute end-0 top-full text-xs whitespace-nowrap ${status === "failed" ? "text-danger" : "text-success"} ${words === undefined ? "" : "z-10 rounded-sm bg-surface px-1"}`}
        role="status"
      >
        {status === "copied" ? "Copied" : status === "failed" ? "Copy failed" : null}
      </span>
    </span>
  );
}
