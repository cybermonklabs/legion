import { Fragment, type ReactNode } from "react";

import { AgentNameReads } from "../refs/agent-name-reads";
import { MarkdownBodyNames } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import type { ThreadTurn } from "./thread-turns";

/** Only the turns selected by threadLayout contribute their bylines and rendered text. */
export function ThreadTurnsReads({ turns }: { readonly turns: readonly ThreadTurn[] }): ReactNode {
  return (
    <>
      {turns.map((turn) => (
        <Fragment key={turn.id}>
          <AgentNameReads actors={[turn.author, turn.deleted?.by ?? undefined]} />
          {turn.deleted === null ? (
            <MarkdownBodyNames
              markdown={turn.body}
              source={textSourceOf(turn.kind, turn.id, turn.issue)}
              taskComments={WHOLE_TEXT}
              tree={turn.tree}
              wholeText
            />
          ) : null}
        </Fragment>
      ))}
    </>
  );
}
