import type { Ask, InboxRow, InboxThreadType, MyReplyRow } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";
import { askUrgency } from "../../components/list/urgency-words";
import { usePageIssueQuery } from "../../hooks/usePageIssueQuery";
import { approvalDocuments } from "../doc/approval-documents";
import { projectArtifactQuery } from "../document/useProjectArtifact";
import { issuePriority } from "../issue/issue-priority";
import { askResolutionBadge } from "../refs/actor";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  type DocumentOwner,
} from "../refs/routes";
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
    shownDocument?: string;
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
    version:
      answer === "approved" && approvalDocuments(ask.approval).length <= 1
        ? ask.approval?.version
        : undefined,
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
          ? { artifactId: actions?.shownDocument ?? ask.approval.artifact_id, issueKey }
          : undefined,
      sessionAuthor: sessionHandles(ask.author),
    },
    snooze:
      actions?.snoozes !== true || ask.state !== "open" || snoozeState.state !== "ready"
        ? undefined
        : {
            askId: ask.id,
            label,
            until: isSnoozed({ snoozed_until: snoozeState.until }) ? snoozeState.until : null,
          },
  };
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
  const issue = useQuery({ ...usePageIssueQuery(issueKey ?? undefined), enabled: needsIssue }).data;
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
  const within = useWithinIssue(issueKey ?? undefined);
  const showIssue = !inReadingView && !within && (issueKey !== null || documentOwner !== undefined);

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
        copy={reference === undefined ? undefined : buildDispatchReference(reference)}
        head={{
          actions: {
            assign,
            dismiss: actions?.dismissThread,
            more: {
              ...more,
              onNextChange: actions?.onNextChange,
              onShowInDocument: actions?.onShowInDocument,
              onSkipToAnswer: actions?.onSkipToAnswer,
              openPage: actions?.openPage,
              reference,
            },
            snooze,
          },
          flow: "wrap",
          issue: issuePlace,
          kind: {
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
            word: state === "open" ? askUrgency(ask.urgency) : undefined,
          },
        }}
      />
      {reads}
    </>
  );
}
