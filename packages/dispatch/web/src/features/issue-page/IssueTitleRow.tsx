import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, useEffect, useId, useLayoutEffect, useRef, useState } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { bgTransparent, borderStrongHover, focusBorder } from "../../theme/classes";
import { borderTransparent, focusVisibleRing, pageInkText } from "../../theme/shell-classes";
import { SHARED_CONTROL_LABELS } from "../issue/shared-page-words";
import { authorText } from "../issue/text-marks";
import type { IssueDrafts } from "../issue/useIssueDrafts";

/** Edit title, the button laid over the title's heading (`IssueTitleRow`), as the header finds
 *  it: the control its keeper falls back on and the one its `e` key clicks. */
export const EDIT_TITLE_BUTTON = `button[aria-label="${SHARED_CONTROL_LABELS.edit_title}"]`;

/** Edit title's look, the same on both issue pages (`IssueTitleRow`, today's `IssueHeader`): the
 *  design language's one control height, laid at the start of the heading's box, drawn only
 *  while it holds the focus. */
export const EDIT_TITLE_CONTROL = `ds-control absolute! top-0 left-0 h-9 w-9 cursor-text rounded-md border opacity-0 outline-none focus-visible:opacity-100 focus-visible:ring-2 layout-md:h-7 layout-md:w-7 ${borderTransparent} ${focusVisibleRing}`;

/**
 * Row two of the header: the issue's title, which is the issue as a person names it, and the
 * editor it becomes when the reader asks for it: Edit title, a button laid over the heading,
 * pressed by a click, Enter or Space, or the header's `e` key, which clicks that button
 * (`useHeaderKeys.ts`).
 *
 * The heading holds the title and takes no Tab stop and no press. The button laid over its box
 * is the control, and a screen reader reads it as "Edit title, button", with the title as its
 * description. A heading that took a Tab stop and opened the editor would be a control with no
 * role and no name (WCAG 2.2, 4.1.2), so the heading takes neither. The button shows no text of
 * its own, since a button that showed the title under the name "Edit title" would leave its
 * visible words out of its name (WCAG 2.5.3, Label in Name). It stands beside the heading in the
 * row's one cell and not inside it, since a heading's name is computed from what it holds, a
 * button's `aria-label` included. It takes the heading's whole box and draws what the heading
 * drew there - the hover rule and the text cursor - and the page's focus ring, so the row looks
 * as the prototype draws it and the heading keeps its box and its type to the pixel. A closed
 * issue's title edits nothing, so it is the heading alone.
 *
 * The type is the prototype's `.title`: 600 weight, 20 px on 28 px at every width. The title is
 * drawn whole and wraps; nothing cuts it, however long it is (the design's 11.1 row 2, and
 * 11.7: a long title makes the header taller). It keeps that size while the identity block is
 * stuck to the top of the screen, as the approved picture of the scrolled page draws it.
 *
 * The heading and the editor are one box. Both sit in one grid cell, and while the reader
 * edits, the heading stays in that cell unseen, holding the draft, so the editor - a `textarea`
 * with the heading's font and wrapping - is exactly the heading's size at every length and the
 * reader reads the whole title as they write it. An `<input>` was one line whatever the title:
 * ending the edit of a title that wraps grew the row back by a line between the mousedown that
 * blurred the input and the mouseup, so the press on a control under the title landed on
 * nothing.
 *
 * Escape and Enter end the edit from the keyboard, and give the focus back to Edit title, the
 * button the reader opened the editor from, so the keyboard reader is where they were. A focus
 * alone never opens the editor, only the button's own activation does: the page gives the focus
 * back to the button on its own - Details closing onto the control that opened it, a return to
 * the window - and an editor opened then would change the page on a focus (WCAG 2.2, 3.2.1 On
 * Focus) and take the next shortcut key as text of the title.
 */
export function IssueTitleRow({
  condensed = false,
  drafts,
  isClosed,
}: {
  /** Whether the header has scrolled away and the band that stays draws the title: one line,
   *  cut, beside the issue's key (the design's 11.1, the paragraph under the table). */
  condensed?: boolean;
  drafts: IssueDrafts;
  isClosed: boolean;
}): ReactNode {
  const [editing, setEditing] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  const editButton = useRef<HTMLButtonElement>(null);
  // The heading's `id`, which Edit title is described by.
  const headingId = useId();
  // Edit title, while it is drawn: the issue is open and its title is not being edited.
  const editor = useRef<HTMLTextAreaElement | null>(null);
  // Set by a key that ends the edit, and read once Edit title is drawn again: the focus goes
  // back to it.
  const returning = useRef(false);
  // The draft a switch or a hide of this edit sent or queued since the reader last changed it,
  // trimmed as it went, or null: a change the reader makes clears it (the editor's `onChange`),
  // and so does the next edit (`openEdit`). A draft goes once: once it has gone (`went`), neither
  // a later switch or hide nor the end of the edit sends it again, which `requestTitleSubmit`
  // would do after its write was refused or stopped. A draft still queued (`titleQueued`) has
  // not gone: after the write ahead of it is refused nothing drains it, so the next switch or
  // hide, or the end of the edit, sends it. A text the reader writes after that is theirs to
  // send, though it may be the same text: another reader's write can have changed the title
  // since, and the draft, the issue's once its write landed, took that title.
  const sent = useRef<string | null>(null);
  // Whether this edit's draft has gone: it is the draft a switch or a hide sent or queued, and
  // it no longer waits queued behind another write.
  const went = () => drafts.title.trim() === sent.current && !drafts.titleQueued;
  // The editor's text as the reader last wrote it in this edit. The draft takes that text trimmed
  // as a switch or a hide sends it with the edit open, since every end trims. While the draft is
  // the reader's text trimmed, the editor and the heading under it hold the reader's text, so the
  // editor's value does not change under them: a space typed before the next word stays, and the
  // caret stays where it was.
  const [written, setWritten] = useState("");
  const shown = editing && written.trim() === drafts.title ? written : drafts.title;
  const openEdit = () => {
    sent.current = null;
    setWritten(drafts.title);
    setEditing(true);
  };
  useEffect(() => {
    if (editing || !returning.current) return;
    editButton.current?.focus({ preventScroll: true });
    returning.current = false;
  }, [editing]);
  // The editor takes the focus once, as the edit opens. Focused at every render, it took the
  // focus back from a control the page's code had moved it to while the reader was away, and the
  // edit then stayed open as they came back.
  useLayoutEffect(() => {
    if (editing) editor.current?.focus();
  }, [editing]);

  // Sends a changed draft while the reader is away, and leaves the edit open with their text and
  // caret (decision 295): today's page sends the draft as the window loses the focus, and a tab
  // the browser discards, a tab closed while away or a close of the issue elsewhere would lose it.
  // A draft is changed when it is not empty once trimmed, and differs once trimmed from the title
  // it is judged against - the title of the write still out while one is, else the issue's
  // (`titleDirty`). A changed draft that has gone (`went`) is not sent again; one a switch only
  // queued, behind a write Dispatch then refused, is sent by the next switch or hide. An empty
  // draft sends nothing and says nothing while the reader is away: its "Title is required."
  // waits for the end of the edit.
  const sendAway = () => {
    const draft = drafts.title.trim();
    if (isClosed || !drafts.titleDirty || draft === "" || went()) return;
    if (drafts.requestTitleSubmit()) sent.current = draft;
  };
  // Ends the edit as the editor's blur does: the draft is sent unless it has gone (`went`).
  const endEdit = () => {
    if (!went()) drafts.requestTitleSubmit();
    setEditing(false);
  };
  // Read through a ref by the page's listeners below, which are taken once for the edit, so the
  // draft is sent, and the edit ends, with the draft and the issue as they stand at that moment.
  const latest = useRef({ endEdit, sendAway });
  useLayoutEffect(() => {
    latest.current = { endEdit, sendAway };
  });
  useEffect(() => {
    if (!editing) return;
    const view = heading.current?.ownerDocument.defaultView;
    if (view == null) return;
    // A switch to another window leaves the edit open (the editor's blur below), and the page's
    // own code can move the focus while the reader is away with no blur reaching the editor:
    // Chromium sends none while the page has no focus. An editor that no longer holds the focus
    // as the reader comes back ends the edit as its blur would have.
    const returned = () => {
      if (view.document.activeElement !== editor.current) latest.current.endEdit();
    };
    // A page hidden with the edit open sends a changed draft as a switch's blur does: a phone
    // that hides the page may send the editor no blur. A hide and a blur of the same draft send
    // it once (`sent`).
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
  // An issue closed while its title is edited, as an event's refresh can close it while the
  // reader is away, takes no title (`useIssueDrafts` refuses one), and its disabled editor would
  // hold a draft nothing ends: the edit ends and drops the draft. A draft a switch sent went with
  // its write, so what is dropped is a change made after that send, and while that write is out
  // the heading reads its title, the title the issue is about to hold (decision 316). Dispatch
  // refuses that write if the close reached it first, and the draft left then is a title the
  // issue never got: it is dropped as well, and the heading reads the issue's title.
  useEffect(() => {
    if (!isClosed) return;
    if (editing || drafts.titleDirty) drafts.discardTitle();
    setEditing(false);
  }, [drafts, editing, isClosed]);

  // The design language's page title, 20 px on 28 px at every width (dispatch://INFRA-6758 R2).
  const type = "text-xl leading-7";
  // The box both views share, to the pixel: the font, the wrapping and the rule the editor
  // draws on focus, which the heading keeps transparent and Edit title, laid over the heading's
  // box, draws on hover. The rule and the padding inside it are 5 px on each side and 1 px above
  // and below, which the wrapper's negative margins take back, so the words have the header's
  // whole column - 362 px at 390 px, the prototype's own - and the row is the prototype's
  // height: 2 px above the words and none below.
  const box = `[grid-area:1/1] min-w-0 rounded-md border px-1 font-semibold tracking-[-0.012em] whitespace-pre-wrap [overflow-wrap:anywhere] ${type} ${pageInkText}`;
  // In the band that stays once the header has scrolled away, the title is one line, cut, with
  // its whole text in the heading itself: the band keeps the key and the title on one line (the
  // design's 11.1, the paragraph under the table), and the title drawn whole there made the
  // band 68 px tall at 1440 px and 96 px at 1024 px, where it wrapped onto two lines
  // (`sidebar-1196-new-1440x900-whole-2.png`). A reader editing the title is at the page's top,
  // so the cut is the heading's alone and never the editor's.
  const slim = condensed && !editing ? "overflow-hidden text-ellipsis whitespace-nowrap!" : "";

  return (
    <div className={`relative -mx-1 grid min-w-0 ${condensed ? "min-[761px]:flex-1" : ""}`}>
      {/* The heading holds the title and is no control: a press on it opens the editor (the
          design's 11.1 row 2), and it takes no Tab stop and answers no key of its own. Edit
          title below is the control the keyboard and a voice reader reach, since a heading
          that took a Tab stop and opened the editor itself would be a control with no role
          (WCAG 2.2, 4.1.2). A closed issue's title is a heading alone.
          biome-ignore lint/a11y/useKeyWithClickEvents: Edit title below takes the Tab stop and
          the keys for this press; a key handler here would make the heading a second control. */}
      <h1
        aria-hidden={editing ? true : undefined}
        className={`${box} ${slim} ${borderTransparent} ${editing ? "invisible" : ""} ${
          isClosed ? "" : `cursor-text ${borderStrongHover}`
        }`}
        id={headingId}
        onClick={isClosed || editing ? undefined : openEdit}
        ref={heading}
        {...authorText}
      >
        {/* A trailing space or an empty draft still holds a line, as the editor does. */}
        {shown === "" || shown.endsWith(" ") ? `${shown}\u200b` : shown}
      </h1>
      {isClosed || editing ? null : (
        // Edit title, the control the keys and a voice reader name (`EDIT_TITLE_BUTTON`), at
        // the design language's one control height (Part 3, 15.1) at the start of the heading's
        // own cell: a press on the title itself lands on the heading, which opens the same
        // editor, so the control takes no room of its own and hides none of the title. It holds
        // no words: its name is its label and the heading's words are its description.
        //
        // It stands out of the row's flow, at the row's own start corner, so that the row is the
        // heading's line box and nothing else: below a 768 px frame the control is 36 px and one
        // line of the title 30 px (20 px on 28 px in its 1 px rule), and a control sharing the
        // heading's grid cell made that cell 36 px, which spent 6 px no part of the design's
        // spacing scale names and made the band that stays 82 px at 761 px against the design's
        // 76 px (Part 3, 15.1 and 11.1 row 2). `!` wins over the shared control's own
        // `position: relative`, which every design control takes under a coarse pointer so that
        // its 44 px press square can hang off it (`styles.css`); the square is this control's
        // all the same, since an absolutely placed box is a containing block too.
        <button
          aria-describedby={headingId}
          aria-label={SHARED_CONTROL_LABELS.edit_title}
          className={EDIT_TITLE_CONTROL}
          data-edit-title=""
          onClick={openEdit}
          ref={editButton}
          type="button"
        />
      )}
      {editing ? (
        // One line of text that holds no markup, so this box takes no reference picker:
        // `issue-title` in `DISPATCH_WRITING_BOXES` says why.
        <textarea
          aria-describedby={drafts.titleError === null ? undefined : "issue-title-help"}
          aria-label="Issue title"
          className={`${box} resize-none overflow-hidden outline-none ${borderTransparent} ${bgTransparent} ${borderStrongHover} ${focusBorder}`}
          disabled={isClosed}
          maxLength={ISSUE_TITLE_MAX}
          onBlur={(event) => {
            // A switch to another window or tab blurs the editor but leaves it the page's focused
            // element, and the browser focuses it again as the reader comes back: they have not
            // left the editor, so the edit stays open with their text and caret, and leaves the
            // press alone. A changed draft is sent all the same (`sendAway`).
            if (!event.currentTarget.ownerDocument.hasFocus()) {
              sendAway();
              return;
            }
            endEdit();
          }}
          // A title is one line of words: a line break typed or pasted is a space.
          onChange={(event) => {
            const next = event.target.value.replace(/\s*\n\s*/gu, " ");
            sent.current = null;
            setWritten(next);
            drafts.writeTitle(next);
          }}
          onKeyDown={(event) => {
            if (inputMethodKey(event)) return;
            if (event.key === "Escape") {
              // Puts back the issue's title, or while a write is out the title it carries, which
              // the issue is about to hold (decision 316).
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
          ref={editor}
          rows={1}
          value={shown}
        />
      ) : null}
    </div>
  );
}
