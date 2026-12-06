import { useQueries } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { dsGhostControlStart } from "../../components/design-controls";
import { RefusableButton } from "../../components/RefusableButton";
import { StatusGlyph } from "../../components/StatusGlyph";
import { usePageWords } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  inputClasses,
  linkHoverText,
  linkText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { blockedByControlName } from "../issue-page/details-names";
import { HELP_LINES } from "../issue-page/page-structure";
import { ANSWER_LINES, BLOCKED_BY_REFUSALS, CONTROL_LABELS } from "../issue-page/page-words";
import { firstUsable } from "../issue-page/usable-control";
import { isIssueStatus, statusLabel } from "../project/board-model";
import { buildIssuePath } from "../refs/page-routes";
import { focusOnDocument } from "../shell/roving";
import { EmptyValue } from "./IssueSidebar";
import type { BlockedByWrite } from "./useIssueBlockedBy";

/** The issues `value` names, in the order they were typed, with every repeat and blank dropped:
 *  what a reader types into the blocked-by editor as the model's own list. */
function issueKeysIn(value: string): readonly string[] {
  const keys = value
    .split(/[\s,]+/u)
    .map((key) => key.toUpperCase())
    .filter((key) => key !== "");
  return [...new Set(keys)];
}

/**
 * The issues of one row of the sidebar's "Where it sits" group - Blocked by, Blocks - each drawn
 * as the design asks: "Blocked by and Blocks: each issue by its status, key, status word and
 * title, 10 then '+N'" (the design's Part 2, 11.2; root R13, "what blocks it and what it blocks
 * with each blocker's title"). On a phone each list shows 3 (11.2).
 *
 * The status, the status word and the title are the issue's own read (`issueQuery`), made for the
 * issues the row shows and for no other: a row that shows 10 of 43 reads 10, and the reader's
 * press on "+N" reads the rest, as the Code group reads the links it shows (11.1 row 5). An issue
 * whose read has not answered is drawn by its key alone, so the list is drawn at once and fills
 * as the reads land.
 */
export function IssueKeyList({
  issueKeys,
  label,
  max,
  name,
}: {
  issueKeys: readonly string[];
  /** The group in words, a plural noun, which ends the "+N" control's name ("blockers"). */
  label: string;
  /** How many entries the row shows before its "+N": 10, and 3 on a phone. */
  max: number;
  /** The group's name for the layout measure (`CappedGroup`). */
  name: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const shown = open ? issueKeys : issueKeys.slice(0, max);
  const reads = useQueries({
    queries: shown.map((key) => ({ ...issueQuery(key) })),
  });
  const drawn = new Map<string, IssueDetails>();
  shown.forEach((key, at) => {
    const issue = reads[at]?.data;
    if (issue !== undefined) drawn.set(key, issue);
  });
  if (issueKeys.length === 0) return <EmptyValue>None</EmptyValue>;
  return (
    <CappedGroup
      className="flex min-w-0 flex-col items-start gap-1"
      label={label}
      max={max}
      name={name}
      onOpenChange={setOpen}
      open={open}
    >
      {issueKeys.map((key) => (
        <IssueKeyLine issue={drawn.get(key)} issueKey={key} key={key} />
      ))}
    </CappedGroup>
  );
}

/** One issue of such a row: its status as the page's one icon, its key, its status word and its
 *  title, whole, as one link to the issue. While its read has not answered it is its key alone.
 *  The sidebar's Parent row draws its own issue with it (`IssueHeaderForms`), so every issue of
 *  the sidebar reads as one unit (the design's Part 5, 21.2 rule 5). */
export function IssueKeyLine({
  issue,
  issueKey,
}: {
  issue: IssueDetails | undefined;
  issueKey: string;
}): ReactNode {
  // Inside `NoTooltips` each text carries one of the page's two marks (R21): the issue's key
  // and its title are the issue's own words, its status word is the page's.
  const page = usePageWords();
  return (
    <Link
      // The mark stands beside the entry's first line, never beside its second: below 80 rem
      // under a finger every link is an inline flex box centred on its own box
      // (`styles.css`), which put each mark beside the middle of a wrapped title
      // (`sidebar-1196-new-390x844-whole-2.png`; the triage's item 37), so the line holds its
      // own alignment there too. The 8 px between the mark and the words is the scale's
      // (the design's Part 5, 21.2 rules 1, 2 and 5).
      className={`flex w-full min-w-0 items-start! gap-2 [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
      data-sidebar-issue={issueKey}
      to={buildIssuePath({ key: issueKey, kind: "issue" })}
    >
      {issue === undefined ? null : (
        <StatusGlyph className="mt-0.5" set="chosen" status={issue.status} />
      )}
      <span className="min-w-0" {...page?.authorText}>
        {/* The key is one run and never breaks inside itself: the row drew "INFRA-" over
            "4869", which reads as another issue (`sidebar-1196-new-1440x900-whole-2.png`; the
            triage's item 25; the design's Part 5, 22.4 fault 3). The title beside it gives
            way instead. */}
        <span className="font-semibold whitespace-nowrap" data-issue-key="">
          {issueKey}
        </span>
        {issue === undefined ? null : (
          <>
            <span className={`mx-2 text-xs ${textMutedOnSurface}`} {...page?.pageChrome}>
              {isIssueStatus(issue.status) ? statusLabel(issue.status) : issue.status}
            </span>
            <span className={textPrimaryOnSurface}>{issue.title}</span>
          </>
        )}
      </span>
    </Link>
  );
}

/**
 * The value of the sidebar's Blocked by row: the issues this one waits on, each drawn as
 * `IssueKeyList` draws them, and one control that opens the editor for them - the same control
 * whether the issue waits on nothing or on five, so a set value can be changed and cleared and
 * not only set once (root R13, "nothing becomes read-only"; the design's 11.3, which lists
 * Blocked by among the fields whose editor is one press from the field itself).
 *
 * The editor is here, where the value is, as the parent's and the route's are. It stays open
 * until Dispatch answers and says there what it refused - a key it has no issue for, or the issue
 * itself - in the page's own sentence with the key in it (`BLOCKED_BY_REFUSALS`), with the keys
 * the reader typed still in the box, so a refused list is mended rather than retyped
 * (`useIssueBlockedBy.ts`).
 *
 * While that save is out nothing closes the editor: Cancel is held, and drawn so, and Escape is
 * refused, because a reader who closed it a moment before the refusal landed would be shown no
 * refusal at all. Opening the editor forgets the last refusal, so the one drawn is always the one
 * the reader is looking at.
 *
 * Whether the editor is open, the list typed into it and its write are the page's, handed down
 * here: the sidebar is drawn in one place and moved between three (`IssueOutlinePage`), so a
 * reader who folds it away while a save is out finds the editor, the list they typed and the
 * refusal that landed meanwhile when they open it again.
 */
export function BlockedByControl({
  draft,
  editing,
  issue,
  listMax,
  onDraft,
  onEditing,
  write,
}: {
  /** The list typed into the editor. */
  draft: string;
  /** Whether the editor is open. */
  editing: boolean;
  issue: IssueDetails;
  /** How many issues the row shows before its "+N": 10, and 3 on a phone. */
  listMax: number;
  onDraft: (draft: string) => void;
  onEditing: (editing: boolean) => void;
  /** The write that saves the list (`useIssueBlockedBy`), which closes the editor on a landing. */
  write: BlockedByWrite;
}): ReactNode {
  const blockers = issue.blocked_by ?? [];
  const input = useRef<HTMLInputElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const row = useRef<HTMLDivElement>(null);
  // Whether the editor was open at the last commit, so that its close - by Cancel, by Escape or
  // by a save that lands - is told apart from the row's first draw, with the editor closed.
  const wasEditing = useRef(editing);
  const isClosed = issue.closed_at !== null;
  // The editor opens with the issue's own list in it, and the focus in the box: the control that
  // opened it is still on the page, so a reader on the keyboard would otherwise have to find the
  // box themselves. It closes with the focus back on that control, where the focus fell to the
  // document with the box, the one focus the page takes back (`shell/roving.ts`). It passes over
  // a control that takes no press (`usableControl`): on a closed issue the row draws no control,
  // so the focus goes to the first issue the row waits on.
  useEffect(() => {
    const closed = wasEditing.current && !editing;
    wasEditing.current = editing;
    if (closed) {
      if (focusOnDocument()) {
        firstUsable(control.current, row.current?.querySelector<HTMLElement>("a[href]"))?.focus();
      }
      return;
    }
    if (editing) input.current?.focus();
  }, [editing]);
  const open = () => {
    write.forgetRefusal();
    onDraft(blockers.join(" "));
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
    <div className="flex w-full min-w-0 flex-col gap-1 text-sm" ref={row}>
      <div className="flex min-w-0 flex-col items-start gap-1">
        <IssueKeyList issueKeys={blockers} label="blockers" max={listMax} name="blocked-by" />
        {isClosed || editing ? null : (
          <button
            // The name is `blockedByControlName`'s, the one the new page's own keys and menus
            // reach this control by. The control starts the line, so it hangs its own padding
            // outside it (`dsGhostControlStart`) and its words stand on the value's column
            // rather than 8 px inside it (the design's Part 5, 21.2 rule 1 and 22.4 fault 5;
            // the triage's item 30).
            aria-label={blockedByControlName(issue.key, blockers.length)}
            className={`${dsGhostControlStart} ${textMutedOnSurface}`}
            onClick={open}
            ref={control}
            type="button"
          >
            {blockers.length === 0 ? CONTROL_LABELS.add : CONTROL_LABELS.edit}
          </button>
        )}
      </div>
      {editing ? (
        <form
          className="flex min-w-0 flex-wrap items-center gap-2"
          onKeyDown={(event) => {
            // A press that ends an IME composition gives up what the reader was composing, not
            // the editor: the form leaves it alone, unmarked, as the key registry does. Safari's
            // press that ends it, after its compositionend, is the exception: the guard below
            // marks it, so no enclosing Escape takes it either.
            if (event.key !== "Escape") return;
            if (inputMethodKey(event)) {
              if (!event.nativeEvent.isComposing) event.preventDefault();
              return;
            }
            // Escape anywhere in the editor, its box, its Save or its Cancel, is Cancel's, and is
            // held as Cancel is while the save is out. It is marked taken: the page's own Escape,
            // which closes the phone's sheets, passes over a press a control has taken
            // (`shell/keymap.ts`, `useDialog.ts`).
            event.preventDefault();
            event.stopPropagation();
            close();
          }}
          onSubmit={save}
        >
          <input
            aria-describedby="issue-blocked-by-help"
            aria-label={`Issues ${issue.key} waits on`}
            className={`w-full rounded px-2 py-1 text-sm outline-none ${inputClasses(true)}`}
            onChange={(event) => onDraft(event.target.value)}
            placeholder={`${issue.project}-12 ${issue.project}-13`}
            ref={input}
            value={draft}
          />
          <span className="inline-flex shrink-0 items-center gap-2">
            <RefusableButton
              busy={write.pending ? ANSWER_LINES.saving_field : undefined}
              look="secondary"
              refusal={null}
              type="submit"
            >
              {CONTROL_LABELS.save_blocked_by}
            </RefusableButton>
            <RefusableButton
              look="secondary-compact"
              onPress={close}
              refusal={write.pending ? ANSWER_LINES.saving_field : null}
            >
              {CONTROL_LABELS.cancel}
            </RefusableButton>
          </span>
          {/* What the box takes, drawn rather than left to a placeholder a reader on the keyboard
              never hears. */}
          <span className="sr-only" id="issue-blocked-by-help">
            {HELP_LINES.blocked_by}
          </span>
          {/* What Dispatch refused, where the reader is typing: the page's sentence, with the key
              it is about as the reader's own text; a refusal the page has no sentence for is
              Dispatch's own words. A save the reader stopped is no refusal: it may have been
              saved, and the page says so in its own words, as it says a save that ended in an
              error of its own, which holds no word of Dispatch's. */}
          {write.unansweredLine !== undefined ? (
            <span className={`basis-full text-sm ${dangerText}`} role="alert">
              {write.unansweredLine}
            </span>
          ) : write.error === undefined ? null : typeof write.error === "string" ? (
            <span className={`basis-full text-sm ${dangerText}`} role="alert">
              {write.error}
            </span>
          ) : (
            <span className={`basis-full text-sm ${dangerText}`} role="alert">
              {BLOCKED_BY_REFUSALS[write.error.words].before}
              {write.error.key === undefined ? null : <span>{write.error.key}</span>}
              {BLOCKED_BY_REFUSALS[write.error.words].after}
            </span>
          )}
        </form>
      ) : null}
    </div>
  );
}
