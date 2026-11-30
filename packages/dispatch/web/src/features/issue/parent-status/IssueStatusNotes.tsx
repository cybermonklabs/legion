import type { ReactNode } from "react";

import { SendStoppedError } from "../../writes/keyed-write";
import { refusedNote } from "../../writes/useKeyedWrite";
import { ParentStatusDialog } from "./ParentStatusDialog";
import type { IssueStatusMove } from "./useIssueStatusMove";
import { stoppedStatusChangeNote } from "./useParentStatusMove";

/**
 * What an issue header shows of its status writes' question (`useIssueStatusMove`): why the dry
 * run of the newest one was refused, or why a chosen write was refused or stopped after the
 * question closed, and the question while it is open. A stopped write may have been made, so it is
 * said in the question's own words (`stoppedStatusChangeNote`), never as a refusal; any other
 * refusal is said as the header says why for a write it shows refused itself (`refusedNote`).
 * `noteClassName` is the header's own look for a refusal.
 */
export function IssueStatusNotes({
  issueKey,
  noteClassName,
  statusMove,
}: {
  issueKey: string;
  noteClassName: string;
  statusMove: Pick<IssueStatusMove, "question" | "refusal">;
}): ReactNode {
  return (
    <>
      {statusMove.refusal === undefined ? null : (
        <p className={noteClassName} role="alert">
          {statusMove.refusal instanceof SendStoppedError
            ? stoppedStatusChangeNote()
            : refusedNote(`change the status of ${issueKey}`, statusMove.refusal)}
        </p>
      )}
      {statusMove.question === undefined ? null : (
        <ParentStatusDialog question={statusMove.question} />
      )}
    </>
  );
}
