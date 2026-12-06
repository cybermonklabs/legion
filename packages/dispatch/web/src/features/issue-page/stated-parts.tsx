import { Fragment, type ReactNode } from "react";

import { MORE_PARTS } from "./one-line";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

/** What parts two counts of one run, "2 failed · 7 no result", as `statedLine` measures it. */
export const COUNT_SEPARATOR = ` ${CONTROL_LABELS.target_separator} `;

/** One count of a run: its key, what it draws, and the colour that repeats what it says. */
export interface RunPart {
  readonly key: string;
  readonly node: ReactNode;
  readonly tone?: string;
}

/**
 * The counts of a line that says a state, as one run of text (a Verification group's heading, in
 * place and under the view row): the first `drawn` of `parts` drawn, a dot between two, and the
 * rest in the line's text alone (`sr-only`), for a reader of the page's text, after an ellipsis
 * that says more stand there (the architect's rulings 2 and 3, `one-line.ts`'s `statedLine`).
 * One run in one box: as items of a flex box the counts were, the spaces between a count, its word
 * and the dot were no text the box drew, and the heading read "1cannot tell·17in child issues".
 */
export function CountsRun({
  drawn,
  parts,
}: {
  readonly drawn: number;
  readonly parts: readonly RunPart[];
}): ReactNode {
  return (
    <span>
      {parts.map((part, at) => (
        <Fragment key={part.key}>
          {at === drawn ? (
            <span aria-hidden="true" data-more-parts="" {...pageChrome}>
              {` ${MORE_PARTS}`}
            </span>
          ) : null}
          <span className={at < drawn ? part.tone : "sr-only"} data-count-part={part.key}>
            {at === 0 ? null : <span {...pageChrome}>{COUNT_SEPARATOR}</span>}
            {part.node}
          </span>
        </Fragment>
      ))}
    </span>
  );
}
