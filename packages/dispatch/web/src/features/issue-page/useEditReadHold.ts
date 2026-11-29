import { useEffect, useRef, useState } from "react";

import { useListReadBound } from "../../api/read-bound";
import type { HoldAfterSave } from "../conversation/send-request";
import { issueCommentsQuery } from "./useIssueTree";

/**
 * The issue page's edit of the reader's own comment, held through the read after its save: the
 * edit line's (`IssueComposer.tsx`'s `EditLine`) and Threads' edit box's (`CommentEditBox`). The
 * composer hands the host its hold as the save's write lands (`MentionComposer`'s
 * `holdAfterSave`), which holds through `readAfterSave` - the read of the comments the outline,
 * the focused row's facts and Threads draw the comment from, and any read the host makes with it
 * - under the one hold of the issue's comments read, as `commentId`'s row (`useListReadBound`),
 * the hold the focused row's facts take for each of their rows (`FocusedNodeFacts`). Save stays
 * held until that read settles or its bound (`REQUEST_DEADLINE_MS`) ends, whichever is first.
 *
 * A read that settled within the bound ends the edit in the task the hold answers in (`onSent`
 * calls `leave`), as the save's landing did before it was held, so the composer never leaves the
 * page with the focus in it before the reader is put back. Where the bound ended first, the edit
 * is `saved`: the host draws, in the composer's place, why the read has not settled
 * (`unsettled`), with a Retry that reads it again (`readAgain`, held while `retrying`) and never
 * saves again, and the edit ends once that read settles - by that Retry, or the network back.
 * Either way the edit ends through the `leave` the host passed last.
 */
export function useEditReadHold({
  commentId,
  issueKey,
  leave,
  readAfterSave,
}: {
  readonly commentId: string;
  readonly issueKey: string;
  /** The edit ends: the reader is put back on the comment, and the composer goes. */
  readonly leave: () => void;
  /** Reads again what draws the saved comment, as the save's write lands. */
  readonly readAfterSave: () => Promise<unknown>;
}): {
  readonly holdAfterSave: HoldAfterSave;
  readonly onSent: () => void;
  readonly readAgain: () => void;
  readonly retrying: boolean;
  readonly saved: boolean;
  readonly unsettled: string | undefined;
} {
  const { unsettled, holdThrough, readAgain, retrying } = useListReadBound(
    issueCommentsQuery(issueKey).queryKey,
    commentId
  );
  const [saved, setSaved] = useState(false);
  // Whether the read after the latest save settled within the bound, as its hold answered.
  const settledInTime = useRef(false);
  const leaveNow = useRef(leave);
  leaveNow.current = leave;
  useEffect(() => {
    if (saved && unsettled === undefined) leaveNow.current();
  }, [saved, unsettled]);
  return {
    holdAfterSave: async (id, press) => {
      settledInTime.current = await holdThrough(id, readAfterSave(), press);
    },
    onSent: () => {
      if (settledInTime.current) leaveNow.current();
      else setSaved(true);
    },
    readAgain,
    retrying,
    saved,
    unsettled,
  };
}
