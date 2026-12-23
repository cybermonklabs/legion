import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  pageHairBorder,
  pageHeaderControl,
  pagePaperBg,
  pageRowHoverBg,
} from "../../theme/classes";
import { pageInkText, secondaryButtonDisabledText } from "../../theme/shell-classes";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export function IssueActionsMenu({ actions }: { actions: readonly IssueAction[] }): ReactNode {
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
    // The press is the open group's alone, as a menu's is: the page's own Escape - which closes
    // a document opened in place of the outline (`OpenedDocument.tsx`) - waits for the next one.
    // An input method's Escape (`inputMethodKey`) is the input method's, and the group stays
    // open. The focus can be in a field while the group is open: Safari focuses no button a press
    // lands on, so a press on the control leaves the focus on no control, and `e` then opens the
    // title's editor with the group still open.
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      event.preventDefault();
      setOpen(false);
      control.current?.focus();
    };
    const closeOnFocusAway = (event: FocusEvent) => {
      const next = event.relatedTarget;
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
        className={pageHeaderControl}
        onClick={() => setOpen((shown) => !shown)}
        ref={control}
        type="button"
      >
        {}
        <span>
          <svg
            aria-hidden="true"
            className="inline-block size-[1em] align-middle"
            viewBox="0 0 16 16"
          >
            <circle cx="3" cy="8" fill="currentColor" r="1.25" />
            <circle cx="8" cy="8" fill="currentColor" r="1.25" />
            <circle cx="13" cy="8" fill="currentColor" r="1.25" />
          </svg>
        </span>
      </button>
      {}
      <div className="absolute top-full left-0">
        <div
          className={`fixed inset-x-3.5 z-30 mt-1 flex flex-col rounded-[10px] border p-1.5 shadow-[0_12px_30px_var(--color-menu-shadow)] min-[761px]:absolute min-[761px]:inset-x-auto min-[761px]:top-0 min-[761px]:left-0 min-[761px]:w-64 ${pageHairBorder} ${pagePaperBg}`}
          hidden={!open}
          id={panelId}
        >
          {actions.map((action) => (
            <button
              aria-pressed={action.pressed}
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
        </div>
      </div>
    </div>
  );
}

export interface IssueAction {
  readonly disabled?: boolean;
  readonly id: "pin" | "close" | "reopen" | "parent";
  readonly pressed?: boolean;
  readonly run: () => void;
  readonly text: string;
}
