import { Button, KindGlyph } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useId, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { Ask, InboxRow, InboxThreadType, MyReplyRow } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import {
  ClockIcon,
  dsGhostControl,
  dsHeight,
  dsPageGhostControl,
  MoreIcon,
} from "../../components/design-controls";
import { firstFocusableIn } from "../../components/focus-place";
import { armHeldClick, useHeldThroughAnswer } from "../../components/held-press";
import { PriorityControl } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { UrgencyHeadWord } from "../../components/list/urgency";
import { askUrgency } from "../../components/list/urgency-words";
import { walkMenuItems } from "../../components/MoreMenu";
import { QueryError } from "../../components/QueryError";
import { RefusalHost } from "../../components/refusal-host";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { usePanelDismiss } from "../../components/usePanelDismiss";
import { COPY_FALLBACK_ATTRIBUTE } from "../../lib/clipboard";
import { dsCardHead, pageHairBorder, pageMenu, pagePaperBg } from "../../theme/classes";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import { ReviewsDialog } from "../doc/ApprovalChip";
import { projectArtifactQuery } from "../document/useProjectArtifact";
import { issuePriority } from "../issue/issue-priority";
import { askResolutionBadge } from "../refs/actor";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  type DocumentOwner,
} from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { AskAssignWritesContext, useAskAssign } from "./AssignToMe";
import { approvalAnswer } from "./ask-approval-answer";
import { isDecisionAsk } from "./ask-decision";
import type { AskOrdinal, OwnedAsk } from "./ask-name";
import { useInboxWrites } from "./ask-writes";
import { DismissControl } from "./DismissControl";
import { useHeadNote } from "./head-note";
import { MarkCheckbox } from "./MarkCheckbox";
import { PaneItemHead, usePaneItemHead } from "./pane-item-nav";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { SnoozeControl } from "./SnoozeControl";
import { isUnassigned } from "./sections";
import { isSnoozed } from "./snooze";
import type { AskSnoozeState } from "./useAskSnooze";
import { useControlName } from "./useControlName";

export interface AskCardHead {
  issue?: {
    key?: string;
    title?: string;
    status?: string;
    elementTiming?: string;
  };
  priority?: Pick<InboxRow, "priority" | "priority_from" | "resolved_priority">;
  actions?: {
    viewer?: string;
    assigns?: boolean;
    unassigned?: boolean;
    snoozes?: boolean;
    openPage?: string;
    dismissThread?: MyReplyRow;
    onNextChange?: () => void;
    onSkipToAnswer?: () => void;
    oneQuestion?: boolean;
  };
  mark?: { marked: boolean; onMark: (id: string, range: boolean) => void };
  ordinal?: AskOrdinal;
  replied?: { agentName: string };
}

export type AskKind = InboxThreadType;

export function askKind(ask: OwnedAsk): AskKind {
  if (ask.kind === "approval") return "approval";
  return isDecisionAsk(ask) ? "decision" : "question";
}

const KIND_WORDS: Record<AskKind, string> = {
  agent: "Agent message",
  approval: "Approval request",
  comment: "Comment",
  decision: "Decision",
  message: "Message",
  question: "Question",
};

export function KindMark({ kind }: { kind: AskKind }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`inline-flex size-5 shrink-0 items-center justify-center rounded-md border text-xs font-semibold ${pageHairBorder} ${pageMutedText}`}
      data-ask-glyph=""
    >
      <KindGlyph kind={kind} />
    </span>
  );
}

export function KindLabel({
  kind,
  compact = false,
  compactInTightHead = false,
}: {
  kind: AskKind;
  compact?: boolean;
  compactInTightHead?: boolean;
}): ReactNode {
  const page = usePageWords();
  const tooltips = useTooltips();
  return (
    <span
      className={`inline-flex h-7 shrink-0 items-center gap-2 whitespace-nowrap text-xs font-normal pointer-coarse:h-9 ${pageMutedText}`}
      data-ask-kind={kind}
      title={compact && tooltips ? KIND_WORDS[kind] : undefined}
      {...page?.pageChrome}
    >
      <KindMark kind={kind} />
      <span
        className={
          compact ? "sr-only" : compactInTightHead ? "@max-[22rem]/askhead:sr-only" : undefined
        }
        data-ask-kind-word=""
      >
        {KIND_WORDS[kind]}
      </span>
    </span>
  );
}

export function askStateWord(ask: Pick<Ask, "resolution" | "state">): string | undefined {
  if (ask.state === "open") return undefined;
  return ask.resolution === undefined ? "Answered" : askResolutionBadge(ask.resolution);
}

export function askSettledState(
  ask: Pick<Ask, "answer" | "approval" | "kind" | "resolution" | "state">
): { version: number | undefined; word: string | undefined } {
  const answer = approvalAnswer(ask);
  return {
    version: answer === "approved" ? ask.approval?.version : undefined,
    word:
      answer === "approved"
        ? "Approved"
        : answer === "changes_requested"
          ? "Changes requested"
          : askStateWord(ask),
  };
}

function IssueTitle({ title }: { title: string }): ReactNode {
  const ref = useRef<HTMLSpanElement>(null);
  const [shown, setShown] = useState(title);
  useLayoutEffect(() => {
    const element = ref.current;
    const context = document.createElement("canvas").getContext("2d");
    if (element === null || context === null) return;
    const measure = () => {
      const room = element.clientWidth;
      if (room <= 0) {
        setShown("");
        return;
      }
      const style = getComputedStyle(element);
      context.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      const spacing = Number.parseFloat(style.letterSpacing) || 0;
      const width = (text: string) =>
        context.measureText(text).width + Math.max(0, [...text].length - 1) * spacing;
      if (width(title) <= room) {
        setShown(title);
        return;
      }
      const ends = [...title.matchAll(/\s+/gu)].map((match) => match.index);
      let low = 0;
      let high = ends.length - 1;
      let fit = "";
      while (low <= high) {
        const middle = Math.floor((low + high) / 2);
        const candidate = `${title.slice(0, ends[middle]).trimEnd()}…`;
        if (width(candidate) <= room) {
          fit = candidate;
          low = middle + 1;
        } else {
          high = middle - 1;
        }
      }
      setShown(fit || (width("…") <= room ? "…" : ""));
    };
    measure();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(element);
    document.fonts?.addEventListener("loadingdone", measure);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", measure);
    };
  }, [title]);
  return (
    <span
      className={`w-0 min-w-0 flex-1 overflow-hidden whitespace-nowrap font-medium ${pageInkText}`}
      data-card-issue-title=""
      ref={ref}
    >
      {shown}
    </span>
  );
}

export function IssueUnit({
  className = "",
  elementTiming,
  issueKey,
  title,
}: {
  className?: string;
  elementTiming?: string | undefined;
  issueKey: string;
  title: string;
}): ReactNode {
  const tooltips = useTooltips();
  const fullName = `${issueKey} ${title}`.trim();
  return (
    <Link
      aria-label={fullName}
      // biome-ignore lint/plugin/literal-style: the issue link's 4 px corner, which only its focus ring shows; rounded-md would round the ring around the key and title to 6 px
      className={`ds-control flex ${dsHeight} min-w-0 items-center rounded-sm text-sm hover:underline ${className}`}
      data-issue-unit={issueKey}
      title={tooltips ? fullName : undefined}
      to={buildIssuePath({ key: issueKey, kind: "issue" })}
    >
      <span className="flex w-full min-w-0 items-center overflow-hidden">
        <span
          className={`shrink-0 whitespace-nowrap ${pageMutedText}`}
          data-ask-issue-key=""
          {...{ elementtiming: elementTiming }}
        >
          {`${issueKey}\u00a0`}
        </span>
        <IssueTitle title={title} />
      </span>
    </Link>
  );
}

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

type AssignFacts = { askId: string; issueKey: string; unassigned: boolean; viewer: string };

function HeadAssign({
  askId,
  issueKey,
  inMenu,
  unassigned,
  viewer,
}: AssignFacts & { inMenu?: boolean }): ReactNode {
  const writes = useInboxWrites(AskAssignWritesContext);
  const { draw } = writes;
  useLayoutEffect(() => draw(askId, issueKey), [askId, draw, issueKey]);
  const write = useAskAssign(askId);
  const held = useHeldThroughAnswer(write.pending);
  const refusalHost = useContext(RefusalHost);
  if (!unassigned && !write.pending && !write.failed) return null;
  const inHostRow = refusalHost !== null;
  const message = write.error ?? `Could not assign ${issueKey} to you.`;
  const note = !write.failed ? null : inHostRow && write.discard !== undefined ? (
    <KeptWriteNotice
      alert
      message={message}
      oneLine
      onDiscard={write.discard}
      onRetry={write.retry}
      retrying={held}
    />
  ) : (
    <QueryError message={message} onRetry={write.retry} retrying={held} />
  );
  return (
    <span className="relative inline-flex shrink-0 items-center xl:any-pointer-coarse:min-h-11">
      <Button
        aria-label={write.pending ? `Assigning ${issueKey} to you…` : `Assign ${issueKey} to me`}
        data-inbox-assign=""
        onClick={(event) => {
          armHeldClick(event);
          write.submit(viewer);
        }}
        pending={held}
        role={inMenu ? "menuitem" : undefined}
      >
        {write.pending ? "Assigning…" : "Assign to me"}
      </Button>
      {note === null ? null : refusalHost !== null ? (
        createPortal(note, refusalHost)
      ) : (
        <span
          // biome-ignore lint/plugin/literal-style: without a head refusal row to stand in, the note keeps main's page-menu layer (pageMenu, z-30); main's dialogs (DeclineControl, ComposeDialog, ShortcutHelp) stand at z-40 and z-50, so --layer-popup (400) would draw this note over them
          className={`absolute top-full right-0 z-30 min-w-64 rounded-md border p-2 ${pageHairBorder} ${pagePaperBg}`}
        >
          {note}
        </span>
      )}
    </span>
  );
}

function answerControlNear(
  from: HTMLElement | null,
  askId: string | undefined
): HTMLElement | undefined {
  if (from === null || askId === undefined) return undefined;
  const selector = `form[data-ask-answer-form="${CSS.escape(askId)}"]`;
  for (let box = from.parentElement; box !== null; box = box.parentElement) {
    const form = box.querySelector(selector);
    if (form === null) continue;
    return (
      firstFocusableIn(
        box,
        (control) => form.id !== "" && control.getAttribute("form") === form.id
      ) ?? firstFocusableIn(form, () => true)
    );
  }
  return undefined;
}

export function AskMoreMenu({
  askId,
  assign,
  label,
  namesQuestion,
  onNextChange,
  onSkipToAnswer,
  openPage,
  reference,
  refusalIn,
  reviews,
  sessionAuthor,
}: {
  askId?: string;
  assign?: AssignFacts;
  label: string;
  namesQuestion: boolean;
  onNextChange?: () => void;
  onSkipToAnswer?: () => void;
  openPage: string | undefined;
  reference: DispatchReferenceRoute | undefined;
  refusalIn?: HTMLElement | null;
  reviews?: { readonly artifactId: string; readonly issueKey: string | null } | undefined;
  sessionAuthor: { id: string; title?: string; tmux?: string } | undefined;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [reviewsOpen, setReviewsOpen] = useState(false);
  const panelId = useId();
  const panel = useRef<HTMLSpanElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const [statusHost, setStatusHost] = useState<HTMLSpanElement | null>(null);
  const [failureHost, setFailureHost] = useState<HTMLSpanElement | null>(null);
  const tooltips = useTooltips();
  const shutAndHandOn = (to: HTMLElement | undefined) => {
    setOpen(false);
    (to ?? trigger.current)?.focus({ preventScroll: true });
  };
  usePanelDismiss({
    dialogScope: "[data-ask-card]",
    onOpenChange: setOpen,
    open,
    panelRef: panel,
    triggerRef: trigger,
  });
  if (
    assign === undefined &&
    onNextChange === undefined &&
    onSkipToAnswer === undefined &&
    openPage === undefined &&
    reference === undefined &&
    reviews === undefined &&
    sessionAuthor === undefined
  )
    return null;
  const name = namesQuestion ? `More for ${label}` : "More";
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the More button and its menu as one unit: focus that leaves both closes the menu, and while the menu is open the page's letter and digit keys stand down; the button and the menu items are its controls
    <span
      className="relative inline-flex"
      onBlur={({ currentTarget, relatedTarget }) => {
        if (
          !open ||
          currentTarget.contains(relatedTarget) ||
          relatedTarget?.hasAttribute(COPY_FALLBACK_ATTRIBUTE) === true
        )
          return;
        setOpen(false);
      }}
      onKeyDown={(event) => {
        if (open && !event.altKey && !event.ctrlKey && !event.metaKey && /^.$/u.test(event.key))
          event.stopPropagation();
      }}
    >
      {/* biome-ignore lint/plugin/native-control: the head's More trigger, a ghost control (dsGhostControl) that narrows below 14 rem of head and is held at 44 px on a coarse pointer by styles.css; the design IconButton takes no className, so it cannot do either */}
      <button
        aria-controls={panelId}
        aria-expanded={open}
        aria-haspopup="menu"
        aria-label={name}
        className={`${tooltips ? dsGhostControl : dsPageGhostControl} @max-[14rem]/askhead:pointer-fine:px-1`}
        data-ask-more=""
        onClick={(event) => {
          if (!open) event.currentTarget.focus({ preventScroll: true });
          setOpen((was) => !was);
        }}
        ref={trigger}
        title={tooltips ? name : undefined}
        type="button"
      >
        <MoreIcon />
      </button>
      {/* biome-ignore lint/plugin/native-control: the head's More menu on main's page menu (pageMenu), walked by main's walkMenuItems; the design Menu is a Base UI popup with its own focus and layer, so it cannot hold these rows unchanged */}
      <span
        aria-label={name}
        className={`${pageMenu} right-0 gap-1 text-sm ${pageInkText}`}
        data-anchored-panel=""
        data-ask-more-menu=""
        hidden={!open}
        id={panelId}
        onKeyDown={walkMenuItems}
        ref={panel}
        role="menu"
      >
        {assign === undefined ? null : (
          <span className="flex px-2">
            <RefusalHost.Provider value={refusalIn ?? null}>
              <HeadAssign {...assign} inMenu />
            </RefusalHost.Provider>
          </span>
        )}
        {onSkipToAnswer === undefined ? null : (
          // biome-ignore lint/plugin/native-control: a row of the More menu above, drawn as its Open page link is; the design MenuItem stands only in the design Menu
          <button
            className="rounded-md px-2 py-1 text-left hover:underline"
            onClick={() => {
              onSkipToAnswer();
              shutAndHandOn(answerControlNear(trigger.current, askId));
            }}
            role="menuitem"
            type="button"
          >
            Skip to the answer
          </button>
        )}
        {onNextChange === undefined ? null : (
          // biome-ignore lint/plugin/native-control: a row of the More menu above, drawn as its Open page link is; the design MenuItem stands only in the design Menu
          <button
            className="rounded-md px-2 py-1 text-left hover:underline"
            onClick={() => {
              onNextChange();
              shutAndHandOn(undefined);
            }}
            role="menuitem"
            type="button"
          >
            Next change
          </button>
        )}
        {openPage === undefined ? null : (
          <WorkspaceLink
            className="rounded-md px-2 py-1 hover:underline"
            data-inbox-owner=""
            role="menuitem"
            to={openPage}
          >
            Open page
          </WorkspaceLink>
        )}
        {reviews === undefined ? null : (
          // biome-ignore lint/plugin/native-control: a row of the More menu above, drawn as its Open page link is; the design MenuItem stands only in the design Menu
          <button
            aria-haspopup="dialog"
            className="rounded-md px-2 py-1 text-left hover:underline"
            data-ask-reviews=""
            onClick={() => {
              setOpen(false);
              setReviewsOpen(true);
            }}
            role="menuitem"
            type="button"
          >
            Reviews
          </button>
        )}
        {reference === undefined ? null : (
          <>
            <span className="flex items-center justify-between gap-2 px-2">
              Copy reference
              <CopyRefButton
                copiedMark={open}
                failureIn={open ? failureHost : (refusalIn ?? failureHost)}
                role="menuitem"
                route={reference}
                statusIn={open ? undefined : statusHost}
              />
            </span>
            <span
              className="block px-2 whitespace-normal [overflow-wrap:anywhere] empty:hidden"
              data-ask-copy-failure=""
              ref={setFailureHost}
            />
          </>
        )}
        {sessionAuthor === undefined ? null : (
          <span className="flex flex-wrap items-center gap-2 px-2">
            <CopyButton look="row" role="menuitem" value={sessionAuthor.id} what="session ID">
              Copy ID
            </CopyButton>
            {sessionAuthor.title === undefined ? null : (
              <CopyButton
                look="row"
                role="menuitem"
                value={sessionAuthor.title}
                what="session title"
              >
                Copy title
              </CopyButton>
            )}
            {sessionAuthor.tmux === undefined ? null : (
              <CopyButton role="menuitem" value={sessionAuthor.tmux} what="tmux target">
                {sessionAuthor.tmux}
              </CopyButton>
            )}
          </span>
        )}
      </span>
      <span
        // biome-ignore lint/plugin/literal-style: the head's lasting notes keep main's page-menu layer (pageMenu, z-30); main's dialogs (DeclineControl, ComposeDialog, ShortcutHelp) stand at z-40 and z-50, so --layer-popup (400) would draw this note over them
        className={`absolute top-full right-0 z-30 mt-1 rounded-md border px-2 py-1 text-xs whitespace-nowrap empty:hidden ${pageHairBorder} ${pagePaperBg}`}
        data-ask-copy-status=""
        ref={setStatusHost}
      />
      {reviews === undefined || !reviewsOpen ? null : (
        <ReviewsDialog
          artifactId={reviews.artifactId}
          issueKey={reviews.issueKey}
          onClose={() => {
            setReviewsOpen(false);
            trigger.current?.focus();
          }}
        />
      )}
    </span>
  );
}

export function AskFrameHead({
  ask,
  head,
  owner,
  reference,
  snoozeState,
}: {
  ask: OwnedAsk;
  head: AskCardHead;
  owner?: DocumentOwner;
  reference: DispatchReferenceRoute | undefined;
  snoozeState: AskSnoozeState;
}): ReactNode {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const tooltips = useTooltips();
  const frame = useRef<HTMLDivElement>(null);
  const [controls, setControls] = useState<HTMLSpanElement | null>(null);
  const inPaneHead = usePaneItemHead();
  const handset = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const assignInMenu = inReadingView && handset;
  const [compactKind, setCompactKind] = useState(false);
  const [refusalHost, setRefusalHost] = useState<HTMLSpanElement | null>(null);
  const row = ask as OwnedAsk & Partial<InboxRow>;
  const issueKey = head.issue?.key ?? ask.issue_key ?? row.issue?.key ?? null;
  const documentOwner = ask.document ?? owner;
  const projectDocument = useQuery(
    projectArtifactQuery(
      issueKey === null && ask.document === undefined && owner !== undefined
        ? { kind: "document", project: owner.project, slug: owner.slug }
        : undefined
    )
  ).data;
  const documentName = ask.document?.name ?? projectDocument?.name;
  const hasRowPriority = "priority" in row || "resolved_priority" in row;
  const rowStatus = head.issue?.status ?? row.issue?.status ?? undefined;
  const needsIssue =
    issueKey !== null &&
    ((head.priority === undefined && !hasRowPriority) ||
      (head.issue?.title === undefined && row.issue?.title === undefined) ||
      rowStatus === undefined);
  const issue = useQuery({ ...issueQuery(issueKey ?? undefined), enabled: needsIssue }).data;
  const issueTitle = head.issue?.title ?? row.issue?.title ?? issue?.title;
  const issueStatus = rowStatus ?? issue?.status;
  const issueClosed = issue === undefined ? issueStatus === "done" : issue.closed_at !== null;
  const facts = head.priority ?? (hasRowPriority ? row : issue);
  const priority = issueKey === null || facts === undefined ? undefined : issuePriority(facts);
  const kind = askKind(ask);
  const { name: label, reads } = useControlName(ask, head.ordinal);
  const markBox =
    head.mark === undefined ? null : (
      <MarkCheckbox id={ask.id} marked={head.mark.marked} name={label} onMark={head.mark.onMark} />
    );
  const state = ask.state;
  const settled = askSettledState(ask);
  const word = state === "open" ? undefined : settled.word;
  const version = settled.version;
  const actions = head.actions;
  const assign: AssignFacts | undefined =
    issueKey !== null && actions?.assigns === true && actions.viewer !== undefined
      ? {
          askId: ask.id,
          issueKey,
          unassigned:
            actions.unassigned === true || isUnassigned({ ask: row as InboxRow, kind: "ask" }),
          viewer: actions.viewer,
        }
      : undefined;
  const snoozeUntil = snoozeState.state === "ready" ? snoozeState.until : null;
  const snoozedUntil = isSnoozed({ snoozed_until: snoozeUntil }) ? snoozeUntil : null;
  const showIssue = !inReadingView && (issueKey !== null || documentOwner !== undefined);
  const headAssign =
    assign === undefined || assignInMenu ? null : (
      <span className="ml-auto flex shrink-0 items-center gap-2 empty:hidden" data-head-assign="">
        <RefusalHost.Provider value={refusalHost}>
          <HeadAssign {...assign} />
        </RefusalHost.Provider>
      </span>
    );

  useLayoutEffect(() => {
    const headElement = frame.current;
    const line = controls;
    if (headElement === null || line === null) return;
    const measure = () => {
      if (headElement.clientWidth === 0) return;
      const style = getComputedStyle(headElement);
      const width =
        headElement.clientWidth -
        (Number.parseFloat(style.paddingLeft) || 0) -
        (Number.parseFloat(style.paddingRight) || 0);
      const kindElement = headElement.querySelector("[data-ask-kind]");
      const issueElement = headElement.querySelector("[data-ask-head-issue]");
      const issueBox = issueElement?.getBoundingClientRect();
      const lineBox = line.getBoundingClientRect();
      const sameLine =
        issueBox !== undefined && issueBox.top < lineBox.bottom && lineBox.top < issueBox.bottom;
      const parts = [...line.children].filter((child) => child.getBoundingClientRect().width > 0);
      const gap = Number.parseFloat(getComputedStyle(line).columnGap) || 0;
      const base =
        parts.reduce((width, child) => width + child.getBoundingClientRect().width, 0) +
        Math.max(0, parts.length - 1) * gap;
      const key = issueElement?.querySelector("[data-ask-issue-key]") ?? undefined;
      if (kind === "approval" || key !== undefined) {
        const wordElement = kindElement?.querySelector("[data-ask-kind-word]");
        const glyph = kindElement?.querySelector("[data-ask-glyph]");
        if (
          kindElement !== null &&
          kindElement !== undefined &&
          wordElement !== null &&
          wordElement !== undefined &&
          glyph !== null &&
          glyph !== undefined
        ) {
          const range = document.createRange();
          range.selectNodeContents(wordElement);
          const full =
            glyph.getBoundingClientRect().width +
            (Number.parseFloat(getComputedStyle(kindElement).columnGap) || 0) +
            range.getBoundingClientRect().width;
          const headGap = Number.parseFloat(style.columnGap) || 0;
          const room =
            key !== undefined
              ? width -
                headElement.clientWidth / 2 -
                key.getBoundingClientRect().width -
                headGap -
                (sameLine ? base + headGap : 0)
              : showIssue
                ? width / 2
                : width - base - headGap;
          setCompactKind(full > room + 0.5);
        }
      } else setCompactKind(false);
    };
    measure();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(headElement);
    observer?.observe(line);
    for (const part of line.children) observer?.observe(part);
    document.fonts?.addEventListener("loadingdone", measure);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", measure);
    };
  }, [
    actions?.snoozes,
    assign !== undefined,
    controls,
    head.replied?.agentName,
    inReadingView,
    issueStatus,
    issueKey,
    kind,
    priority?.from,
    priority?.level,
    showIssue,
    snoozedUntil,
    state,
    word,
  ]);
  useHeadNote(frame, refusalHost);

  const issuePart = showIssue ? (
    <span className="flex min-w-0 items-center gap-2" data-ask-head-issue="">
      {markBox}
      {issueKey !== null ? (
        <IssueUnit
          className="min-w-0 flex-1"
          elementTiming={head.issue?.elementTiming}
          issueKey={issueKey}
          title={issueTitle ?? ""}
        />
      ) : documentOwner === undefined ? null : (
        <Link
          // biome-ignore lint/plugin/literal-style: the document link's 4 px corner, as the issue link's above, which only its focus ring shows
          className={`ds-control flex ${dsHeight} min-w-0 flex-1 items-center rounded-sm text-sm hover:underline ${pageInkText}`}
          {...{ elementtiming: head.issue?.elementTiming }}
          to={buildProjectPath({
            kind: "document",
            project: documentOwner.project,
            slug: documentOwner.slug,
          })}
          {...referenceTriggerProps({
            kind: "document",
            project: documentOwner.project,
            slug: documentOwner.slug,
          })}
        >
          <span {...{ elementtiming: head.issue?.elementTiming }}>
            <span className={pageMutedText}>{documentOwner.project}</span>
            {documentName === undefined ? null : ` ${documentName}`}
            <span className={pageMutedText}> · Project document</span>
          </span>
        </Link>
      )}
      {headAssign}
    </span>
  ) : null;
  const controlsPart = (
    <span
      className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @max-[26rem]/askhead:gap-x-1 pointer-coarse:gap-y-2 ${showIssue ? "@max-[44rem]/askhead:col-span-2 @max-[44rem]/askhead:row-start-2" : ""}`}
      data-ask-head-controls=""
      ref={setControls}
    >
      {showIssue ? null : markBox}
      {priority === undefined || issueKey === null ? null : (
        <span className="inline-flex shrink-0" data-ask-head-priority="" data-ask-priority="">
          <RefusalHost.Provider value={refusalHost}>
            <PriorityControl
              chevron={state === "open"}
              compact
              disabled={issueClosed}
              issueKey={issueKey}
              priority={priority}
              variant="design"
            />
          </RefusalHost.Provider>
        </span>
      )}
      {state === "open" ? <UrgencyHeadWord urgency={askUrgency(ask.urgency)} /> : null}
      {issueStatus === undefined && word === undefined ? null : (
        <span
          className="inline-flex shrink-0 items-center gap-2 text-xs font-semibold"
          data-ask-head-status=""
        >
          {issueStatus === undefined ? null : <StatusGlyph status={issueStatus} />}
          {word === undefined ? null : (
            <span data-ask-state={state}>
              {word}
              {version === undefined ? null : ` v${version}`}
            </span>
          )}
        </span>
      )}
      {head.replied === undefined ? null : (
        <span
          className={`max-w-[40%] min-w-0 truncate text-xs ${pageMutedText}`}
          data-inbox-reply-chip=""
          title={`${head.replied.agentName} replied`}
        >
          {head.replied.agentName} replied
        </span>
      )}
      {showIssue ? null : headAssign}
      <span
        className={`ml-auto flex max-w-full ${tooltips ? "shrink-0" : "min-w-0"} flex-wrap items-center justify-end gap-2 @max-[26rem]/askhead:gap-x-1`}
      >
        {actions?.snoozes === true && state === "open" ? (
          <span className="relative inline-flex shrink-0 items-center">
            {snoozeState.state === "ready" ? (
              <RefusalHost.Provider value={refusalHost}>
                <SnoozeControl
                  askId={ask.id}
                  label={label}
                  look="design"
                  snoozedUntil={snoozedUntil}
                />
              </RefusalHost.Provider>
            ) : (
              // biome-ignore lint/plugin/native-control: the held stand-in for SnoozeControl's own ghost control until the snooze state reads, icon below 768 px and word above it; the design Button takes only a string child and no className
              <button aria-disabled="true" className={dsGhostControl} type="button">
                <ClockIcon className="hidden max-md:block @max-[26rem]/askhead:block" />
                <span className="max-md:sr-only @max-[26rem]/askhead:sr-only">Snooze</span>
              </button>
            )}
          </span>
        ) : null}
        {actions?.dismissThread === undefined ? null : (
          <DismissControl shown thread={actions.dismissThread} />
        )}
        <AskMoreMenu
          askId={ask.id}
          assign={assignInMenu ? assign : undefined}
          label={label}
          namesQuestion={actions?.oneQuestion !== true}
          onNextChange={actions?.onNextChange}
          onSkipToAnswer={actions?.onSkipToAnswer}
          openPage={actions?.openPage}
          reference={reference}
          reviews={
            ask.kind === "approval" && ask.approval != null
              ? { artifactId: ask.approval.artifact_id, issueKey }
              : undefined
          }
          refusalIn={refusalHost}
          sessionAuthor={sessionHandles(ask.author)}
        />
      </span>
    </span>
  );
  const kindPart = (
    <span
      className={
        showIssue
          ? "flex self-center justify-self-end @max-[44rem]/askhead:col-start-2 @max-[44rem]/askhead:row-start-1"
          : "flex self-center justify-self-end"
      }
    >
      <KindLabel compact={compactKind} compactInTightHead={!showIssue} kind={kind} />
    </span>
  );
  const refusalPart = (
    <span
      // biome-ignore lint/plugin/literal-style: the head's lasting notes lie over the head band's issue line (useHeadNote places them), never below it and never in flow, so nothing moves and they cover no question and no answer control; z-20 keeps them over the head's words and under main's page menus (pageMenu, z-30), so the open More menu paints over them and takes the presses
      className={`absolute z-20 flex flex-col overflow-y-auto rounded-md border px-2 *:my-auto empty:hidden ${pageHairBorder} ${pagePaperBg}`}
      data-ask-head-refusal=""
      ref={setRefusalHost}
    />
  );
  const copy = reference === undefined ? undefined : buildDispatchReference(reference);
  if (inPaneHead) {
    return (
      <PaneItemHead
        controls={controlsPart}
        copy={copy}
        frame={frame}
        issue={issuePart}
        kind={kindPart}
        refusal={refusalPart}
      >
        {reads}
      </PaneItemHead>
    );
  }
  return (
    <div className="relative @container/askhead">
      <div
        className={`relative grid items-start gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${showIssue ? "grid-cols-[minmax(0,1fr)_auto_auto] @max-[44rem]/askhead:grid-cols-[minmax(0,1fr)_auto] @max-[44rem]/askhead:gap-y-1 @max-[44rem]/askhead:pointer-coarse:pt-1 @max-[44rem]/askhead:pointer-coarse:pb-0" : "grid-cols-[minmax(0,1fr)_auto]"} ${inReadingView ? "min-h-9 max-md:py-0" : ""} ${dsCardHead}`}
        data-ask-card-actions=""
        data-ask-card-head=""
        data-ask-copy={copy}
        ref={frame}
      >
        {issuePart}
        {controlsPart}
        {kindPart}
        {reads}
        {refusalPart}
      </div>
    </div>
  );
}
