import { Fragment, type ReactNode } from "react";

import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import type { TreeRow } from "./assemble";

export function ChosenLabels({ row }: { readonly row: TreeRow }): ReactNode {
  return row.chosen.map((label, index) => (
    <Fragment key={label}>
      {index === 0 ? null : ", "}
      <MarkdownBody
        markdown={label}
        taskComments={WHOLE_TEXT}
        tree={row.chosenTrees?.[index]}
        variant="inline"
        wholeText
      />
    </Fragment>
  ));
}
