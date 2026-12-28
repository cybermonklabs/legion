import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, useEffect, useId, useLayoutEffect, useRef, useState } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { bgTransparent, borderStrongHover, focusBorder } from "../../theme/classes";
import { borderTransparent, pageInkText } from "../../theme/shell-classes";
import { useTextareaHistory } from "../conversation/textarea-history";
import { TitleEditButton, titleEditHeading } from "../issue/TitleEditButton";
import type { IssueDrafts } from "../issue/useIssueDrafts";
import { authorText } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export const EDIT_TITLE_BUTTON = `button[aria-label="${CONTROL_LABELS.edit_title}"]`;

function titleLine(text: string): string {
  return text.replace(/\s*\n\s*/gu, " ");
}

export function IssueTitleRow({
  drafts,
  isClosed,
}: {
  drafts: IssueDrafts;
  isClosed: boolean;
}): ReactNode {
  const [editing, setEditing] = useState(false);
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
  const sendAway = () => {
    const draft = drafts.title.trim();
    if (isClosed || !drafts.titleDirty || draft === "" || went()) return;
    if (drafts.requestTitleSubmit()) sent.current = draft;
  };
  const endEdit = () => {
    if (!went()) drafts.requestTitleSubmit();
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

  return (
    <div className="-mx-1 mt-px -mb-px grid min-w-0">
      {/* biome-ignore lint/a11y/useKeyWithClickEvents: The title button also activates on Enter and Space. */}
      <h1
        aria-hidden={editing ? true : undefined}
        aria-labelledby={headingId}
        className={`${box} grid ${borderTransparent} ${editing ? "invisible" : isClosed ? "" : titleEditHeading}`}
        onClick={isClosed || editing ? undefined : openEdit}
        ref={heading}
        {...authorText}
      >
        <span className="[grid-area:1/1] min-w-0" id={headingId}>
          {shown === "" || shown.endsWith(" ") ? `${shown}\u200b` : shown}
        </span>
        {isClosed || editing ? null : <TitleEditButton heading={headingId} ref={editButton} />}
      </h1>
      {editing ? (
        <textarea
          aria-describedby={drafts.titleError === null ? undefined : "issue-title-help"}
          aria-label="Issue title"
          className={`${box} resize-none overflow-hidden outline-none ${borderTransparent} ${bgTransparent} ${borderStrongHover} ${focusBorder}`}
          disabled={isClosed}
          maxLength={ISSUE_TITLE_MAX}
          onBlur={(event) => {
            if (!event.currentTarget.ownerDocument.hasFocus()) {
              sendAway();
              return;
            }
            endEdit();
          }}
          onChange={(event) => writeTitle(event.target.value)}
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
              returning.current = true;
              event.currentTarget.blur();
            }
          }}
          ref={attachHistory}
          rows={1}
          value={shown}
        />
      ) : null}
    </div>
  );
}
