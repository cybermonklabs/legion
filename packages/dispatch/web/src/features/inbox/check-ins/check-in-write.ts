import type { CheckInInput } from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";

import { issueCheckInQuery, refreshCheckIns, writeIssueCheckIn } from "../../../api/check-ins";
import { ApiError, type IssueCheckInPart } from "../../../api/client";
import { stoppedNote } from "../../writes/keyed-write";
import { useKeyedWrite } from "../../writes/useKeyedWrite";

export type CheckInActKind =
  | "agent"
  | "create"
  | "interval"
  | "move"
  | "pause"
  | "prompt"
  | "remove"
  | "resume";

export interface CheckInAct {
  readonly change: CheckInInput | null;
  readonly kind: CheckInActKind;
}

const ACT_WORDS: Readonly<Record<CheckInActKind, string>> = {
  agent: "Check-in agent changed",
  create: "Check-in turned on",
  interval: "Check-in schedule changed",
  move: "Check-in moved",
  pause: "Check-in paused",
  prompt: "Check-in question changed",
  remove: "Check-in turned off",
  resume: "Check-in resumed",
};

function isCheckInNotOwner(error: unknown): boolean {
  return error instanceof ApiError && error.status === 403 && error.code === "CHECK_IN_NOT_OWNER";
}

export function useCheckInWrite(issueKey: string, done?: (act: CheckInAct) => void) {
  const client = useQueryClient();
  const subject = `check-in:${issueKey}`;
  const write = useKeyedWrite<IssueCheckInPart, CheckInAct>({
    drawnFor: subject,
    issue: issueKey,
    label: (act) => ACT_WORDS[act.kind],
    method: "PATCH",
    onError: (error) => {
      if (isCheckInNotOwner(error)) {
        return client.invalidateQueries({
          exact: true,
          queryKey: issueCheckInQuery(issueKey).queryKey,
        });
      }
      return undefined;
    },
    write: (act, bounds) => writeIssueCheckIn(issueKey, act.change, bounds),
    onSuccess: (_answer, act) => {
      done?.(act);
      return refreshCheckIns(client);
    },
    refreshesUnanswered: () => true,
    subject: () => subject,
  });
  return { ...write, retry: isCheckInNotOwner(write.error) ? undefined : write.retry };
}

export type CheckInWrite = ReturnType<typeof useCheckInWrite>;

export function checkInWriteNote(write: CheckInWrite): string | undefined {
  if (!write.isError) return undefined;
  return stoppedNote(write, "this check-in", "saved") ?? write.error.message;
}
