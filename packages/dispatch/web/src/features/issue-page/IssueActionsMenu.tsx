import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { COPY_FALLBACK_ATTRIBUTE } from "../../lib/clipboard";
import { pageHairBorder, pagePaperBg, pageRowHoverBg } from "../../theme/classes";
import { pageInkText, secondaryButtonDisabledText } from "../../theme/shell-classes";
import { issueControlLook } from "../issue/issue-control-look";
import { CopyRefButton } from "../refs/CopyRefButton";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export function IssueActionsMenu({
  actions,
  issueKey,
}: {
  actions: readonly IssueAction[];
  issueKey: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const wrapper = useRef<HTMLDivElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (!open) return;
    const closeOutside = (event: PointerEvent) => {
      if (!(event.target instanceof Node) || wrapper.current?.contains(event.target) !== true) {
        setOpen(false);
      }
    };
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      event.preventDefault();
      setOpen(false);
      control.current?.focus();
    };
    const closeOnFocusAway = (event: FocusEvent) => {
      const next = event.relatedTarget;
      if (
        next instanceof HTMLTextAreaElement &&
        next.parentElement === document.body &&
        next.hasAttribute(COPY_FALLBACK_ATTRIBUTE)
      ) {
        return;
      }
      if (next instanceof Node && wrapper.current?.contains(next) !== true) {
        setOpen(false);
      }
    };
    const box = wrapper.current;
    document.addEventListener("pointerdown", closeOutside);
    document.addEventListener("keydown", closeOnEscape);
    box?.addEventListener("focusout", closeOnFocusAway);
    return () => {
      document.removeEventListener("pointerdown", closeOutside);
      document.removeEventListener("keydown", closeOnEscape);
      box?.removeEventListener("focusout", closeOnFocusAway);
    };
  }, [open]);

  return (
    <div className="relative flex shrink-0" ref={wrapper}>
      <button
        aria-controls={panelId}
        aria-expanded={open}
        aria-label={CONTROL_LABELS.issue_actions}
        className={`${issueControlLook} min-w-9 justify-center`}
        onClick={() => setOpen((shown) => !shown)}
        ref={control}
        type="button"
      >
        {}
        <svg aria-hidden="true" className="size-4" viewBox="0 0 16 16">
          <circle cx="3" cy="8" fill="currentColor" r="1.25" />
          <circle cx="8" cy="8" fill="currentColor" r="1.25" />
          <circle cx="13" cy="8" fill="currentColor" r="1.25" />
        </svg>
      </button>
      {}
      <div className="absolute top-full right-0">
        <div
          className={`fixed inset-x-4 z-30 mt-1 flex flex-col rounded-lg border p-2 shadow-md min-[761px]:absolute min-[761px]:inset-x-auto min-[761px]:top-0 min-[761px]:right-0 min-[761px]:w-64 ${pageHairBorder} ${pagePaperBg}`}
          hidden={!open}
          id={panelId}
        >
          {actions.map((action) => (
            <button
              data-issue-action={action.id}
              className={`flex min-h-11 w-full items-center rounded-[7px] px-2 py-[7px] text-left text-sm font-medium min-[1280px]:min-h-0 ${pageRowHoverBg} ${pageInkText} ${secondaryButtonDisabledText}`}
              disabled={action.disabled}
              key={action.id}
              onClick={() => {
                const fromTheMenu = open;
                setOpen(false);
                action.run();
                if (fromTheMenu) control.current?.focus();
              }}
              type="button"
              {...pageChrome}
            >
              {action.text}
            </button>
          ))}
          <span className="flex items-center justify-between gap-2 px-2 text-sm">
            Copy reference
            <CopyRefButton route={{ key: issueKey, kind: "issue" }} />
          </span>
        </div>
      </div>
    </div>
  );
}

export interface IssueAction {
  readonly disabled?: boolean;
  readonly id: "parent" | "subscribers";
  readonly run: () => void;
  readonly text: string;
}
