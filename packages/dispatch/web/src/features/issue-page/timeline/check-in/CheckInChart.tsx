import type { ApprovalGateLine } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { issueCheckInQuery } from "../../../../api/check-ins";
import {
  issueMilestonesQuery,
  issueQuery,
  issueTimelineQuery,
  whoAmIQuery,
} from "../../../../api/queries";
import { useRelativeTimeTick } from "../../../../components/list/age";
import { checkInReport } from "../../../inbox/check-ins/check-in-report";
import { useLastCheck } from "../../../inbox/check-ins/last-check";
import { plainCheckIn } from "../../../inbox/check-ins/plain-check-in";
import { useHoldProjectKeys } from "../../../refs/project-keys";
import { commentQuery } from "../../../refs/reference-target";
import { wallClock } from "../../plan-filter/gantt-time";
import { issueStanding } from "../issue-standing";
import { useMilestonesShown } from "../milestone-due-write";
import { finishedSince } from "../since-last-check";
import { Timeline } from "../Timeline";
import { CheckInHead, type CheckInHeadFacts } from "./CheckInHead";
import { unmetBlockers, useInboxAskStates, useInboxAsks } from "./CheckInStanding";
import { useLinkedAsks } from "./linked-asks";
import { inboxAskOfIssue, waitingOnYou } from "./waiting-on-you";

export const CHECK_IN_CHART_WORDS = {
  label: "How the issue stands",
} as const;

/**
 * The head and chart of a check-in's issue in the Inbox's thread pane, above the thread: the
 * newest report with the facts Dispatch knows (`CheckInHead`), then the issue's Timeline in its
 * compact form, both measured from the reader's last look at this thread (`useLastCheck`). It
 * stands in the pane's body as an approval's document does, with no card of its own, and the
 * thread follows it under a rule. The thread's read is the one the thread below draws from. The
 * Inbox draws it through `CheckInChartSlot`, which app.tsx fills.
 */
export function CheckInChart({
  gate,
  issueKey,
  readThrough,
  threadId,
}: {
  /** The approval of the issue's documents, as the thread's row shows it. */
  gate?: readonly ApprovalGateLine[] | undefined;
  issueKey: string;
  readThrough: string | undefined;
  threadId: string;
}): ReactNode {
  useRelativeTimeTick(true);
  const thread = useQuery(commentQuery(threadId)).data;
  const newest = useMemo(
    () =>
      thread === undefined
        ? undefined
        : [thread.comment, ...(thread.replies ?? [])]
            .map((comment) => comment.created_at)
            .reduce((one, other) => (Date.parse(other) > Date.parse(one) ? other : one)),
    [thread]
  );
  const checkedAt = useLastCheck(threadId, readThrough, newest);
  const read = useQuery(issueTimelineQuery(issueKey)).data;
  const milestones = useMilestonesShown(issueKey, useQuery(issueMilestonesQuery(issueKey)).data);
  const issue = useQuery(issueQuery(issueKey)).data;
  const reader = useQuery(whoAmIQuery()).data?.login;
  const asks = useInboxAsks();
  const inbox = useInboxAskStates();
  const checkIn = useQuery(issueCheckInQuery(issueKey)).data?.check_in;
  const clock = useMemo(() => wallClock(new Intl.DateTimeFormat().resolvedOptions().timeZone), []);
  const report = useMemo(
    () =>
      thread === undefined ? undefined : checkInReport([thread.comment, ...(thread.replies ?? [])]),
    [thread]
  );
  const linked = useLinkedAsks(report?.fields?.from_you, true);
  // The report names issues by key, which needs the project list.
  useHoldProjectKeys();
  const taskNames = useMemo(
    () => new Map((read?.tasks ?? []).map((task) => [task.key, task.label])),
    [read?.tasks]
  );
  const now = Date.now();
  const closed = issue !== undefined && issue.closed_at !== null;
  const standing =
    read === undefined || milestones === undefined
      ? undefined
      : issueStanding(read, milestones, now, clock, reader, inbox);
  const facts: CheckInHeadFacts = {
    // Blocked by an issue it waits for, or by a milestone its owner marked blocked.
    blocked:
      !closed && ((issue !== undefined && unmetBlockers(issue) > 0) || standing?.blocked === true),
    since:
      read === undefined || milestones === undefined || checkedAt === undefined || closed
        ? undefined
        : {
            at: new Date(checkedAt).toISOString(),
            finished: finishedSince(read, milestones, checkedAt),
          },
    standing,
    // As the issue's row says it: a milestone's ask, an open ask of the issue in the reader's
    // Inbox, or the newest report's From you; a closed issue waits on no one.
    waitingOnYou: closed
      ? undefined
      : waitingOnYou(
          standing?.waitingOnYou,
          inboxAskOfIssue(asks, issueKey, reader),
          report?.fields?.from_you,
          linked
        ),
  };
  // The chart stands for an issue with milestones; with neither a report form nor milestones the
  // head names only the next check-in and its chips, and the thread reads as any thread
  // (`plainCheckIn`, which ThreadBody reads too).
  // While the milestones are read, or where their read failed, the Timeline says so itself.
  const charted = milestones === undefined || milestones.length > 0;
  const plain = plainCheckIn(report, milestones);
  return (
    <section
      aria-label={CHECK_IN_CHART_WORDS.label}
      className={`mt-2 flex min-w-0 flex-col gap-3 ${plain ? "mb-2" : "mb-4 border-b border-line pb-4"}`}
      data-inbox-check-in-chart={issueKey}
      data-inbox-check-in-plain={plain ? "" : undefined}
    >
      <CheckInHead
        facts={plain ? { ...facts, since: undefined, standing: undefined } : facts}
        gate={gate}
        report={plain ? undefined : report}
        schedule={
          checkIn === undefined || checkIn === null || checkIn.thread_id !== threadId
            ? undefined
            : { checkIn, issueKey }
        }
        taskNames={taskNames}
      />
      {charted ? <Timeline checkedAt={checkedAt} compact issueKey={issueKey} /> : null}
    </section>
  );
}
