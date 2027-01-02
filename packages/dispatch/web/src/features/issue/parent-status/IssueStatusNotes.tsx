import type { ReactNode } from "react";

import { doubtedNote } from "../../writes/keyed-write";
import { refusedNote } from "../../writes/useKeyedWrite";
import { ParentStatusDialog } from "./ParentStatusDialog";
import type { IssueStatusMove } from "./useIssueStatusMove";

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
          {doubtedNote(
            statusMove.refusal,
            `the new status of ${issueKey}`,
            "saved",
            "Picking the status again sends it as a new write."
          ) ?? refusedNote(`change the status of ${issueKey}`, statusMove.refusal)}
        </p>
      )}
      {statusMove.question === undefined ? null : (
        <ParentStatusDialog question={statusMove.question} />
      )}
    </>
  );
}
