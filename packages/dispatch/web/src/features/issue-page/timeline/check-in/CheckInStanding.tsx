import type { InboxRow } from "@legion/contracts";
import { ChipText } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { inboxQuery, issueMilestonesQuery, whoAmIQuery } from "../../../../api/queries";
import { useRelativeTimeTick } from "../../../../components/list/age";
import { useNearScreen } from "../../../../hooks/useQueriesOnScreen";
import {
  CHECK_IN_STANDING_WORDS,
  ChipRoom,
  LatenessChip,
} from "../../../inbox/check-ins/CheckInStandingChips";
import { checkInReport } from "../../../inbox/check-ins/check-in-report";
import { useHoldProjectKeys } from "../../../refs/project-keys";
import { commentQuery } from "../../../refs/reference-target";
import { wallClock } from "../../plan-filter/gantt-time";
import { type InboxAskStates, issueCourse, milestoneSteps } from "../issue-course";
import { useMilestonesShown } from "../milestone-due-write";
import { useLinkedAsks } from "./linked-asks";
import { inboxAskOfIssue, waitingOnYou } from "./waiting-on-you";

/** How many issues the issue waits for that are not done, where its record says. */
export function unmetBlockers(issue: object): number {
  if (!("unmet_blockers" in issue)) return 0;
  return Array.isArray(issue.unmet_blockers) ? issue.unmet_blockers.length : 0;
}

/** The asks the reader's Inbox holds, from the Inbox's own read; it reads nothing itself. */
export function useInboxAsks(): readonly InboxRow[] | undefined {
  return useQuery({ ...inboxQuery(), enabled: false }).data;
}

/** The states of the asks the reader's Inbox holds, by their ids, from the Inbox's own read;
 *  it reads nothing itself. */
export function useInboxAskStates(): InboxAskStates {
  const asks = useInboxAsks();
  return useMemo(() => new Map((asks ?? []).map((ask) => [ask.id, ask.state])), [asks]);
}

/** The From you items of the newest report in a check-in's thread, where the thread's read is
 *  already held (the pane's, or any other); it reads nothing itself. */
function useHeldFromYou(threadId: string): readonly string[] | undefined {
  const thread = useQuery({ ...commentQuery(threadId), enabled: false }).data;
  return useMemo(
    () =>
      thread === undefined
        ? undefined
        : (checkInReport([thread.comment, ...(thread.replies ?? [])])?.fields?.from_you ?? []),
    [thread]
  );
}

/**
 * How a check-in's issue stands, first on its Inbox row's second line, in the list's chip form:
 * "Waiting on you", "Late" or "Likely late", and "Blocked" (`issueCourse`). Waiting on you stands
 * where a milestone waits for an open ask asked of the reader, where the reader's Inbox holds an
 * open ask of the issue for them, or where the newest report of the thread lists something under
 * From you (`waitingOnYou`). A row reads its issue's milestone list and nothing else, and only
 * while it is on the screen or near it, so a live event reads again only the rows on the screen
 * that it concerns; the Inbox's asks and the thread's report it takes from reads already held.
 * Its pane also says Blocked for an issue the issue waits for, which the row does not read. The
 * chips come after the row; `ChipRoom` keeps the row still when they do, and watches the screen.
 */
export function CheckInStanding({
  fromYou: fromYouOnRow = false,
  issueKey,
  threadId,
}: {
  fromYou?: boolean;
  issueKey: string;
  threadId: string;
}): ReactNode {
  useRelativeTimeTick(true);
  // A check-in's report names issues by key, which needs the project list; a list with no check-in
  // row reads nothing.
  useHoldProjectKeys();
  const [near, nearRef] = useNearScreen();
  const milestones = useMilestonesShown(
    issueKey,
    useQuery({ ...issueMilestonesQuery(issueKey), enabled: near }).data
  );
  const clock = useMemo(() => wallClock(new Intl.DateTimeFormat().resolvedOptions().timeZone), []);
  const reader = useQuery({ ...whoAmIQuery(), enabled: false }).data?.login;
  const asks = useInboxAsks();
  const inbox = useInboxAskStates();
  const fromYou = useHeldFromYou(threadId);
  // The row reads no ask: it takes the states the pane's reads and the Inbox's own asks hold.
  const linked = useLinkedAsks(fromYou, false, inbox);
  const course =
    milestones === undefined
      ? undefined
      : issueCourse(milestoneSteps(milestones, clock), Date.now(), reader, inbox);
  const waiting =
    (fromYou === undefined && fromYouOnRow) ||
    waitingOnYou(course?.waitingOnYou, inboxAskOfIssue(asks, issueKey, reader), fromYou, linked) !==
      undefined;
  return (
    <>
      <ChipRoom ref={nearRef} />
      {waiting ? (
        <span className="flex max-w-full shrink-0" data-check-in-standing="waiting-on-you">
          <ChipText label={CHECK_IN_STANDING_WORDS.waiting_on_you} tone="waiting" />
        </span>
      ) : null}
      <LatenessChip lateness={course?.lateness} />
      {course?.blocked === true ? (
        <span className="flex max-w-full shrink-0" data-check-in-standing="blocked">
          <ChipText label={CHECK_IN_STANDING_WORDS.blocked} tone="waiting" />
        </span>
      ) : null}
    </>
  );
}
