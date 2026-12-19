import { Fragment, type ReactNode } from "react";

import { AgentNameReads } from "../refs/agent-name-reads";
import { NodeScopeReads } from "./NodeScopeReads";
import type { DrawnRow } from "./tree-fold";
import { rowKeyOf } from "./tree-keys";

/** The frontier's rows, not the whole tree; the opening's body is prepared before its frame. */
export function OutlineRowsReads({
  initialBody,
  rows,
}: {
  readonly initialBody: string | undefined;
  readonly rows: readonly DrawnRow[];
}): ReactNode {
  return (
    <>
      <AgentNameReads
        actors={rows.flatMap((row) =>
          row.kind === "node" ? [row.node.author, row.node.answer?.by] : []
        )}
      />
      {rows.map((row) =>
        row.kind === "deeper" ? null : (
          <Fragment key={rowKeyOf(row)}>
            <NodeScopeReads
              body={rowKeyOf(row) === initialBody}
              node={row.node}
              oneLine={row.expanded === false && rowKeyOf(row) !== initialBody}
            />
          </Fragment>
        )
      )}
    </>
  );
}
