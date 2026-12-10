import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { Ask, InboxRow, IssuePriority } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import { dsGhostControl, MoreIcon } from "../../components/design-controls";
import { StatusGlyph } from "../../components/StatusGlyph";
import { StripText, stripTextLine } from "../../components/strip-text";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { UrgencyWord } from "../../components/UrgencyWord";
import { dsCardHead, pageHairBorder, pageMenu, pagePaperBg } from "../../theme/classes";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import { ASK_CARD_WORDS, ASK_KIND_WORDS, ASK_SNOOZE_WORDS } from "../ask-body/ask-body-words";
import { issuePriority } from "../issue/issue-priority";
import { PriorityControl, type PriorityUrgentMark } from "../issue/PriorityControl";
import { askResolutionBadge } from "../refs/actor";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { askOwnerPath } from "./AskOwnerLink";
import { AssignToMe, useAskAssign } from "./AssignToMe";
import { approvalAnswer } from "./ask-approval-answer";
import { isDecisionAsk } from "./ask-decision";
import type { OwnedAsk } from "./ask-name";
import { askUrgency } from "./ask-urgency";
import { TYPE_GLYPHS } from "./RowMarks";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { SnoozeControl } from "./SnoozeControl";
import { isUnassigned } from "./sections";
import { isIndefinite, isSnoozed } from "./snooze";
import { useControlName } from "./useControlName";

/** Assign to me in a card's head, drawn while nobody holds the ask's issue and while this ask's
 *  own Assign to me write is out or refused: the Inbox holds that write by ask
 *  (`AskAssignWritesProvider`), and its optimistic assignee takes the issue out of
 *  `isUnassigned` at the press, so the control would otherwise go with the reader's hand on it. */
function HeadAssign({
  askId,
  issueKey,
  unassigned,
  viewer,
}: {
  askId: string;
  issueKey: string;
  unassigned: boolean;
  viewer: string;
}): ReactNode {
  const assign = useAskAssign(askId);
  return unassigned || assign.pending || assign.failed ? (
    <span className="ml-auto flex shrink-0">
      <AssignToMe askId={askId} issueKey={issueKey} look="design" viewer={viewer} />
    </span>
  ) : null;
}

/** What a host of the ask card gives its frame's head (dispatch://INFRA-6758, the design's
 *  Part 2, 9.1 and 9.2 rows 1 and 2). */
export interface AskCardHead {
  /** The issue's line: the Inbox's hosts draw it, the issue's own page leaves it out. */
  issueLine: boolean;
  /** The Element Timing name of the owner text, set only by the Inbox reading pane. */
  elementTiming?: string | undefined;
  /** What stands first in the head, before the kind: the drawer's mark checkbox, so the open
   *  row's checkbox stands inside the frame rather than outside its edge (the design's Part 2,
   *  9.1). */
  lead?: ReactNode;
  /** What stands after the issue, before the controls at the right: the drawer's
   *  "‹agent› replied" chip. */
  trail?: ReactNode;
  /** The host's own control, at the end of the head's controls: today's Conversation's Pin,
   *  which stood beside the card in a column of its own, so the card ended 40 px short of the
   *  turn's column and the pin outside its frame (the design's Part 5, 21.2 rule 1; the
   *  triage's item 43). */
  acts?: ReactNode;
  /** The reader, for Assign to me; the Inbox's hosts pass it. */
  viewer?: string;
  /** Assign to me is the Inbox's: a host that draws its cards inside an Inbox's writes
   *  (`AskAssignWritesProvider`) passes this, and the head draws the control. */
  assigns?: boolean;
  /** Whether nobody holds the ask's issue, for a host whose row carries no issue of its own:
   *  the issue page's asks read answers the ask alone, while the Inbox's rows carry the issue
   *  (`isUnassigned`). */
  unassigned?: boolean;
  /** Snooze is the Inbox's: a host that passes this draws it. */
  snoozes?: boolean;
  /** Where "Open page" in the menu goes, which `o` follows (`data-inbox-owner`). */
  openPage?: string;
  /** Whether the host draws this question alone, at the question's own address: its "⋯" is
   *  then named the plain "More", since no second card's menu stands beside it to be told
   *  apart from (Threads' record of a question). Every list of cards leaves it unset, and each
   *  menu there says which question it opens. */
  oneQuestion?: boolean;
  /** What a host knows of the ask's issue that the ask's own read does not carry: a Reply row's
   *  issue and its priority (`ThreadBody`). An Inbox row carries both itself. */
  issue?: { readonly key: string; readonly status?: string; readonly title: string };
  priority?: Pick<InboxRow, "priority" | "priority_from" | "resolved_priority">;
  /** P0's mark in the head's priority, as the page the card stands on draws it in its header
   *  (`PriorityUrgentMark`): the bars on the new issue page, else today's square. */
  urgentMark?: PriorityUrgentMark;
}

export type AskKind = "approval" | "decision" | "question";

/** Which of the three kinds the card is: an approval request, a question asked in a document's
 *  decision block, or a question. */
export function askKind(ask: OwnedAsk): AskKind {
  if (ask.kind === "approval") return "approval";
  return isDecisionAsk(ask) ? "decision" : "question";
}

/** The kind's mark: its glyph in a 20 px square, neutral, the same glyph as the Inbox row's. */
export function KindMark({ kind }: { kind: AskKind }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`inline-flex size-5 shrink-0 items-center justify-center rounded-md border text-xs font-semibold ${pageHairBorder} ${pageMutedText}`}
      data-ask-glyph=""
    >
      {TYPE_GLYPHS[kind]}
    </span>
  );
}

/** The kind with its mark and its word, in 14 px weight 600: the head's first item, and on a
 *  phone the reading view's strip's, beside the item's title (`StripMark`). Inside
 *  `NoTooltips` the word is the page's own (R21), as every word the head draws is. */
export function KindLabel({
  kind,
  compact = false,
}: {
  kind: AskKind;
  compact?: boolean;
}): ReactNode {
  const page = usePageWords();
  const tooltips = useTooltips();
  return (
    <span
      className={`inline-flex h-9 shrink-0 items-center gap-2 text-sm font-semibold layout-md:h-7 ${pageInkText}`}
      data-ask-kind={kind}
      title={compact && tooltips ? ASK_KIND_WORDS[kind] : undefined}
      {...page?.pageChrome}
    >
      <KindMark kind={kind} />
      <span className={compact ? "sr-only" : undefined} data-ask-kind-word="">
        {ASK_KIND_WORDS[kind]}
      </span>
    </span>
  );
}

/** The state a settled ask's head names, or `undefined` while the ask is open: "Answered", or
 *  how it closed ("Declined", "Retracted", "Resolved", "Withdrawn"). An open ask's state is its
 *  turn line's ("Waiting on you"), which the body draws, so the head names none
 *  (dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be, CR-1). */
export function askStateWord(ask: Pick<Ask, "resolution" | "state">): string | undefined {
  if (ask.state === "open") return undefined;
  return ask.resolution === undefined
    ? ASK_CARD_WORDS.answered
    : askResolutionBadge(ask.resolution);
}

/** The state of a settled ask, 12 px weight 600 in the ink, where the urgency word stands while
 *  it is open: the one place the card names it (CR-1), so the record under it draws no badge
 *  (CR-3). `version` follows the words, a value of its own: "Approved v19". */
function StateWord({
  state,
  version,
  word,
}: {
  state: string;
  version?: number;
  word: string;
}): ReactNode {
  const page = usePageWords();
  return (
    <span
      className={`inline-flex h-9 shrink-0 items-center text-xs font-semibold layout-md:h-7 ${pageInkText}`}
      data-ask-state={state}
      {...page?.pageChrome}
    >
      {version === undefined ? (
        word
      ) : (
        <>
          <span className="whitespace-pre">{`${word} `}</span>
          <span {...page?.authorText}>{`v${version}`}</span>
        </>
      )}
    </span>
  );
}

/** An issue as one unit and one link: its status icon (no word beside it, R2), its key, which
 *  never breaks, and its title on one line, cut after a whole word with "…" where the line
 *  cannot hold it. The whole key and title are the link's title, so a host that cuts the unit
 *  keeps them one hover away. The same unit stands in the card's head and the Inbox row.
 *
 *  The unit is a flex row of its own, and the title alone is clamped: below 1280 px under a
 *  finger every link is a flex box (`styles.css`), whose display beat a clamp on the link itself,
 *  so the title wrapped into a narrow column beside the key, five lines deep (the owner's finding
 *  of 2026-11-30 16:03Z, "That looks totally broken"; c-fixes row 16). The unit clips what the
 *  clamp hides: a clamped line is still drawn in the box tree, and its words stood under the
 *  head's own controls where the head wraps (the row that no badge of the head overlaps the
 *  title). The key holds the space after it as a no-break space, so the two never draw as one
 *  word there.
 *
 *  `onStrip` is the phone strip's form alone (`inbox/PhoneReadingView.tsx`): there the unit
 *  shares one 44 px line with the item's marks and three controls, and a clamped title hides a
 *  line of its own, which the strip's one rule forbids - no part of a letter is drawn cut. On
 *  the strip the unit is the strip's own wrapping line (`components/strip-text.tsx`): the key
 *  is drawn whole, as it is everywhere else, and the title goes through `StripText`, which
 *  holds it to its first letter and an ellipsis or moves it to the line the strip clips. The
 *  room for the key is the strip's to find: the issue's cell is never narrower than the key
 *  (`StripTitle`'s floor), and the status icon and the marks beside it give way first (the
 *  triage's item 3; a key cut to "IN…" names no issue at all). Its own type is the item's, so
 *  the measurements inside it measure the title as it is drawn. Everywhere else the title
 *  alone is clamped (row 16 of `e2e/header-ask-card.e2e.ts`). */
export function IssueUnit({
  className = "",
  elementTiming,
  issueKey,
  onStrip = false,
  status,
  title,
}: {
  className?: string;
  /** The Element Timing name of the issue key's text. */
  elementTiming?: string | undefined;
  issueKey: string;
  /** The phone strip's form: the key stays whole, and the title goes through `StripText`, cut
   *  on one line rather than clamped. */
  onStrip?: boolean;
  status?: string | undefined;
  title: string;
}): ReactNode {
  // Inside `NoTooltips` (the new issue page) the link sets no `title`: the page is that issue,
  // and a cut title is read from the page's own header rather than from a tooltip.
  const tooltips = useTooltips();
  return (
    <Link
      className={`${onStrip ? `${stripTextLine} items-center` : "flex min-w-0 items-center overflow-hidden"} text-sm hover:underline ${className}`}
      data-issue-unit={issueKey}
      title={tooltips ? `${issueKey} ${title}` : undefined}
      to={buildIssuePath({ key: issueKey, kind: "issue" })}
    >
      {status === undefined ? null : onStrip ? (
        // On the strip the status gives way before the key: the 44 px line already holds four
        // controls and the item's mark, and at 390 px beside a mark of about 110 px it leaves
        // the issue 30 px - less than the icon and the key together. The icon's box, its space
        // with it, is what shrinks (`shrink-[999]`), so the key keeps its own floor and the
        // status is drawn wherever the line has room for it.
        <span className="flex min-w-0 shrink-[999] overflow-hidden">
          <StatusGlyph className="mr-2 shrink-0 align-[-3px]" set="rings" status={status} />
        </span>
      ) : (
        <StatusGlyph className="mr-2 shrink-0 align-[-3px]" set="rings" status={status} />
      )}
      {/* The key is drawn whole wherever the unit stands, the strip's 44 px line included: the
          strip holds the room for it (`StripTitle`'s floor is the key), and what gives way
          beside it is the status icon, the title, and the marks before them (the triage's
          item 3). A key cut to "IN…" names no issue at all. */}
      <span
        className={`shrink-0 whitespace-nowrap ${pageMutedText}`}
        {...{ elementtiming: elementTiming }}
      >{`${issueKey}\u00a0`}</span>
      {onStrip ? (
        <StripText className={`font-medium ${pageInkText}`}>{title}</StripText>
      ) : (
        <span className={`line-clamp-1 min-w-0 flex-1 font-medium ${pageInkText}`}>{title}</span>
      )}
    </Link>
  );
}

/** The copy handles `AskMoreMenu` draws for a question a session asked: the session's id, the
 *  title it gave itself and its tmux target. A person's question has none. */
export function sessionHandles(
  author: Ask["author"]
): { id: string; title?: string; tmux?: string } | undefined {
  if (author.kind !== "session") return undefined;
  return {
    id: author.id,
    title: author.origin?.session_title?.trim() || undefined,
    tmux: author.origin?.tmux ?? undefined,
  };
}

/** The "⋯" menu: Assign to me where the head's line has no room for it, Open page, and the copy
 *  handles that stood on a line of their own under the body - the reference, and a session's id,
 *  title and tmux target. It is drawn closed as `hidden`, so the Inbox's `o` and `y` still find
 *  Open page and the copy control in it. Where several cards stand together it is named after
 *  the question it belongs to, as Snooze and every other control of a row is
 *  (`useControlName`): the phone's reading view draws its own More beside this one, and two
 *  controls called "More" would name the same thing twice. A host that draws one question
 *  alone, at that question's own address, draws the plain "More" (`AskCardHead.oneQuestion`):
 *  there is no second question for it to be told apart from.
 *
 *  It is exported for the one host that draws the card with no frame head of its own: a
 *  question inside a document's decision block, whose header mounts this menu so that the
 *  session's copy handles stay one press away there too (`doc/AskBlockCard.tsx`; the design's
 *  Part 2, 9.3 row 12 and 9.4; step 9's review, fix 26). */
export function AskMoreMenu({
  assign,
  label,
  namesQuestion,
  openPage,
  reference,
  sessionAuthor,
}: {
  assign: ReactNode;
  label: string;
  /** Whether the menu's name says which question it opens. */
  namesQuestion: boolean;
  openPage: string | undefined;
  reference: DispatchReferenceRoute | undefined;
  sessionAuthor: { id: string; title?: string; tmux?: string } | undefined;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const box = useRef<HTMLSpanElement>(null);
  // Where Copy reference says "Copied" while the menu is shut: `y` copies through the control
  // inside the hidden menu, so its status is drawn here, under "⋯", where the reader sees it and
  // a screen reader hears it. It stands over the card rather than beside the control, so no
  // control moves for the 1.5 s it shows; with the menu open the status stays in its row. The
  // live region is on the page before a copy, so its words are announced when they come. It is
  // named as the status of that copy, and not as the copy control, which "Copy reference" names.
  const [statusHost, setStatusHost] = useState<HTMLSpanElement | null>(null);
  // Inside `NoTooltips` (the new issue page) the control sets no `title`: its `aria-label`
  // names it, and the page says in words what a tooltip would.
  const tooltips = useTooltips();
  useEffect(() => {
    if (!open) return;
    const close = (event: PointerEvent) => {
      if (event.target instanceof Node && box.current?.contains(event.target)) return;
      setOpen(false);
    };
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      event.stopPropagation();
      setOpen(false);
    };
    document.addEventListener("pointerdown", close);
    document.addEventListener("keydown", closeOnEscape, true);
    return () => {
      document.removeEventListener("pointerdown", close);
      document.removeEventListener("keydown", closeOnEscape, true);
    };
  }, [open]);
  if (
    assign === null &&
    openPage === undefined &&
    reference === undefined &&
    sessionAuthor === undefined
  ) {
    return null;
  }
  const name = namesQuestion ? `More for ${label}` : "More";
  return (
    <span className="relative inline-flex" ref={box}>
      <button
        aria-controls={panelId}
        aria-expanded={open}
        aria-label={name}
        className={dsGhostControl}
        data-ask-more=""
        onClick={() => setOpen((was) => !was)}
        title={tooltips ? name : undefined}
        type="button"
      >
        <MoreIcon />
      </button>
      <span
        className={`${pageMenu} right-0 gap-1 text-sm ${pageInkText}`}
        data-ask-more-menu=""
        hidden={!open}
        id={panelId}
      >
        {assign === null ? null : <span className="flex px-2">{assign}</span>}
        {openPage === undefined ? null : (
          // A thread's own page can be an agent's live conversation, which the workspace opens
          // in its pane rather than over the page (`WorkspaceLink`, #6988): the menu's item is
          // the one Open page the thread's head draws, where the column's head drew it before.
          <WorkspaceLink
            className="rounded-md px-2 py-1 hover:underline"
            data-inbox-owner=""
            to={openPage}
          >
            Open page
          </WorkspaceLink>
        )}
        {reference === undefined ? null : (
          <span className="flex items-center justify-between gap-2 px-2">
            Copy reference
            <CopyRefButton route={reference} statusIn={open ? undefined : statusHost} />
          </span>
        )}
        {sessionAuthor === undefined ? null : (
          // "Copy ID" and "Copy title" name an act, as "Open page" and "Copy reference" above
          // them do, so they are rows of this menu and not 12 px blue monospace links; the
          // tmux target draws the value it copies, so it keeps the value's own face (the
          // design's Part 5, 21.2 rules 4, 7 and 9; the triage's item 48).
          <span className="flex flex-wrap items-center gap-2 px-2">
            <CopyButton look="row" value={sessionAuthor.id} what="session ID">
              Copy ID
            </CopyButton>
            {sessionAuthor.title === undefined ? null : (
              <CopyButton look="row" value={sessionAuthor.title} what="session title">
                Copy title
              </CopyButton>
            )}
            {sessionAuthor.tmux === undefined ? null : (
              <CopyButton value={sessionAuthor.tmux} what="tmux target">
                {sessionAuthor.tmux}
              </CopyButton>
            )}
          </span>
        )}
      </span>
      <span
        aria-label="Reference copy status"
        className={`pointer-events-none absolute top-full right-0 z-30 mt-1 rounded-md border px-2 py-1 whitespace-nowrap empty:hidden ${pageHairBorder} ${pagePaperBg}`}
        data-ask-copy-status=""
        ref={setStatusHost}
        role="status"
      />
    </span>
  );
}

/**
 * The ask card's frame head (dispatch://INFRA-6758; the design's Part 2, 9.2 rows 1 and 2, with
 * the owner's requests of R2): one line of the design language's controls, 36 px and 28 px from
 * `layout-md` (the width of the frame the card stands in on the new issue page, and the
 * window's elsewhere), 8 px above and below. From the left: the kind with its mark, then the
 * urgency word while the ask is open and the state word once it is settled ("Answered",
 * "Declined"), the issue's priority beside it (R2: "those should be in the same spot"), and
 * where the host draws it the issue as one unit, cut to the line's room so the head stays one
 * line (R2: the head "still takes up too much vertical space"); at the right end Assign to me
 * while nobody holds the issue, Snooze while the ask is open, and the "⋯" menu. The head is the
 * card's own: it replaces the reading pane's head line and the urgency tab over the card's
 * edge, so nothing is drawn twice.
 *
 * The state stands here and nowhere else in the card, and the urgency and Snooze stand only
 * while the ask is open: a settled question is neither urgent nor deferrable, and its record
 * draws no badge beside this word (CR-1, CR-3 and CR-5 of
 * dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be; c-fixes row 22).
 *
 * In the Inbox drawer, whose head is narrower than 28 rem, the issue takes a line of its own
 * under that one, with Assign to me at its end. In the Inbox's phone reading view the head is
 * the one 36 px line and nothing else: the strip over the card carries the issue, and Assign to
 * me stands in the "⋯" menu, since the measured line holds 286 px of controls in 302 px and
 * Assign to me needs 44 px more (the owner's finding of 2026-11-30 16:03Z, c-fixes rows 1 and
 * 15; INFRA-6758's architect, Verification v25). Once snoozed, the snooze in words stands under
 * the controls below `layout-md`, since Snooze shows its clock alone there (design 9.2 row 3). The
 * head is the card's actions line as well (`data-ask-card-actions`): one line holds them, so no
 * second line of actions stands under the question.
 */
export function AskFrameHead({
  ask,
  head,
  reference,
}: {
  ask: OwnedAsk;
  head: AskCardHead;
  reference: DispatchReferenceRoute | undefined;
}): ReactNode {
  const kind = askKind(ask);
  const frameRef = useRef<HTMLDivElement>(null);
  const [compactKind, setCompactKind] = useState(false);
  // Apply the design's phone rule to the head's actual available width: a kind label that
  // cannot fit becomes its existing mark, with its full name still accessible. Measure the
  // original word even while it is visually hidden, so the switch has no guessed breakpoint
  // or feedback loop, and the word returns as soon as the full row fits again.
  useLayoutEffect(() => {
    const frame = frameRef.current;
    if (kind !== "approval" || frame === null) return;
    const label = frame.querySelector("[data-ask-kind]");
    const word = label?.querySelector("[data-ask-kind-word]");
    const mark = label?.querySelector("[data-ask-glyph]");
    const labels = label?.parentElement;
    const controls = frame.querySelector("[data-ask-head-controls]");
    if (
      label === null ||
      label === undefined ||
      word === null ||
      word === undefined ||
      mark === null ||
      mark === undefined ||
      labels === null ||
      labels === undefined ||
      controls === null
    )
      return;
    const range = document.createRange();
    const read = () => {
      if (frame.clientWidth === 0) return;
      range.selectNodeContents(word);
      const fullLabel =
        mark.getBoundingClientRect().width +
        (Number.parseFloat(getComputedStyle(label).columnGap) || 0) +
        range.getBoundingClientRect().width;
      const children = [...labels.children].filter(
        (part) => part.getBoundingClientRect().width > 0
      );
      const labelsWidth =
        children.reduce(
          (width, part) =>
            width + (part === label ? fullLabel : part.getBoundingClientRect().width),
          0
        ) +
        Math.max(0, children.length - 1) *
          (Number.parseFloat(getComputedStyle(labels).columnGap) || 0);
      const style = getComputedStyle(frame);
      const room =
        frame.clientWidth -
        Number.parseFloat(style.paddingLeft) -
        Number.parseFloat(style.paddingRight);
      const needed =
        labelsWidth +
        controls.getBoundingClientRect().width +
        (Number.parseFloat(style.columnGap) || 0);
      setCompactKind(needed > room + 0.5);
    };
    read();
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(read);
    for (const part of [frame, labels, controls, word]) observer?.observe(part);
    document.fonts?.addEventListener("loadingdone", read);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", read);
    };
  }, [kind]);
  // The Inbox's phone reading view: the strip over the card carries the item's issue, and the
  // head's one 36 px line has room for the kind, the urgency, the priority, Snooze and "⋯" and
  // no more, so the issue is left to the strip and Assign to me stands in the "⋯" menu (the
  // measured widths at 390 px: the line holds 286 px of controls in 302 px, and Assign to me
  // needs 44 px more; INFRA-6758's architect, Verification v25).
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const row = ask as OwnedAsk & Partial<InboxRow>;
  const issueKey = ask.issue_key;
  const issue = row.issue ?? head.issue;
  const priorityFacts = head.priority ?? row;
  const priorityKnown =
    head.priority !== undefined || "priority" in row || "resolved_priority" in row;
  const priority =
    issueKey === null || !priorityKnown
      ? undefined
      : issuePriority({
          priority: (priorityFacts.priority ?? null) as IssuePriority | null,
          priority_from: priorityFacts.priority_from ?? null,
          resolved_priority: (priorityFacts.resolved_priority ?? null) as IssuePriority | null,
        });
  const sessionAuthor = sessionHandles(ask.author);
  // Snooze is named after the question it defers, as every control of a row is and as the
  // reading column's own head names it (`useControlName`): two asks on one issue are two
  // questions, and a control named after the issue alone says the same thing twice.
  const { name: label } = useControlName(ask, undefined);
  const snoozedUntil = isSnoozed(row) ? (row.snoozed_until ?? null) : null;
  // Whether the ask's issue is closed: its own read where the page holds one - an issue page
  // always does, and a close or a reopen there redraws the card with it - and read nowhere
  // else, so a card of the Inbox's adds no read; else the status the row or the host carries.
  // A closed issue's priority is a value to read, as the header draws it there (the design's
  // Part 2, 11.1 row 4): held, so a press opens no list (the triage's item 71, "P1 ⌄" on a
  // closed issue).
  const heldIssue = useQuery({ ...issueQuery(issueKey ?? undefined), enabled: false }).data;
  const issueClosed =
    heldIssue === undefined ? issue?.status === "done" : heldIssue.closed_at !== null;
  const priorityControl =
    priority === undefined || issueKey === null ? null : (
      <span className="inline-flex shrink-0" data-ask-priority="">
        <PriorityControl
          // A settled card's priority draws no chevron: the card is done asking.
          chevron={ask.state === "open"}
          compact
          disabled={issueClosed}
          issueKey={issueKey}
          priority={priority}
          urgentMark={head.urgentMark}
          variant="design"
        />
      </span>
    );
  // Assign to me, which stands at the end of the issue's part of the head: beside the issue at
  // a head's full width, and at the end of the issue's own line in a head narrower than 28 rem,
  // where the controls' line has no room for it (c-fixes row 15).
  const assign =
    issueKey !== null && head.viewer !== undefined && head.assigns === true ? (
      <HeadAssign
        askId={ask.id}
        issueKey={issueKey}
        unassigned={isUnassigned({ ask: row as InboxRow, kind: "ask" }) || head.unassigned === true}
        viewer={head.viewer}
      />
    ) : null;
  // Snooze defers a question the reader still owes an answer: a settled ask has none, so the
  // head draws neither it nor the urgency once the ask is answered or closed (CR-5).
  const state = askStateWord(ask);
  // The answer belongs to this request, not to the document's latest review.
  // Only open requests move with document versions (docs/approval_ask.go's MoveApprovalAsk).
  // A settled request's approval.version is therefore the version this answer reviewed;
  // requested_version is the earlier hand-back checkpoint, not the reviewed version.
  const result = approvalAnswer(ask);
  const stateWord =
    state === undefined ? null : result === "approved" ? (
      <StateWord
        state={ask.state}
        version={ask.approval?.version}
        word={ASK_CARD_WORDS.approved_version}
      />
    ) : result === "changes_requested" ? (
      <StateWord state={ask.state} word={ASK_CARD_WORDS.changes_requested} />
    ) : (
      <StateWord state={ask.state} word={state} />
    );
  const snooze =
    head.snoozes !== true || state !== undefined ? null : (
      <SnoozeControl askId={ask.id} label={label} look="design" snoozedUntil={snoozedUntil} />
    );
  // The issue keeps its one-line title; a project document keeps its whole name and may wrap
  // within the head's owner line. One text box inside the link keeps that wrapping under the
  // touch floor's inline-flex display too.
  const owner =
    issueKey !== null ? (
      <IssueUnit
        className="min-w-0 flex-1 break-normal"
        elementTiming={head.elementTiming}
        issueKey={issueKey}
        status={issue?.status}
        title={issue?.title ?? issueKey}
      />
    ) : ask.document === undefined ? null : (
      <Link
        className={`flex min-w-0 flex-1 py-1 text-sm hover:underline ${pageInkText}`}
        to={askOwnerPath({ document: ask.document }, ask.id)}
        {...referenceTriggerProps({
          kind: "document",
          project: ask.document.project,
          slug: ask.document.slug,
        })}
      >
        <span className="min-w-0" {...{ elementtiming: head.elementTiming }}>
          <span className={pageMutedText}>{ask.document.project}</span> {ask.document.name}
          <span
            className={`whitespace-nowrap ${pageMutedText}`}
          >{` · ${ASK_CARD_WORDS.project_document}`}</span>
        </span>
      </Link>
    );
  // In the phone's reading view Assign to me stands in this menu: the head's one line has no
  // room for it there (`inReadingView`).
  const more = (
    <AskMoreMenu
      assign={inReadingView ? assign : null}
      label={label}
      namesQuestion={head.oneQuestion !== true}
      openPage={head.openPage}
      reference={reference}
      sessionAuthor={sessionAuthor}
    />
  );
  const frameHead = `@container/askhead flex flex-wrap items-center gap-x-2 gap-y-2 rounded-t-lg px-3 ${inReadingView ? "py-0 layout-md:py-2" : "py-2"} layout-md:gap-y-1 layout-md:px-4 ${dsCardHead}`;
  // The issue stands once: in the phone reading view's strip, which carries it over the card,
  // and in the head everywhere else the host asks for it (Verification v25).
  const issueLine = head.issueLine && !inReadingView ? owner : null;
  const headAssign = inReadingView ? null : assign;
  return (
    // In a head narrower than 44 rem - the Inbox's reading pane at 1024 px, its drawer at every
    // width - the issue, what the host draws after it and Assign to me take a second line of
    // their own under the kind and the controls, and the snooze in words a third, so the
    // controls keep the one line and none stands alone (the design's Part 2, 9.2 rows 1, 2 and
    // 3; Part 5, 21.2 rule 1). The bound is where the kind, the urgency, the priority, Snooze
    // and "⋯" leave the issue less than half the head's width, which is the least the title
    // takes (c-fixes row 16): they stand in about 340 px, so a head of 680 px is the first that
    // can share its line.
    // `data-ask-copy` carries the reference the head's "⋯" menu copies, so a reader of the
    // card - and a row that reads what it says - finds it without opening the menu.
    <div
      className={frameHead}
      data-ask-card-actions=""
      data-ask-card-head=""
      data-ask-copy={reference === undefined ? undefined : buildDispatchReference(reference)}
      ref={frameRef}
    >
      {/* The kind, the urgency or the state and the priority wrap within their own box, so a
          head as narrow as a document's margin card (352 px) keeps the controls at its right
          end on this line: as items of the head itself they filled it, and the "⋯" fell to a
          line of its own (the design's Part 5, 21.2 rules 1 and 2; the triage's item 50). */}
      <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        {head.lead}
        <KindLabel kind={kind} compact={kind === "approval" && compactKind} />
        {/* The urgency of an open question, or the state of a settled one, in the one place the
            card names either (CR-1, CR-5). */}
        {state === undefined ? (
          <UrgencyWord place="card" urgency={askUrgency(ask.urgency)} />
        ) : (
          stateWord
        )}
        {priorityControl}
      </span>
      {issueLine === null && head.trail === undefined && headAssign === null ? null : (
        // HeadAssign may render nothing when the issue already has an assignee. Keep no empty
        // full-width row in that case; it made an approval head take a second row.
        <span className="flex min-w-0 flex-1 basis-40 items-center gap-2 empty:hidden @max-[44rem]/askhead:order-last @max-[44rem]/askhead:basis-full">
          {issueLine}
          {head.trail}
          {headAssign}
        </span>
      )}
      {/* The controls stand 12 px apart and 8 px apart from `layout-md`, so the centres of two
          32 px controls stand 44 px apart and each finger's target is its own. */}
      {/* Each control inside keeps its own width (`dsGhostControl`, `dsGhostTrigger`), so the
          group holds none: the "⋯" menu's values - a session's id, its title, its tmux target -
          wrap inside the menu rather than being held on one line by a group above them. */}
      <span className="ml-auto flex items-center gap-3 layout-md:gap-2" data-ask-head-controls="">
        {snooze}
        {more}
        {head.acts}
      </span>
      {snoozedUntil === null ? null : (
        // Below `layout-md` Snooze's own control shows its clock alone, so the head says the
        // snooze in words on a line of its own (design 9.2 row 3).
        <p
          className={`basis-full text-xs layout-md:hidden @max-[28rem]/askhead:order-last ${pageMutedText}`}
          data-ask-snoozed=""
        >
          {isIndefinite(snoozedUntil) ? (
            ASK_SNOOZE_WORDS.until_cleared
          ) : (
            <>
              {`${ASK_SNOOZE_WORDS.snoozed_back} `}
              <Timestamp at={snoozedUntil} />
            </>
          )}
        </p>
      )}
    </div>
  );
}
