import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { artifactQueryOptions, whoAmIQuery } from "../../api/queries";
import type { IssueAskThreadRow } from "../../api/types";
import { approvalDocuments } from "../doc/form-refusals";
import { ApprovalState } from "../inbox/ApprovalRequestReview";
import { AskCard, type AskCardHead } from "../inbox/AskCard";
import { AskAssignWritesProvider } from "../inbox/AssignToMe";
import { AskSnoozeWritesProvider } from "../inbox/useAskSnooze";
import { buildIssuePath } from "../refs/page-routes";
import { type AnswerTarget, useOutlineWriter } from "./outline-writer";
import { issueAskThreadsQuery } from "./useIssueTree";

/** An ask a host of the card holds, with its thread, and when the page's read of it answered. */
export interface RowAsk {
  readonly ask: IssueAskThreadRow;
  readonly updatedAt: number;
}

/** The ask a host of the card reads from `issueKey`'s asks, with its thread, or undefined while
 *  that read is out, where `askId` is undefined, or where no issue is named: the host draws its
 *  own words, options and record until the ask is here, so nothing it drew goes while the read
 *  runs.
 *
 *  It is one read for the page and not one per card (`issueAskThreadsQuery`), the same read
 *  today's Conversation tab makes; its key sits under the asks read's, so an answer written
 *  anywhere refreshes it. The card is seeded from it and reads no thread of its own. Dashboard
 *  names the issue it draws (`dashboard/WaitingList.tsx`), since it stands on today's page as
 *  well as the new one and so outside the page's writer. */
export function useIssueRowAsk(
  issueKey: string | undefined,
  askId: string | undefined
): RowAsk | undefined {
  const read = useQuery({
    ...issueAskThreadsQuery(issueKey ?? ""),
    enabled: askId !== undefined && issueKey !== undefined,
  });
  const ask = askId === undefined ? undefined : read.data?.find((row) => row.id === askId);
  return ask === undefined ? undefined : { ask, updatedAt: read.dataUpdatedAt };
}

/** The same, for a row of the new issue page, which reads the issue from the page's writer. */
export function useRowAsk(askId: string | undefined): RowAsk | undefined {
  return useIssueRowAsk(useOutlineWriter()?.issueKey, askId);
}

/** The first document an approval request covers, read under the document page's own key, as
 *  the Inbox's column reads it (`artifactQueryOptions`), so the card's approval state draws its
 *  chip: "Awaiting approval", "Approved v1", "Changes requested", "Approved v1 · changed
 *  since" (the design's Part 2, 9.6 row 2). A question covers none and reads nothing. */
function useRequestArtifact(ask: IssueAskThreadRow | undefined) {
  const approval = ask?.kind === "approval" ? ask.approval : undefined;
  const id = approvalDocuments(approval)[0]?.artifact_id;
  return useQuery({ ...artifactQueryOptions(id ?? ""), enabled: id !== undefined }).data;
}

/** The reader, for the head's Assign to me: the page holds this read already, so it costs no
 *  request of its own. Whether nobody holds the issue is the host's to say (`unassigned`): the
 *  issue's asks read carries no issue, and the host has one. */
function useViewer(): string | undefined {
  return useQuery(whoAmIQuery()).data?.login;
}

/**
 * A question drawn on a row of an issue page as the one ask card (`inbox/AskCard.tsx`, the
 * design's 9.1): the same frame, head, question, options, thread and answer box the Inbox's
 * reading pane draws, without the issue line, since the page is that issue. Three hosts draw
 * it: the Decisions view's question rows, which draw every question as the card, whole and
 * uncut (the owner's finding of 2026-11-30 22:49Z, "the same card that you would see in your
 * inbox"), the conversation outline's question row while the reader has opened its answer,
 * which Answer and Change answer open (`OutlineWriter.answer`), and each question and approval
 * request of Dashboard's list, on today's page and the new one (`dashboard/WaitingList.tsx`).
 *
 * The card is where the answer is written: its own Answer sends the answer, and its Change
 * answer opens the settled one and saves the change under `expected_answer_at`, through the
 * routes every other card writes by (`inbox/useAskAnswerForm.ts`). So the page writes no answer
 * form of its own.
 */
export function AskRowCard({
  held,
  priority,
  read,
  unassigned,
  urgentMark,
}: {
  /** The answer the page's writer holds for this row, which decides how the card opens: a
   *  change of the reader's settled answer where Change answer set it (`AnswerTarget.replacing`),
   *  and the question's own answer for every other row. */
  held?: AnswerTarget | undefined;
  /** The issue's priority, which the head draws beside the kind: the asks read carries none, so
   *  a host that holds the issue hands its own (`AskCardHead.priority`). */
  priority?: AskCardHead["priority"];
  /** The ask and when the page's read of it answered (`useRowAsk`), which seeds the card's
   *  thread. */
  read: RowAsk | undefined;
  /** Whether nobody holds the issue, which the head's Assign to me asks for: a host that holds
   *  the issue hands it, and one that does not offers no Assign to me. */
  unassigned?: boolean;
  /** P0's mark in the head's priority, which the page the card stands on names
   *  (`AskCardHead.urgentMark`): Dashboard's list draws the cards of today's page and the new
   *  one, so the list says which. */
  urgentMark?: AskCardHead["urgentMark"];
}): ReactNode {
  // Read before the early return, as every hook must be: the artifact's read is held out until
  // an ask with a request is here.
  const artifact = useRequestArtifact(read?.ask);
  const viewer = useViewer();
  if (read === undefined) return null;
  const { ask, updatedAt } = read;
  return (
    // The card draws its own Assign to me and Snooze writes, by ask, as an Inbox holds them for
    // its rows (`AskAssignWritesProvider`): this page lists one card per ask and folds no row
    // away, so each card is the whole list its controls need.
    <AskAssignWritesProvider>
      <AskSnoozeWritesProvider>
        <div className="my-1 min-w-0" data-row-ask-card={ask.id}>
          <AskCard
            // The request's state, as the Inbox's column draws it under the question (the design's
            // 9.6 row 2): the document's chip and each document the request covers.
            approvalState={
              ask.kind === "approval" ? <ApprovalState artifact={artifact} ask={ask} /> : undefined
            }
            ask={ask}
            // The head the Inbox's reading pane draws, without the issue line, since the page is
            // that issue (the design's 9.1): the kind, the urgency, the issue's priority, Snooze
            // and the "⋯" menu. Snooze writes what the Inbox's Snooze writes (`useAskSnooze`).
            // "Open page" in that menu opens the ask's own address, the whole thread, which is
            // where a list of cards sends a reader who wants more than the row holds; the Inbox's
            // own hosts send them to the issue or document page they are not on.
            head={{
              // Assign to me and Snooze, as the Inbox's hosts offer them.
              assigns: true,
              issueLine: false,
              snoozes: true,
              unassigned,
              ...(viewer === undefined ? {} : { viewer }),
              // An ask of a project document has no issue page, so it offers no Open page.
              ...(ask.issue_key === null
                ? {}
                : { openPage: buildIssuePath({ id: ask.id, key: ask.issue_key, kind: "ask" }) }),
              priority,
              urgentMark,
            }}
            initialSelected={held?.selected}
            initialThread={{ ask, ...ask.thread }}
            initialThreadUpdatedAt={updatedAt}
            mode={held?.replacing === undefined ? "answer" : "change"}
            variant="compact"
          />
        </div>
      </AskSnoozeWritesProvider>
    </AskAssignWritesProvider>
  );
}
