import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef } from "react";

import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import type { IssueAskRow, IssueAskThreadRow, IssueDetails } from "../../api/types";
import { rowText, textMarks } from "../dashboard/row-text";
import { AskCard } from "../inbox/AskCard";
import { setAnswerPick } from "../inbox/answer-drafts";
import { AskAssignWritesProvider } from "../inbox/AssignToMe";
import { ApprovalLines } from "../inbox/ReadingPaneHead";
import { AskSnoozeWritesProvider } from "../inbox/useAskSnooze";
import { CachedNaming } from "../refs/agent-registry";
import { buildIssuePath } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-target";
import type { AnswerTarget } from "./outline-writer";

/** The issue page already reads its asks; the row uses that read rather than inventing an ask. */
export function useIssueRowAsk(issueKey: string, askId: string | undefined): IssueAskRow | undefined {
  const read = useQuery({ ...issueAsksQuery(issueKey), ...EVENT_FRESH, enabled: askId !== undefined });
  const ask = read.data?.find((row) => row.id === askId);
  return ask !== undefined && typeof ask.question === "string" ? ask : undefined;
}

/** A question on the Decisions page, with the same head, body and writes as the Inbox card. */
export function AskRowCard({
  ask,
  held,
  issue,
  onChangeEnd,
}: {
  ask: IssueAskRow;
  held?: AnswerTarget;
  issue: IssueDetails;
  onChangeEnd?: () => void;
}): ReactNode {
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const snapshot = "thread" in ask ? (ask as IssueAskThreadRow) : undefined;
  const selectedBeforeCard = useRef(held?.replacing === undefined ? held?.selected : undefined);
  useLayoutEffect(() => {
    const selected = selectedBeforeCard.current;
    selectedBeforeCard.current = undefined;
    if (selected === undefined || selected.length === 0) return;
    setAnswerPick(ask.id, (current) =>
      current.selected.length === 0 && !current.other && !current.held
        ? { ...current, selected }
        : current
    );
  }, [ask.id]);
  return (
    <CachedNaming.Provider value={true}>
      <AskAssignWritesProvider>
        <AskSnoozeWritesProvider>
          <div className="my-1 min-w-0" data-row-ask-card={ask.id}>
            <AskCard
              agentNames="cache"
              approvalState={
                issue.approval_gate?.length ? (
                  <ApprovalLines gate={issue.approval_gate} />
                ) : undefined
              }
              ask={ask}
              head={{
                issue: { key: issue.key, title: issue.title, status: issue.status },
                priority: {
                  priority: issue.priority,
                  priority_from: issue.priority_from,
                  resolved_priority: issue.resolved_priority,
                  urgentMark: "bars",
                },
                actions: {
                  assigns: true,
                  snoozes: true,
                  viewer,
                  openPage: buildIssuePath({ id: ask.id, key: issue.key, kind: "ask" }),
                },
              }}
              initialThread={
                snapshot === undefined ? undefined : { ask: snapshot, ...snapshot.thread }
              }
              key={`${ask.id}:${held?.replacing === undefined ? "answer" : "change"}`}
              marks={textMarks}
              mode={held?.replacing === undefined ? "answer" : "change"}
              onChangeEnd={onChangeEnd}
              palette="page"
              renderText={rowText}
              takeInitialChangeFocus={() => {
                const active = document.activeElement;
                return (
                  held !== undefined &&
                  active instanceof Element &&
                  active.closest("[data-node-row]")?.getAttribute("data-node-id") === held.nodeId
                );
              }}
              variant="compact"
            />
          </div>
        </AskSnoozeWritesProvider>
      </AskAssignWritesProvider>
    </CachedNaming.Provider>
  );
}
