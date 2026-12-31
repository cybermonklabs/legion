import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { hearPresses, InlineTextarea } from "@legion/design/ui";
import { type ReactNode, useEffect, useId, useLayoutEffect, useRef, useState } from "react";

import { armAcceptedPress } from "../../components/focus-place";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { borderStrongHover, focusWithinBorder } from "../../theme/classes";
import { borderTransparent, focusVisibleRing, pageInkText } from "../../theme/shell-classes";
import { takeNormalized } from "../conversation/textarea-edit";
import { useTextareaHistory } from "../conversation/textarea-history";
import type { IssueDrafts } from "../issue/useIssueDrafts";
import { authorText } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export const EDIT_TITLE_BUTTON = `button[aria-label="${CONTROL_LABELS.edit_title}"]`;

function titleLine(text: string): string {
  return text.replace(/\s*\n\s*/gu, " ");
}

const EDITOR_FILLS_BOX =
  "[&_textarea]:-inset-x-[calc(var(--spacing)+1px)] [&_textarea]:-inset-y-px [&_textarea]:h-[calc(100%+2px)] [&_textarea]:w-[calc(100%+2*var(--spacing)+2px)] [&_textarea]:px-[calc(var(--spacing)+1px)] [&_textarea]:py-px";

export function IssueTitleRow({
  drafts,
  isClosed,
}: {
  drafts: IssueDrafts;
  isClosed: boolean;
}): ReactNode {
  const [editing, setEditing] = useState(false);
  const pressing = useRef(false);
  const [held, setHeld] = useState(false);
  const heldForPress = useRef(false);
  const heading = useRef<HTMLHeadingElement>(null);
  const headingId = useId();
  const editButton = useRef<HTMLButtonElement>(null);
  const editor = useRef<HTMLTextAreaElement | null>(null);
  const returning = useRef(false);
  const sent = useRef<string | null>(null);
  const went = () => drafts.title.trim() === sent.current && !drafts.titleQueued;
  const [written, setWritten] = useState("");
  const shown = editing && written.trim() === drafts.title ? written : drafts.title;
  const openEdit = () => {
    sent.current = null;
    setWritten(drafts.title);
    setEditing(true);
  };
  const writeTitle = (text: string) => {
    const next = titleLine(text);
    sent.current = null;
    setWritten(next);
    drafts.writeTitle(next);
  };
  const attachHistory = useTextareaHistory({
    hostRef: editor,
    normalize: titleLine,
    value: shown,
    write: writeTitle,
  });
  useEffect(() => {
    if (editing || !returning.current) return;
    editButton.current?.focus({ preventScroll: true });
    returning.current = false;
  }, [editing]);
  useLayoutEffect(() => {
    if (editing) editor.current?.focus();
  }, [editing]);
  useEffect(() => {
    const page = heading.current?.ownerDocument;
    if (page === undefined) return;
    return hearPresses(
      page,
      () => {
        pressing.current = true;
      },
      () => {
        pressing.current = false;
        if (!heldForPress.current) return;
        heldForPress.current = false;
        window.setTimeout(() => setHeld(false), 0);
      }
    );
  }, []);
  const sendAway = () => {
    const draft = drafts.title.trim();
    if (isClosed || !drafts.titleDirty || draft === "" || went()) return;
    if (drafts.requestTitleSubmit()) sent.current = draft;
  };
  const endEdit = () => {
    if (!went()) drafts.requestTitleSubmit();
    if (pressing.current) {
      heldForPress.current = true;
      setHeld(true);
    }
    setEditing(false);
  };
  const latest = useRef({ endEdit, sendAway });
  useLayoutEffect(() => {
    latest.current = { endEdit, sendAway };
  });
  useEffect(() => {
    if (!editing) return;
    const view = heading.current?.ownerDocument.defaultView;
    if (view == null) return;
    const returned = () => {
      if (view.document.activeElement !== editor.current) latest.current.endEdit();
    };
    const hidden = () => {
      if (view.document.visibilityState === "hidden") latest.current.sendAway();
    };
    view.addEventListener("focus", returned);
    view.document.addEventListener("visibilitychange", hidden);
    return () => {
      view.removeEventListener("focus", returned);
      view.document.removeEventListener("visibilitychange", hidden);
    };
  }, [editing]);
  useEffect(() => {
    if (!isClosed) return;
    if (editing || drafts.titleDirty) drafts.discardTitle();
    setEditing(false);
  }, [drafts, editing, isClosed]);

  const type = "text-xl leading-[26px] min-[761px]:text-[22px] min-[761px]:leading-[29px]";
  const box = `[grid-area:1/1] min-w-0 rounded-md border px-1 font-semibold tracking-[-0.012em] whitespace-pre-wrap [overflow-wrap:anywhere] ${type} ${pageInkText}`;
  const whole = editing || held;

  return (
    <div
      // biome-ignore lint/plugin/literal-style: the side margins cancel the title box's padding and 1 px border, so its words line up with the rows around it
      className="-mx-[calc(var(--spacing)+1px)] mt-px -mb-px grid min-w-0 any-pointer-coarse:max-[761px]:-mb-1 any-pointer-coarse:min-[761px]:mt-3"
    >
      <h1
        aria-hidden={editing ? true : undefined}
        className={`${box} ${borderTransparent} ${whole ? "" : "min-[761px]:line-clamp-2"} ${
          editing ? "invisible" : ""
        }`}
        id={headingId}
        ref={heading}
        {...authorText}
      >
        {}
        {shown === "" || shown.endsWith(" ") ? `${shown}\u200b` : shown}
      </h1>
      {isClosed || editing ? null : (
        <button
          aria-describedby={headingId}
          aria-label={CONTROL_LABELS.edit_title}
          className={`[grid-area:1/1] min-w-0 cursor-text rounded-md border outline-none any-pointer-coarse:relative focus-visible:ring-2 ${borderTransparent} ${borderStrongHover} ${focusVisibleRing}`}
          onClick={openEdit}
          ref={editButton}
          type="button"
        />
      )}
      {editing ? (
        <div className={`${box} ${borderTransparent} ${focusWithinBorder} ${EDITOR_FILLS_BOX}`}>
          <InlineTextarea
            aria-describedby={drafts.titleError === null ? undefined : "issue-title-help"}
            disabled={isClosed}
            focusShownBy="container"
            label="Issue title"
            maxLength={ISSUE_TITLE_MAX}
            onBlur={(event) => {
              if (!event.currentTarget.ownerDocument.hasFocus()) {
                sendAway();
                return;
              }
              endEdit();
            }}
            onChange={(event) => writeTitle(takeNormalized(event.target, titleLine))}
            onKeyDown={(event) => {
              if (inputMethodKey(event)) return;
              if (event.key === "Escape") {
                drafts.discardTitle();
                returning.current = true;
                setEditing(false);
                return;
              }
              if (event.key === "Enter") {
                event.preventDefault();
                armAcceptedPress(event.currentTarget);
                returning.current = true;
                event.currentTarget.blur();
              }
            }}
            ref={attachHistory}
            value={shown}
          />
        </div>
      ) : null}
    </div>
  );
}
