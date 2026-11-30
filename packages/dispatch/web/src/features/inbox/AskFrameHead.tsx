import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Link } from "react-router-dom";

import type { AskUrgency, InboxRow, IssuePriority } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import { dsGhostControl, MoreIcon } from "../../components/design-controls";
import {
  dsCardHead,
  dsOrangeText,
  dsRedText,
  pageHairBorder,
  pageInkText,
  pageMenu,
  pageMutedText,
} from "../../theme/classes";
import { issuePriority } from "../issue/issue-priority";
import { PriorityControl } from "../issue/PriorityControl";
import { StatusIcon } from "../issue/StatusIcon";
import { usePrototypeChoice } from "../prototype/prototype-choices";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath, type DispatchReferenceRoute } from "../refs/routes";
import { AssignToMe } from "./AssignToMe";
import { isDecisionAsk } from "./ask-decision";
import type { OwnedAsk } from "./ask-name";
import { askUrgency } from "./ask-urgency";
import { SnoozeControl } from "./SnoozeControl";
import { isUnassigned } from "./sections";
import { isSnoozed } from "./snooze";

/** What a host of the ask card gives its frame's head (dispatch://INFRA-6758, the design's
 *  Part 2, 9.1 and 9.2 rows 1 and 2). */
export interface AskCardHead {
  /** The issue's line: the Inbox's hosts draw it, the issue's own page leaves it out. */
  issueLine: boolean;
  /** What stands first in the head, before the kind: the drawer's mark checkbox, so the open
   *  row's checkbox stands inside the frame rather than outside its edge (the design's Part 2,
   *  9.1). */
  lead?: ReactNode;
  /** What stands after the issue, before the controls at the right: the drawer's
   *  "‹agent› replied" chip. */
  trail?: ReactNode;
  /** The reader, for Assign to me; the Inbox's hosts pass it. */
  viewer?: string;
  /** Whether the host holds this row's Assign to me write as live, in flight or refused, so
   *  the control stays while the issue reads as held (the drawer's `assignLive`). */
  assignLive?: boolean;
  onAssignWrite?: (askId: string, live: boolean) => void;
  /** Snooze is the Inbox's: a host that passes this draws it. */
  onSnoozeLive?: (askId: string, live: boolean) => void;
  /** Where "Open page" in the menu goes, which `o` follows (`data-inbox-owner`). */
  openPage?: string;
}

export type AskKind = "approval" | "decision" | "question";

const KIND_WORDS: Record<AskKind, string> = {
  approval: "Approval request",
  decision: "Decision",
  question: "Question",
};

const KIND_GLYPHS: Record<AskKind, string> = { approval: "✓", decision: "◆", question: "?" };

const URGENCY_WORDS: Record<AskUrgency, string> = {
  blocking: "Blocking",
  high: "High",
  low: "Low",
  med: "Medium",
};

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
    >
      {KIND_GLYPHS[kind]}
    </span>
  );
}

/** The urgency as one word, 12 px weight 600: Blocking in red; High in the text colour, or in
 *  orange where the reader chose the coloured proposal; Medium and Low quiet. */
export function UrgencyWord({ urgency }: { urgency: AskUrgency }): ReactNode {
  const [colour] = usePrototypeChoice("colour");
  const tone =
    urgency === "blocking"
      ? dsRedText
      : urgency === "high"
        ? colour === "coloured"
          ? dsOrangeText
          : pageInkText
        : pageMutedText;
  return (
    <span
      aria-label={`Urgency: ${URGENCY_WORDS[urgency]}`}
      className={`inline-flex h-7 shrink-0 items-center text-xs font-semibold max-md:h-9 ${tone}`}
      data-ask-urgency={urgency}
      role="img"
    >
      {URGENCY_WORDS[urgency]}
    </span>
  );
}

/** An issue as one unit and one link: its status icon (no word beside it, R2), its key, which
 *  never breaks, and its title. The whole key and title are the link's title, so a host that cuts
 *  the unit to one line keeps them one hover away. The same unit stands in the card's head and
 *  the Inbox row. */
export function IssueUnit({
  className = "",
  issueKey,
  status,
  title,
}: {
  className?: string;
  issueKey: string;
  status?: string | undefined;
  title: string;
}): ReactNode {
  return (
    <Link
      className={`min-w-0 text-sm hover:underline ${className}`}
      data-issue-unit={issueKey}
      title={`${issueKey} ${title}`}
      to={buildIssuePath({ key: issueKey, kind: "issue" })}
    >
      {status === undefined ? null : (
        <StatusIcon className="mr-2 inline-block align-[-3px]" status={status} />
      )}
      <span className={`whitespace-nowrap ${pageMutedText}`}>{issueKey}</span>{" "}
      <span className={`font-medium ${pageInkText}`}>{title}</span>
    </Link>
  );
}

/** The "⋯" menu: Open page, and the copy handles that stood on a line of their own under the
 *  body - the reference, and a session's id, title and tmux target. It is drawn closed as
 *  `hidden`, so the Inbox's `o` and `y` still find Open page and the copy control in it. */
function MoreMenu({
  openPage,
  reference,
  sessionAuthor,
}: {
  openPage: string | undefined;
  reference: DispatchReferenceRoute | undefined;
  sessionAuthor: { id: string; title?: string; tmux?: string } | undefined;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const box = useRef<HTMLSpanElement>(null);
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
  if (openPage === undefined && reference === undefined && sessionAuthor === undefined) {
    return null;
  }
  return (
    <span className="relative inline-flex" ref={box}>
      <button
        aria-controls={panelId}
        aria-expanded={open}
        aria-label="More"
        className={dsGhostControl}
        onClick={() => setOpen((was) => !was)}
        title="More"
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
        {openPage === undefined ? null : (
          <Link className="rounded-md px-2 py-1 hover:underline" data-inbox-owner="" to={openPage}>
            Open page
          </Link>
        )}
        {reference === undefined ? null : (
          <span className="flex items-center justify-between gap-2 px-2">
            Copy reference
            <CopyRefButton route={reference} />
          </span>
        )}
        {sessionAuthor === undefined ? null : (
          <span className="flex flex-wrap items-center gap-2 px-2">
            <CopyButton value={sessionAuthor.id} what="session ID">
              Copy ID
            </CopyButton>
            {sessionAuthor.title === undefined ? null : (
              <CopyButton value={sessionAuthor.title} what="session title">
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
    </span>
  );
}

/**
 * The ask card's frame head (dispatch://INFRA-6758; the design's Part 2, 9.2 rows 1 and 2, with
 * the owner's requests of R2): one line of the design language's 28 px controls, 8 px above and
 * below. From the left: the kind with its mark, the urgency word, the issue's priority beside it
 * (R2: "those should be in the same spot"), and where the host draws it the issue as one unit,
 * cut to the line's room so the head stays one line (R2: the head "still takes up too much
 * vertical space"); at the right end Assign to me while nobody holds the issue, Snooze, and the
 * "⋯" menu. The head is the card's own: it replaces the reading pane's head line and the urgency
 * tab over the card's edge, so nothing is drawn twice.
 */
export function AskFrameHead({
  actionsOnly = false,
  ask,
  head,
  reference,
}: {
  /** The card's own actions alone, on a line inside the card: a phone's reading view, whose
   *  strip carries the kind, the urgency and the title, and whose More holds Open page and the
   *  copy handles (dispatch://INFRA-6758; the owner's finding of 2026-11-30 01:39Z, item 4: the
   *  card's actions stand in the card, not all behind More). */
  actionsOnly?: boolean;
  ask: OwnedAsk;
  head: AskCardHead;
  reference: DispatchReferenceRoute | undefined;
}): ReactNode {
  const kind = askKind(ask);
  const row = ask as OwnedAsk & Partial<InboxRow>;
  const issueKey = ask.issue_key;
  const priorityKnown = "priority" in row || "resolved_priority" in row;
  const priority =
    issueKey === null || !priorityKnown
      ? undefined
      : issuePriority({
          priority: (row.priority ?? null) as IssuePriority | null,
          priority_from: row.priority_from ?? null,
          resolved_priority: (row.resolved_priority ?? null) as IssuePriority | null,
        });
  const author = ask.author.kind === "session" ? ask.author : undefined;
  const sessionAuthor =
    author === undefined
      ? undefined
      : {
          id: author.id,
          title: author.origin?.session_title?.trim() || undefined,
          tmux: author.origin?.tmux ?? undefined,
        };
  const [assignLive, setAssignLive] = useState(false);
  const label = issueKey ?? ask.document?.name ?? "this ask";
  const priorityControl =
    priority === undefined || issueKey === null ? null : (
      <span className="inline-flex shrink-0" data-ask-priority="">
        <PriorityControl issueKey={issueKey} priority={priority} variant="design" />
      </span>
    );
  const acts = (
    <>
      {issueKey !== null &&
      head.viewer !== undefined &&
      head.onAssignWrite !== undefined &&
      (isUnassigned({ ask: row as InboxRow, kind: "ask" }) || assignLive || head.assignLive) ? (
        <AssignToMe
          askId={ask.id}
          issueKey={issueKey}
          look="design"
          onLive={(askId, live) => {
            head.onAssignWrite?.(askId, live);
            setAssignLive(live);
          }}
          viewer={head.viewer}
        />
      ) : null}
      {head.onSnoozeLive === undefined ? null : (
        <SnoozeControl
          askId={ask.id}
          label={label}
          look="design"
          onLive={head.onSnoozeLive}
          snoozedUntil={isSnoozed(row) ? (row.snoozed_until ?? null) : null}
        />
      )}
    </>
  );
  if (actionsOnly) {
    return (
      <div className="mb-3 flex flex-wrap items-center gap-2" data-ask-card-actions="">
        {priorityControl}
        {acts}
      </div>
    );
  }
  return (
    // In a head narrower than 28rem (the Inbox drawer's), the issue and what the host draws
    // after it take a second line of their own, under the kind and the controls, so the head is
    // two whole lines and no control stands alone on a third (the design's Part 2, 9.2 rows 1 and
    // 2; Part 5, 21.2 rule 1).
    <div
      className={`@container/askhead flex flex-wrap items-center gap-x-2 gap-y-1 rounded-t-lg px-4 py-2 max-md:px-3 ${dsCardHead}`}
      data-ask-card-head=""
    >
      {head.lead}
      <span
        className={`inline-flex h-7 shrink-0 items-center gap-2 text-sm font-semibold max-md:h-9 ${pageInkText}`}
        data-ask-kind={kind}
      >
        <KindMark kind={kind} />
        {KIND_WORDS[kind]}
      </span>
      <UrgencyWord urgency={askUrgency(ask.urgency)} />
      {priorityControl}
      {!head.issueLine && head.trail === undefined ? null : (
        <span className="flex min-w-0 flex-1 basis-40 items-center gap-2 @max-[28rem]/askhead:order-last @max-[28rem]/askhead:basis-full">
          {!head.issueLine ? null : issueKey !== null ? (
            // One line that wraps at its spaces and shows the first of its lines alone, so a title
            // too long for the head ends after a whole word, its whole text the link's tooltip
            // (the design's Part 5, 21.2 rule 4).
            <IssueUnit
              className="min-w-0 flex-1 line-clamp-1 break-normal"
              issueKey={issueKey}
              status={row.issue?.status}
              title={row.issue?.title ?? issueKey}
            />
          ) : ask.document === undefined ? null : (
            <span className={`min-w-0 flex-1 py-1 text-sm ${pageInkText}`}>
              <span className={pageMutedText}>{ask.document.project}</span> {ask.document.name}{" "}
              <span className={pageMutedText}>· Project document</span>
            </span>
          )}
          {head.trail}
        </span>
      )}
      <span className="ml-auto flex shrink-0 items-center gap-2">
        {acts}
        <MoreMenu openPage={head.openPage} reference={reference} sessionAuthor={sessionAuthor} />
      </span>
    </div>
  );
}
