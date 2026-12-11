import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { pageFailedText, pageHeaderControl } from "../../../theme/classes";
import { authorText, pageChrome } from "../page-structure";
import {
  droppedWord,
  GRAPH_EDIT_WORDS,
  MOVE_ENTRIES,
  pendingWords,
  type StructuralRefusal,
} from "./graph-editing-model";
import type { GraphEditing } from "./useGraphEditing";

/** The refusal's one line, with an authorized container link where the read supplied it.
 *  Contains no live role so it can also be composed into the host's single row status. */
export function GraphRefusalText({ refusal }: { readonly refusal: StructuralRefusal }): ReactNode {
  return (
    <>
      <span {...pageChrome}>{refusal.sentence}</span>
      {refusal.container === undefined ? null : (
        <>
          {" "}
          <Link
            className="underline underline-offset-2"
            to={refusal.container.href}
            {...authorText}
          >
            {refusal.container.words}
          </Link>
        </>
      )}
      {refusal.detail === undefined || refusal.detail === refusal.sentence ? null : (
        <span {...authorText}>{` ${refusal.detail}`}</span>
      )}
    </>
  );
}

export interface GraphEditStatusProps {
  readonly editing: GraphEditing;
  readonly nodeId: string;
  /** False when the host's status slot already owns the row's single live region. */
  readonly live?: boolean;
}

/** The pending act or refusal beside a Graph row, never an optimistic change to its tree. */
export function GraphEditStatus({
  editing,
  live = true,
  nodeId,
}: GraphEditStatusProps): ReactNode {
  const pending = pendingWords(editing.state, nodeId);
  const notice = editing.state.notices.get(nodeId);
  if (pending === undefined && notice === undefined) return null;
  const refused = notice?.kind === "refused" ? notice : undefined;
  let words: ReactNode = null;
  if (pending !== undefined) {
    words = <span {...pageChrome}>{pending}</span>;
  } else if (notice?.kind === "said") {
    words = <span {...pageChrome}>{notice.sentence}</span>;
  } else if (refused !== undefined) {
    words = (
      <>
        {refused.dropped > 0 && refused.retry?.act === "move" ? (
          <span {...pageChrome}>
            {`${GRAPH_EDIT_WORDS.entries[MOVE_ENTRIES[refused.retry.write.direction]]}: `}
          </span>
        ) : null}
        <GraphRefusalText refusal={refused.refusal} />
        {refused.dropped === 0 ? null : (
          <span {...pageChrome}>{` ${droppedWord(refused.dropped)}`}</span>
        )}
      </>
    );
  }
  return (
    <div className="flex min-w-0 flex-wrap items-baseline gap-2 text-xs" data-graph-edit-status="">
      <span
        className={refused === undefined ? undefined : pageFailedText}
        role={live ? "status" : undefined}
      >
        {words}
      </span>
      {pending === undefined && refused?.refusal.notMade === true && refused.retry !== undefined ? (
        <button
          className={pageHeaderControl}
          onClick={() => editing.retry(nodeId)}
          onMouseDown={(event) => event.preventDefault()}
          type="button"
          {...pageChrome}
        >
          {GRAPH_EDIT_WORDS.retry}
        </button>
      ) : null}
    </div>
  );
}
