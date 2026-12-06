import {
  MAX_ISSUE_BLOCKERS,
  MAX_ISSUE_MERGE_AFTER,
} from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";

import { ApiError, issuePatchRequest } from "../../api/client";
import { landIssueWrite } from "../../api/issue-cache";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { blockedByControlName, mergeAfterControlName } from "./details-names";
import { HELP_LINES } from "./page-structure";
import { BLOCKED_BY_REFUSALS, CONTROL_LABELS, MERGE_AFTER_REFUSALS } from "./page-words";

/** One list of issues an issue names, which Details draws and edits in a row of its own: the
 *  issues it waits on to start (`blocked_by`), and the issues whose merge must complete before
 *  its merge enters the merge queue (`merge_after`), which hold no start. A write of either list
 *  leaves the other as it stands. */
export type IssueLinkKind = "blocked_by" | "merge_after";

/** One of the page's sentences for a refusal, cut where the issue it is about goes. */
interface RefusalSentence {
  readonly after: string;
  readonly before: string;
}

/**
 * What tells one list from the other, everywhere Details draws or writes it: the code Dispatch
 * refuses its input with and the cap on that input (`packages/envoy/internal/dispatch/api/
 * issue_parent.go`'s `blockedByLink` and `mergeAfterLink`), the page's sentences for its
 * refusals, the words its row and its editor say, and the name its control answers to
 * (`details-names.ts`), by which the add menu reaches Blocked by's control. `relation` is how a
 * sentence names the list: "CORE-1 waits on CORE-2", "what CORE-1 merges after".
 */
export const ISSUE_LINK_LISTS = {
  blocked_by: {
    cap: MAX_ISSUE_BLOCKERS,
    controlName: blockedByControlName,
    help: HELP_LINES.blocked_by,
    helpId: "issue-blocked-by-help",
    input: "BLOCKED_BY_INPUT",
    refusals: BLOCKED_BY_REFUSALS,
    relation: "waits on",
    save: CONTROL_LABELS.save_blocked_by,
  },
  merge_after: {
    cap: MAX_ISSUE_MERGE_AFTER,
    controlName: mergeAfterControlName,
    help: HELP_LINES.merge_after,
    helpId: "issue-merge-after-help",
    input: "MERGE_AFTER_INPUT",
    refusals: MERGE_AFTER_REFUSALS,
    relation: "merges after",
    save: CONTROL_LABELS.save_merge_after,
  },
} as const satisfies Record<IssueLinkKind, unknown>;

/** A refusal of a list the page has a sentence for (`BLOCKED_BY_REFUSALS`,
 *  `MERGE_AFTER_REFUSALS`), with the issue it is about where the refusal names one. */
export interface IssueLinkRefusal {
  readonly key?: string;
  readonly sentence: RefusalSentence;
}

export interface IssueLinksWrite {
  /** Why Dispatch refused the last save, until the next save starts or the control forgets it
   *  (`forgetRefusal`): one of the page's sentences for a refusal it knows, else Dispatch's answer
   *  (its message, or the client's line for an answer that carried none, as the page's other
   *  controls mark it too); `undefined` for a save that ended without Dispatch's answer, which
   *  `unansweredLine` says. */
  readonly error: IssueLinkRefusal | string | undefined;
  /** Drops that refusal, so an editor opened again never draws the one before it. */
  readonly forgetRefusal: () => void;
  readonly pending: boolean;
  /** Saves the list. `onSaved` runs on a landing and on nothing else, so the editor stays open
   *  over a refusal with the reader's list still in it. */
  readonly save: (keys: readonly string[]) => void;
  /** The page's own line for the last save where it ended without Dispatch's answer, until the
   *  next save starts or the control forgets it (`forgetRefusal`): the sentence of a save the
   *  reader stopped, which may have been saved, or the line of a save that ended in an error of
   *  the page's own; `undefined` otherwise. It is the page's words, where `error` may be
   *  Dispatch's. */
  readonly unansweredLine: string | undefined;
}

/**
 * Which of the page's sentences a refusal of the `kind` list `sent` is, by its `code`
 * (`packages/envoy/internal/dispatch/api/issue_parent.go`): the list's input code names an issue
 * Dispatch has none of, the issue itself, or - naming none - a list over the list's cap;
 * `DEPENDENCY_CYCLE` the issue the list would make wait on itself, or - naming none - a chain
 * longer than Dispatch follows; and, for a merge order alone, `MERGE_ORDER_UNAVAILABLE` an issue
 * whose repository runs no merge window that enforces one (`merge_order.go`), and `ISSUE_CLOSED`
 * a list that is not empty on a closed issue, which takes only the clearing of its merge order
 * (`issue_patch.go`).
 * The key is the one of this issue's and `sent` the server's message names, so the sentence
 * carries the server's detail as a value and never its words. Undefined for every other answer,
 * which the editor says as it always has.
 */
export function issueLinkRefusal(
  kind: IssueLinkKind,
  error: unknown,
  issueKey: string,
  sent: readonly string[]
): IssueLinkRefusal | undefined {
  if (!(error instanceof ApiError)) return undefined;
  const list = ISSUE_LINK_LISTS[kind];
  const named = error.message.split(/[^A-Z0-9-]+/u);
  const key = [issueKey, ...sent].find((one) => named.includes(one));
  if (error.code === "DEPENDENCY_CYCLE") {
    return key === undefined
      ? { sentence: list.refusals.too_deep }
      : { key, sentence: list.refusals.cycle };
  }
  if (kind === "merge_after" && error.code === "MERGE_ORDER_UNAVAILABLE") {
    return { sentence: MERGE_AFTER_REFUSALS.unavailable };
  }
  if (kind === "merge_after" && error.code === "ISSUE_CLOSED") {
    return { sentence: MERGE_AFTER_REFUSALS.closed };
  }
  if (error.code !== list.input) return undefined;
  if (key !== undefined) {
    return {
      key,
      sentence: key === issueKey ? list.refusals.itself : list.refusals.not_found,
    };
  }
  return sent.length > list.cap ? { sentence: list.refusals.too_many } : undefined;
}

/**
 * The one way the panel writes one list of an issue's (`kind`): the issues it waits on
 * (`blocked_by`), or the issues it merges after (`merge_after`). The write names that list alone,
 * so Dispatch leaves the other as it stands.
 *
 * A refused list is refused for a reason the reader can mend - "CORE-9 not found", "CORE-1
 * cannot be blocked by itself", a repository whose merge window enforces no merge order - so the
 * write says what Dispatch refused and leaves the editor open with the typed list in it; there is
 * no Retry, because sending the same refused list again would be refused again
 * (`packages/dispatch/AGENTS.md`: a field's refusal belongs at its control).
 *
 * A save the reader stopped is no refusal: it may have been saved. The editor stays open over it
 * too, and says so in the words every surface says such a write in (`stoppedWriteNote`), with the
 * field named as the editor's other lines name it. Its Save is a press of its own, a new write
 * under a key of its own of what the box holds then, so the sentence says that and not that the
 * stopped save is asked again under its key.
 *
 * A save that ends in an error of the page's own holds no word of Dispatch's, so the editor says
 * the page's own line for it, as it says a stopped save's (`unansweredLine`), kept apart from
 * what Dispatch said (`error`) for the control to mark each as whose words it is.
 */
export function useIssueLinks(
  issueKey: string,
  kind: IssueLinkKind,
  onSaved: () => void
): IssueLinksWrite {
  const queryClient = useQueryClient();
  const guard = useSubmitGuard();
  const { relation } = ISSUE_LINK_LISTS[kind];
  // One write of the issue's line (`issue:<key>`), as every other field write is, so an older
  // one still being tried never lands after a newer one.
  const write = useKeyedWrite({
    inline: true,
    label: (keys: readonly string[]) =>
      keys.length === 0
        ? `${issueKey} ${relation} nothing`
        : `${issueKey} ${relation} ${keys.join(" ")}`,
    target: () => `issue:${issueKey}`,
    request: (keys: readonly string[]) =>
      issuePatchRequest(
        issueKey,
        kind === "blocked_by" ? { blocked_by: [...keys] } : { merge_after: [...keys] }
      ),
    onSettled: () => guard.release(),
    onSuccess: (next) => {
      // The one landing every write of an issue's fields takes, the identity block's included.
      landIssueWrite(queryClient, issueKey, next);
      onSaved();
    },
  });
  const stopped = write.error instanceof SendStoppedError;
  // What ended the last save, unless the reader stopped it, which says its own sentence. Only an
  // `ApiError` carries Dispatch's answer; any other error is the page's own and has no words a
  // reader should be shown, so the page says its own line for it.
  const ended = write.isError && !stopped ? write.error : null;
  return {
    error:
      ended instanceof ApiError
        ? (issueLinkRefusal(kind, ended, issueKey, write.variables ?? []) ?? ended.message)
        : undefined,
    forgetRefusal: () => {
      if (write.isError) write.reset();
    },
    pending: write.isPending,
    save: (keys) => {
      guard.guard(() => write.mutate(keys));
    },
    unansweredLine: stopped
      ? stoppedWriteNote(`what ${issueKey} ${relation}`, "saved", {
          anew: "Saving again sends what the box holds now as a new write.",
        })
      : ended !== null && !(ended instanceof ApiError)
        ? `Could not save what ${issueKey} ${relation}.`
        : undefined,
  };
}
