import { MAX_ISSUE_BLOCKERS } from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";

import { ApiError, issuePatchRequest } from "../../api/client";
import { landIssueWrite } from "../../api/issue-cache";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import type { BlockedByRefusalWords } from "./page-words";

export interface BlockedByRefusal {
  readonly key?: string;
  readonly words: BlockedByRefusalWords;
}

export interface BlockedByWrite {
  readonly error: BlockedByRefusal | string | undefined;
  readonly forgetRefusal: () => void;
  readonly pending: boolean;
  readonly save: (keys: readonly string[]) => void;
  readonly unansweredLine: string | undefined;
}

export function blockedByRefusal(
  error: unknown,
  issueKey: string,
  sent: readonly string[]
): BlockedByRefusal | undefined {
  if (!(error instanceof ApiError)) return undefined;
  const named = error.message.split(/[^A-Z0-9-]+/u);
  const key = [issueKey, ...sent].find((one) => named.includes(one));
  if (error.code === "DEPENDENCY_CYCLE") {
    return key === undefined ? { words: "too_deep" } : { key, words: "cycle" };
  }
  if (error.code !== "BLOCKED_BY_INPUT") return undefined;
  if (key !== undefined) return { key, words: key === issueKey ? "itself" : "not_found" };
  return sent.length > MAX_ISSUE_BLOCKERS ? { words: "too_many" } : undefined;
}

export function useIssueBlockedBy(issueKey: string, onSaved: () => void): BlockedByWrite {
  const queryClient = useQueryClient();
  const guard = useSubmitGuard();
  const write = useKeyedWrite({
    inline: true,
    label: (keys: readonly string[]) =>
      keys.length === 0 ? `${issueKey} waits on nothing` : `${issueKey} waits on ${keys.join(" ")}`,
    target: () => `issue:${issueKey}`,
    request: (keys: readonly string[]) => issuePatchRequest(issueKey, { blocked_by: [...keys] }),
    onSettled: () => guard.release(),
    onSuccess: (next) => {
      landIssueWrite(queryClient, issueKey, next);
      onSaved();
    },
  });
  const stopped = write.error instanceof SendStoppedError;
  const ended = write.isError && !stopped ? write.error : null;
  return {
    error:
      ended instanceof ApiError
        ? (blockedByRefusal(ended, issueKey, write.variables ?? []) ?? ended.message)
        : undefined,
    forgetRefusal: () => {
      if (write.isError) write.reset();
    },
    pending: write.isPending,
    save: (keys) => {
      guard.guard(() => write.mutate(keys));
    },
    unansweredLine: stopped
      ? stoppedWriteNote(`what ${issueKey} waits on`, "saved", {
          anew: "Saving again sends what the box holds now as a new write.",
        })
      : ended !== null && !(ended instanceof ApiError)
        ? `Could not save what ${issueKey} waits on.`
        : undefined,
  };
}
