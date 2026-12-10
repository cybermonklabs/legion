import { useDndMonitor } from "@dnd-kit/core";
import { createContext, type ReactNode, useContext, useEffect, useRef, useState } from "react";

import { apiErrorMessage } from "../../api/client";
import { CappedGroup, type OpenedGroups } from "../../components/CappedGroup";
import { heldPress } from "../../components/held-press";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { ISSUE_ROW_ATTRIBUTE } from "../project/issues-table-model";
import { ReferenceLink } from "../refs/ReferenceLink";
import { standsFailed } from "../refs/reference-target";
import { Timestamp } from "../refs/Timestamp";
import { rankWords } from "./list-declaration";
import type { IssueListRankMark } from "./list-rank";

const RankMarksContext = createContext<
  | {
      readonly marks: ReadonlyMap<string, IssueListRankMark>;
      readonly opened: OpenedGroups;
    }
  | undefined
>(undefined);

/**
 * Holds the loaded pages' drawn rank marks from drag start until drop or cancel. A failure or
 * inherited chain can grow rows above the pointer; ViewportAnchor then scrolls the box while
 * dnd-kit still uses its drag measurements, changing the drop place. Holding the marks prevents
 * that growth without truncating chains or reserving a fixed height. Queries keep reading, and
 * the latest marks draw when the drag ends. This provider sits inside ListMoveRows' DndContext.
 */
export function RankMarks({
  children,
  marks,
  opened,
}: {
  children: ReactNode;
  marks: ReadonlyMap<string, IssueListRankMark>;
  opened: OpenedGroups;
}): ReactNode {
  const [held, setHeld] = useState<ReadonlyMap<string, IssueListRankMark>>();
  useDndMonitor({
    onDragCancel: () => setHeld(undefined),
    onDragEnd: () => setHeld(undefined),
    onDragStart: () => setHeld(marks),
  });
  return (
    <RankMarksContext.Provider value={{ marks: held ?? marks, opened }}>
      {children}
    </RankMarksContext.Provider>
  );
}

/** The across row's rank, in fixed groups: Source, Chain, Lending, or the not-read notice and
 *  Retry. Each group wraps inside the title cell, including an arbitrarily long key or trunk.
 *  Pending reads keep an empty line, not a loading control that shifts its neighbours. The
 *  table owns each capped group's open state so virtual rows keep the reader's choice. */
export function RankMark({ issueKey }: { issueKey: string }): ReactNode {
  const context = useContext(RankMarksContext);
  const mark = context?.marks.get(issueKey);
  const root = useRef<HTMLDivElement>(null);
  const retried = useRef(false);
  const retryRef = useFocusHandOff(
    () => root.current?.closest<HTMLElement>(`[${ISSUE_ROW_ATTRIBUTE}]`),
    retried
  );
  const lastFailure = useRef<unknown>(null);
  if (mark?.read.error != null) lastFailure.current = mark.read.error;
  // A failure answers the press without removing Retry; no later update owes its focus.
  useEffect(() => {
    retried.current = false;
  }, [mark?.read.dataUpdatedAt, mark?.read.errorUpdateCount, retried]);
  if (mark === undefined || context === undefined) return null;
  const { read, entry, lending } = mark;
  const answer = read.data;
  let reason: string | undefined;
  // A retry of an unanswered read clears its error while out, but keeps the last reason drawn.
  if (read.isError || standsFailed(read))
    reason = apiErrorMessage(read.error ?? lastFailure.current, rankWords.failed);
  else if (answer !== undefined && "unread" in answer) reason = answer.unread.reason;
  else if (answer !== undefined && entry === undefined) reason = rankWords.missing;

  // Source: the rank the issue takes, its own or the one it inherits.
  let source: ReactNode = null;
  if (entry !== undefined) {
    source = entry.inherits ? (
      <div className="min-w-0">
        {rankWords.inherited} <ReferenceLink reference={`dispatch://${entry.rank_source}`} />
      </div>
    ) : (
      <div>{rankWords.own}</div>
    );
  }
  let content: ReactNode = null;
  if (reason !== undefined) {
    content = (
      <div className="flex min-w-0 flex-wrap items-center gap-x-2" role="status">
        <span>
          {rankWords.notRead}: {reason}
        </span>
        <button
          className="shrink-0 underline"
          {...heldPress(read.isFetching, () => {
            retried.current = true;
            void read.refetch({ cancelRefetch: false });
          })}
          ref={retryRef}
          type="button"
        >
          {rankWords.retry}
        </button>
      </div>
    );
  } else if (answer !== undefined) {
    content = (
      <>
        {source}
        {entry === undefined || entry.rank_chain.length === 0 ? null : (
          <CappedGroup
            {...context.opened.stateFor(`rank-chain:${issueKey}`)}
            className="flex min-w-0 flex-wrap gap-x-2 gap-y-1"
            label={rankWords.chain}
            name="rank-chain"
          >
            {entry.rank_chain.map((link, at) => (
              <span className="min-w-0 max-w-full" key={`${link.issue}:${link.blocked_by}:${at}`}>
                {link.issue} {rankWords.blockedBy} {link.blocked_by}
              </span>
            ))}
          </CappedGroup>
        )}
        {lending.length === 0 ? null : (
          <CappedGroup
            {...context.opened.stateFor(`rank-lending:${issueKey}`)}
            className="flex min-w-0 flex-wrap gap-x-2 gap-y-1"
            label={rankWords.lending}
            name="rank-lending"
          >
            {lending.map((lent) => (
              <span
                className="min-w-0 max-w-full"
                key={`${lent.pull_request.repository}#${lent.pull_request.number}`}
              >
                {rankWords.lent} <ReferenceLink reference={`dispatch://${lent.lender}`} />
                {" · "}
                {rankWords.stack} {lent.stack.repository}#{lent.stack.number}
                {" · "}
                {rankWords.trunk} {lent.stack.trunk}
                {" · "}
                {rankWords.pass} <Timestamp at={lent.pass_at} />
              </span>
            ))}
          </CappedGroup>
        )}
      </>
    );
  }

  return (
    <div
      className={`min-h-4 min-w-0 space-y-1 text-xs [overflow-wrap:anywhere] ${textSecondaryOnCanvas}`}
      ref={root}
    >
      {content}
    </div>
  );
}
