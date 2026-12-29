import { kindTakesCompact } from "@legion/design/compositions";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useLayoutEffect, useRef, useState } from "react";

import { issueQuery } from "../../api/queries";
import type { Ask, InboxRow, InboxThreadType, MyReplyRow } from "../../api/types";
import { askUrgency } from "../../components/list/urgency-words";
import { projectArtifactQuery } from "../document/useProjectArtifact";
import { issuePriority } from "../issue/issue-priority";
import { askResolutionBadge } from "../refs/actor";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  type DocumentOwner,
} from "../refs/routes";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import type { AssignFacts } from "./AssignToMe";
import { approvalAnswer } from "./ask-approval-answer";
import { isDecisionAsk } from "./ask-decision";
import type { AskOrdinal, OwnedAsk } from "./ask-name";
import { CardHead } from "./card-head";
import type { HeadIssue, HeadMark } from "./head-parts";
import { ReadingViewSlotsContext } from "./reading-view-slots";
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
  mark?:
    | { marked: boolean; onMark: (id: string, range: boolean) => void }
    | Extract<HeadMark, { kind: "thread" }>;
  ordinal?: AskOrdinal;
  replied?: { agentName: string };
}

export type AskKind = InboxThreadType;

export function askKind(ask: OwnedAsk): AskKind {
  if (ask.kind === "approval") return "approval";
  return isDecisionAsk(ask) ? "decision" : "question";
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
  const frame = useRef<HTMLDivElement>(null);
  const [controls, setControls] = useState<HTMLSpanElement | null>(null);
  const handset = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const assignInMenu = inReadingView && handset;
  const [compactKind, setCompactKind] = useState(false);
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
          setCompactKind(
            kindTakesCompact({
              controls: base,
              headGap: Number.parseFloat(style.columnGap) || 0,
              key: key?.getBoundingClientRect().width,
              kind:
                glyph.getBoundingClientRect().width +
                (Number.parseFloat(getComputedStyle(kindElement).columnGap) || 0) +
                range.getBoundingClientRect().width,
              outer: headElement.clientWidth,
              sameLine,
              showIssue,
              width,
            })
          );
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

  const issuePlace: HeadIssue | undefined = inReadingView
    ? undefined
    : issueKey !== null
      ? { issue: { elementTiming: head.issue?.elementTiming, issueKey, title: issueTitle ?? "" } }
      : documentOwner === undefined
        ? undefined
        : {
            document: {
              elementTiming: head.issue?.elementTiming,
              look: "control",
              name: documentName,
              project: documentOwner.project,
              slug: documentOwner.slug,
            },
          };
  return (
    <>
      <CardHead
        controlsRef={setControls}
        copy={reference === undefined ? undefined : buildDispatchReference(reference)}
        frame={frame}
        head={{
          actions: {
            assign: assign === undefined ? undefined : { facts: assign, inMenu: assignInMenu },
            dismiss: actions?.dismissThread,
            more: {
              askId: ask.id,
              name: { kind: "label", label, namesQuestion: actions?.oneQuestion !== true },
              onNextChange: actions?.onNextChange,
              onSkipToAnswer: actions?.onSkipToAnswer,
              openPage: actions?.openPage,
              reference,
              reviews:
                ask.kind === "approval" && ask.approval != null
                  ? { artifactId: ask.approval.artifact_id, issueKey }
                  : undefined,
              sessionAuthor: sessionHandles(ask.author),
            },
            mute:
              actions?.dismissThread === undefined ? undefined : { inMenu: assignInMenu },
            snooze:
              actions?.snoozes !== true || state !== "open"
                ? undefined
                : snoozeState.state === "ready"
                  ? { askId: ask.id, kind: "ready", label, until: snoozedUntil }
                  : { kind: "held" },
          },
          flow: "wrap",
          issue: issuePlace,
          kind: { compact: compactKind, compactInTightHead: !showIssue, kind },
          mark:
            head.mark === undefined || "kind" in head.mark
              ? head.mark
              : {
                  id: ask.id,
                  kind: "ask",
                  marked: head.mark.marked,
                  name: label,
                  onMark: head.mark.onMark,
                },
          replied: head.replied?.agentName,
          status:
            issueStatus === undefined && word === undefined
              ? undefined
              : {
                  issue: issueStatus,
                  record: word === undefined ? undefined : { state, version, word },
                },
          urgency: {
            priority:
              priority === undefined || issueKey === null
                ? undefined
                : { chevron: state === "open", disabled: issueClosed, issueKey, priority },
            word: askUrgency(ask.urgency),
          },
        }}
      />
      {reads}
    </>
  );
}
