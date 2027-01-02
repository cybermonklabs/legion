import type { ReactNode } from "react";
import { renderPlainHeadline, usePlainHeadline } from "../../refs/plain-text";
import { WHOLE_TEXT } from "../../refs/task-comments";

export function ServedElsewhere({ address }: { readonly address: string }): ReactNode {
  const { reads, text } = usePlainHeadline(undefined, address, {
    firstLine: true,
    taskComments: WHOLE_TEXT,
  });
  return (
    <span className="block" data-tree-serves-elsewhere={address}>
      {reads}
      {renderPlainHeadline(text?.text ?? address, text)}
    </span>
  );
}
