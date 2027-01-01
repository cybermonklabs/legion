import type { CheckInInput } from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";

import { refreshCheckIns, writeIssueCheckIn } from "../../../api/check-ins";
import type { IssueCheckInPart } from "../../../api/client";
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

export function useCheckInWrite(issueKey: string, done?: (act: CheckInAct) => void) {
  const client = useQueryClient();
  return useKeyedWrite<IssueCheckInPart, CheckInAct>({
    issue: issueKey,
    label: (act) => ACT_WORDS[act.kind],
    method: "PATCH",
    write: (act, bounds) => writeIssueCheckIn(issueKey, act.change, bounds),
    onSuccess: (_answer, act) => {
      done?.(act);
      return refreshCheckIns(client);
    },
    refreshesUnanswered: () => true,
  });
}

export type CheckInWrite = ReturnType<typeof useCheckInWrite>;

export function checkInWriteNote(write: CheckInWrite): string | undefined {
  if (!write.isError) return undefined;
  return stoppedNote(write, "this check-in", "saved") ?? write.error.message;
}
