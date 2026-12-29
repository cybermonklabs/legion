import type { ReactNode } from "react";

import { decisionEntries } from "./tree-views";
import {
  Byline,
  Empty,
  Item,
  PAIR_SECOND,
  PAIR_WIDE_FIRST,
  SaidWords,
  useView,
  WaitLine,
  Words,
} from "./view-parts";
import { VIEW_WORDS } from "./view-words";

/** A requirement the decision led to, quiet beside the decision. */
function LedTo({ id }: { readonly id: string }): ReactNode {
  const { tree } = useView();
  const row = tree.rows.get(id);
  if (row === undefined) return null;
  return (
    <Item data-view-requirement={id} row={row}>
      <Words row={row} tone="text-page-muted" />
      <WaitLine row={row} />
    </Item>
  );
}

export function DecisionsView(): ReactNode {
  const { tree } = useView();
  const entries = decisionEntries(tree);
  if (entries.length === 0) return <Empty words={VIEW_WORDS.noDecisions} />;
  return entries.map((entry) => {
    const question = tree.rows.get(entry.question);
    const answer = tree.rows.get(entry.answer);
    if (question === undefined || answer === undefined) return null;
    return (
      <div className={PAIR_WIDE_FIRST} data-view-decision={question.id} key={question.id}>
        <Item row={question}>
          <Words row={question} tone="text-page-words" />
          <div className="mt-2" data-view-answer="">
            <SaidWords row={answer} />
          </div>
          <Byline row={answer} />
        </Item>
        {entry.requirements.length === 0 ? null : (
          <div className={PAIR_SECOND}>
            {entry.requirements.map((id) => (
              <LedTo id={id} key={id} />
            ))}
          </div>
        )}
      </div>
    );
  });
}
