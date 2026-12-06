import { type FormEvent, type ReactNode, type RefObject, useEffect, useRef } from "react";
import { Link } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { pageFailedText, pageField, pageHeaderControl } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { focusOnDocument } from "../shell/roving";
import { FormActions } from "./IssueFieldForms";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { ROW_LINK } from "./row-references";
import { firstUsable } from "./usable-control";
import { ISSUE_LINK_LISTS, type IssueLinkKind, type IssueLinksWrite } from "./useIssueLinks";

/** The issues `value` names, in the order they were typed, with every repeat and blank dropped:
 *  what a reader types into a list's editor as the model's own list. */
function issueKeysIn(value: string): readonly string[] {
  const keys = value
    .split(/[\s,]+/u)
    .map((key) => key.toUpperCase())
    .filter((key) => key !== "");
  return [...new Set(keys)];
}

/**
 * One list of issues this issue names (`kind`), in its row of Details beside the repository and
 * the components, which carries the label: the issues it waits on to start (`blocked_by`), or the
 * issues it merges after (`merge_after`). Every issue in the list as a link to it with its title
 * after it, and one control that opens the editor for them - the same control whether the list
 * holds nothing or five, so a set value can be changed and cleared and not only set once.
 *
 * On a closed issue the row draws its control only for a merge order the issue holds. Dispatch
 * takes no write of a closed issue's lists but the clearing of its merge order, which the issue's
 * reopen can need, and the editor says its refusal of any other list as it says every refusal.
 *
 * The editor is here, where the value is, as the repository's and the components' are. It
 * stays open until Dispatch answers and says there what it refused - a key it has no issue
 * for, the issue itself, a merge order its repository's merge window does not enforce, or a
 * merge order on a closed issue - in the page's own sentence with the key in it
 * (`BLOCKED_BY_REFUSALS`, `MERGE_AFTER_REFUSALS`), with the keys the reader typed still in the
 * box, so a refused list is mended rather than retyped (`useIssueLinks.ts`).
 *
 * While that save is out nothing closes the editor: Cancel is held, and drawn so, and Escape is
 * refused, because a reader who closed it a moment before the refusal landed would be shown no
 * refusal at all. Opening the editor forgets the last refusal, so the one drawn is always the
 * one the reader is looking at.
 *
 * Whether the editor is open, the list typed into it and its write are its row's
 * (`IssueMargin.tsx`'s `IssueLinksRow`), handed down here. A closed section of Details keeps its
 * rows on the page, hidden, so a reader who closes Development while a save is out still finds
 * the editor, the list they typed and the refusal that landed meanwhile when they open it again.
 */
export function IssueLinksControl({
  draft,
  editing,
  focusFallback,
  issue,
  kind,
  onDraft,
  onEditing,
  titleOf,
  write,
}: {
  /** The list typed into the editor. */
  draft: string;
  /** Whether the editor is open. */
  editing: boolean;
  /** Where the focus goes as the editor closes when the row holds nothing that takes it: on a
   *  closed issue whose list holds none, the row draws no control and no issue. */
  focusFallback?: RefObject<HTMLElement | null>;
  issue: IssueDetails;
  /** Which of the issue's lists this is. */
  kind: IssueLinkKind;
  onDraft: (draft: string) => void;
  onEditing: (editing: boolean) => void;
  /** The title of the issue `key`, once Details has read it. */
  titleOf: (key: string) => string | undefined;
  /** The write that saves the list (`useIssueLinks`), which closes the editor on a landing. */
  write: IssueLinksWrite;
}): ReactNode {
  const list = ISSUE_LINK_LISTS[kind];
  const linked = issue[kind] ?? [];
  const input = useRef<HTMLInputElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const row = useRef<HTMLDivElement>(null);
  // Whether the editor was open at the last commit, so that its close - by Cancel, by Escape or
  // by a save that lands - is told apart from the row's first draw, with the editor closed.
  const wasEditing = useRef(editing);
  const isClosed = issue.closed_at !== null;
  // A closed issue takes no write of either list but the clearing of its merge order, which its
  // reopen can need. So the row of a closed issue draws its control only for a merge order the
  // issue holds, and its editor saves as an open issue's does.
  const writable = !isClosed || (kind === "merge_after" && linked.length > 0);
  // The editor opens with the issue's own list in it, and the focus in the box: the control
  // that opened it is still on the page, so a reader on the keyboard would otherwise have to
  // find the box themselves. It closes with the focus back on that control, where the focus
  // fell to the document with the box, the one focus the page takes back (`shell/roving.ts`).
  // It passes over a control that takes no press (`usableControl`): where the row draws no
  // control, Blocked by's on a closed issue and Merges after's on a closed issue that holds no
  // order, the focus goes to the first issue in the list, and where the list holds none, to
  // `focusFallback`.
  useEffect(() => {
    const closed = wasEditing.current && !editing;
    wasEditing.current = editing;
    if (closed) {
      if (focusOnDocument()) {
        firstUsable(
          control.current,
          row.current?.querySelector<HTMLElement>("a[href]"),
          focusFallback?.current
        )?.focus();
      }
      return;
    }
    if (editing) input.current?.focus();
  }, [editing, focusFallback]);
  const open = () => {
    write.forgetRefusal();
    onDraft(linked.join(" "));
    onEditing(true);
  };
  // The save holds the editor open: the refusal it may bring is drawn in this form and nowhere
  // else, so a close taken meanwhile would throw it away.
  const close = () => {
    if (!write.pending) onEditing(false);
  };
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    write.save(issueKeysIn(draft));
  };
  return (
    <div className={`flex w-full min-w-0 flex-col gap-1 text-sm ${pageInkText}`} ref={row}>
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        {linked.length === 0 ? (
          <span className={pageQuietText} {...pageChrome}>
            {CONTROL_LABELS.none}
          </span>
        ) : (
          linked.map((key) => <IssueLine issueKey={key} key={key} title={titleOf(key)} />)
        )}
        {!writable || editing ? null : (
          <button
            // The name is the list's own (`details-names.ts`). The add menu reaches Blocked by's
            // control by it rather than drawing a second copy of it (`IssueAddMenu.tsx`).
            aria-label={list.controlName(issue.key, linked.length)}
            className={pageHeaderControl}
            onClick={open}
            ref={control}
            type="button"
            {...pageChrome}
          >
            {linked.length === 0 ? CONTROL_LABELS.add : CONTROL_LABELS.edit}
          </button>
        )}
      </div>
      {editing ? (
        <form
          className="flex min-w-0 flex-wrap items-center gap-2"
          onKeyDown={(event) => {
            // A press that ends an IME composition gives up what the reader was composing, not
            // the editor: the form leaves it alone, unmarked, as the key registry does.
            // Safari's press that ends it, after its compositionend, is the exception: the guard
            // below marks it, so no enclosing Escape takes it either.
            if (event.key !== "Escape") return;
            if (inputMethodKey(event)) {
              // The input method's Escape that arrives after its compositionend (Safari's keyCode
              // 229, `isComposing` false) is marked with preventDefault, so an enclosing Escape that
              // passes over a press already taken leaves it alone too, as the key registry does
              // with every input method's key (`shell/keymap.ts`), and the form is not cancelled.
              // A press still composing is the input method's alone.
              if (!event.nativeEvent.isComposing) event.preventDefault();
              return;
            }
            // Escape anywhere in the editor, its box, its Save or its Cancel, is Cancel's, and is
            // held as Cancel is while the save is out. It is marked taken: the page's own Escape,
            // which closes Details and the phone's Details sheet with it, passes over a press a
            // control has taken (`shell/keymap.ts`, `useDialog.ts`).
            event.preventDefault();
            close();
          }}
          onSubmit={save}
        >
          <input
            aria-describedby={list.helpId}
            aria-label={`Issues ${issue.key} ${list.relation}`}
            className={`w-full rounded-[7px] border px-2 py-1 text-sm outline-none ${pageField}`}
            onChange={(event) => onDraft(event.target.value)}
            placeholder={`${issue.project}-12 ${issue.project}-13`}
            ref={input}
            value={draft}
          />
          <FormActions
            cancel={close}
            saveLabel={write.pending ? ANSWER_LINES.saving_field : list.save}
            saving={write.pending}
            waiting={write.pending}
          />
          {/* What the box takes, drawn rather than left to a placeholder a reader on the
              keyboard never hears. */}
          <span className="sr-only" id={list.helpId} {...pageChrome}>
            {list.help}
          </span>
          {/* What Dispatch refused, where the reader is typing: the page's sentence, with the key
              it is about as the reader's own text; a refusal the page has no sentence for is
              Dispatch's own words. A save the reader stopped is no refusal: it may have been
              saved, and the page says so in its own words, as it says a save that ended in an
              error of its own, which holds no word of Dispatch's. */}
          {write.unansweredLine !== undefined ? (
            <span className={`basis-full text-sm ${pageFailedText}`} role="alert" {...pageChrome}>
              {write.unansweredLine}
            </span>
          ) : write.error === undefined ? null : typeof write.error === "string" ? (
            <span className={`basis-full text-sm ${pageFailedText}`} role="alert" {...authorText}>
              {write.error}
            </span>
          ) : (
            <span className={`basis-full text-sm ${pageFailedText}`} role="alert" {...pageChrome}>
              {write.error.sentence.before}
              {write.error.key === undefined ? null : (
                <span {...authorText}>{write.error.key}</span>
              )}
              {write.error.sentence.after}
            </span>
          )}
        </form>
      ) : null}
    </div>
  );
}

/** One issue in a row of Details: its key, bold, as the way to it, and its title after it (the
 *  prototype's `.lnkrow`). */
export function IssueLine({
  issueKey,
  title,
}: {
  issueKey: string;
  title: string | undefined;
}): ReactNode {
  return (
    <span className="block w-full min-w-0 [overflow-wrap:anywhere]">
      <Link
        className={`dispatch-inline-link mr-1.5 font-semibold ${ROW_LINK} ${pageInkText}`}
        to={buildIssuePath({ key: issueKey, kind: "issue" })}
        {...authorText}
      >
        {issueKey}
      </Link>
      {title === undefined || title === "" ? null : <span {...authorText}>{title}</span>}
    </span>
  );
}
