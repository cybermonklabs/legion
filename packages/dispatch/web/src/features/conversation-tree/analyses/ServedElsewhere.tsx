import type { ReactNode } from "react";
import { renderPlainHeadline, usePlainHeadline } from "../../refs/plain-text";
import { WHOLE_TEXT } from "../../refs/task-comments";
import type { ServedStatement } from "../conversation-wire";

export function ServedElsewhere({
  address,
  said,
}: {
  readonly address: string;
  readonly said: ServedStatement | undefined;
}): ReactNode {
  const { reads, text } = usePlainHeadline(said?.text_tree, said?.text ?? address, {
    firstLine: true,
    taskComments: WHOLE_TEXT,
  });
  const line = said?.text.trim().split("\n", 1)[0]?.replace(/\s+/gu, " ").trim() ?? address;
  return (
    <span className="block" data-tree-serves-elsewhere={address}>
      {reads}
      {renderPlainHeadline(text?.text ?? line, text)}
    </span>
  );
}
