import { kindTakesCompact, wordsWidth } from "@legion/design/compositions";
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
import type { HeadActions, HeadIssue, HeadMark, HeadMore } from "./head-parts";
import { askWaitingOnPerson } from "./list-row";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { isSnoozed } from "./snooze";
import type { AskSnoozeState } from "./useAskSnooze";
import { useControlName } from "./useControlName";
import { useWithinIssue } from "./within-issue";

export interface AskCardHead {
  issue?: {
    key?: string;
    title?: string;
    status?: string;
    elementTiming?: string;
    to?: string | undefined;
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
    onShowInDocument?: () => void;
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

export function askHeadActs({
  actions,
  ask,
  issueKey,
  label,
  snoozeState,
}: {
  actions: AskCardHead["actions"];
  ask: OwnedAsk;
  issueKey: string | null;
  label: string;
  snoozeState: AskSnoozeState;
}): {
  assign: AssignFacts | undefined;
  more: Pick<HeadMore, "askId" | "label" | "namesQuestion" | "reviews" | "sessionAuthor">;
  snooze: HeadActions["snooze"];
} {
  const until = snoozeState.state === "ready" ? snoozeState.until : null;
  return {
    assign:
      issueKey !== null && actions?.assigns === true && actions.viewer !== undefined
        ? {
            askId: ask.id,
            issueKey,
            unassigned: actions.unassigned === true || askWaitingOnPerson(ask) === null,
            viewer: actions.viewer,
          }
        : undefined,
    more: {
      askId: ask.id,
      label,
      namesQuestion: actions?.oneQuestion !== true,
      reviews:
        ask.kind === "approval" && ask.approval != null
          ? { artifactId: ask.approval.artifact_id, issueKey }
          : undefined,
      sessionAuthor: sessionHandles(ask.author),
    },
    snooze:
      actions?.snoozes !== true || ask.state !== "open"
        ? undefined
        : snoozeState.state === "ready"
          ? {
              askId: ask.id,
              kind: "ready",
              label,
              until: isSnoozed({ snoozed_until: until }) ? until : null,
            }
          : { kind: "held" },
  };
}

function issueTitleRoom(issue: Element, title: string): number | undefined {
  const drawn = issue.querySelector("[data-card-issue-title]");
  const words = drawn === null ? undefined : wordsWidth(drawn, title);
  if (words === undefined) return undefined;
  const gap = Number.parseFloat(getComputedStyle(issue).columnGap) || 0;
  return [...issue.children].reduce((room, child) => {
    const { width } = child.getBoundingClientRect();
    return child.contains(drawn) || width === 0 ? room : room + width + gap;
  }, words);
}

export function AskFrameHead({
  ask,
  head,
  owner,
  reference,
  snoozeState,
}: {
  ask: OwnedAsk & Partial<Pick<InboxRow, "priority" | "priority_from" | "resolved_priority">>;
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
  const issueKey = head.issue?.key ?? ask.issue_key ?? ask.issue?.key ?? null;
  const documentOwner = ask.document ?? owner;
  const projectDocument = useQuery(
    projectArtifactQuery(
      issueKey === null && ask.document === undefined && owner !== undefined
        ? { kind: "document", project: owner.project, slug: owner.slug }
        : undefined
    )
  ).data;
  const documentName = ask.document?.name ?? projectDocument?.name;
  const hasRowPriority = "priority" in ask || "resolved_priority" in ask;
  const rowStatus = head.issue?.status ?? ask.issue?.status ?? undefined;
  const needsIssue =
    issueKey !== null &&
    ((head.priority === undefined && !hasRowPriority) ||
      (head.issue?.title === undefined && ask.issue?.title === undefined) ||
      rowStatus === undefined);
  const issue = useQuery({ ...issueQuery(issueKey ?? undefined), enabled: needsIssue }).data;
  const issueTitle = head.issue?.title ?? ask.issue?.title ?? issue?.title;
  const issueStatus = rowStatus ?? issue?.status;
  const issueClosed = issue === undefined ? issueStatus === "done" : issue.closed_at !== null;
  const facts = head.priority ?? (hasRowPriority ? ask : issue);
  const priority = issueKey === null || facts === undefined ? undefined : issuePriority(facts);
  const kind = askKind(ask);
  const { name: label, reads } = useControlName(ask, head.ordinal);
  const state = ask.state;
  const { version, word } = askSettledState(ask);
  const actions = head.actions;
  const { assign, more, snooze } = askHeadActs({ actions, ask, issueKey, label, snoozeState });
  const snoozedUntil = snooze?.kind === "ready" ? snooze.until : null;
  const within = useWithinIssue(issueKey ?? undefined);
  const showIssue = !inReadingView && !within && (issueKey !== null || documentOwner !== undefined);

  // biome-ignore lint/correctness/useExhaustiveDependencies: each value here that the effect does not read is a trigger: a commit that changes it draws, removes or rewords a part of the head, and the effect reads the parts' widths from the head as that commit left it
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
      if (kind === "approval" || key !== undefined || !showIssue) {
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
              title:
                issueElement === null || issueTitle === undefined
                  ? undefined
                  : issueTitleRoom(issueElement, issueTitle),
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
    for (const part of headElement.querySelectorAll("[data-ask-head-issue] > *"))
      observer?.observe(part);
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
    issueTitle,
    kind,
    priority?.from,
    priority?.level,
    showIssue,
    snoozedUntil,
    state,
    word,
  ]);

  const issuePlace: HeadIssue | undefined = !showIssue
    ? undefined
    : issueKey !== null
      ? {
          issue: {
            elementTiming: head.issue?.elementTiming,
            issueKey,
            title: issueTitle ?? "",
            to: head.issue?.to,
          },
        }
      : documentOwner === undefined
        ? undefined
        : {
            document: {
              elementTiming: head.issue?.elementTiming,
              look: "control",
              name: documentName,
              project: documentOwner.project,
              slug: documentOwner.slug,
              to: head.issue?.to,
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
              ...more,
              onNextChange: actions?.onNextChange,
              onShowInDocument: actions?.onShowInDocument,
              onSkipToAnswer: actions?.onSkipToAnswer,
              openPage: actions?.openPage,
              reference,
            },
            mute: actions?.dismissThread === undefined ? undefined : { inMenu: assignInMenu },
            snooze,
          },
          flow: "wrap",
          issue: issuePlace,
          kind: {
            compact: compactKind,
            compactInTightHead: showIssue
              ? undefined
              : actions?.dismissThread === undefined
                ? "ask"
                : "thread",
            kind,
          },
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
