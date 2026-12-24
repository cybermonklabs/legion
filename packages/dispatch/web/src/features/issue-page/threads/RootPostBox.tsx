import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId } from "react";

import { myRepliesKey } from "../../../api/queries";
import { MentionComposer } from "../../conversation/MentionComposer";
import { THREADS_WORDS } from "../page-words";

export type RootPostKind = "comment" | "ask";

export function RootPostBox({
  closed,
  issueKey,
  kind,
  onClose,
}: {
  readonly closed: boolean;
  readonly issueKey: string;
  readonly kind: RootPostKind;
  readonly onClose: () => void;
}): ReactNode {
  const client = useQueryClient();
  const heading = useId();
  const actualKind = closed ? "comment" : kind;
  return (
    <section aria-labelledby={heading}>
      <h2 className="text-sm font-semibold" id={heading}>
        {actualKind === "ask" ? THREADS_WORDS.new_question : THREADS_WORDS.new_comment}
      </h2>
      <MentionComposer
        autoFocus
        box="threads-root-post"
        closed={closed}
        inline
        kind={actualKind}
        mutationKey={["threads-root-post", issueKey, actualKind]}
        onClose={onClose}
        onSent={() => {
          void client.invalidateQueries({
            queryKey: [actualKind === "ask" ? "asks" : "comments", issueKey],
          });
          void client.invalidateQueries({ queryKey: myRepliesKey });
          onClose();
        }}
        owner={{ issueKey, kind: "issue" }}
        palette="page"
      />
    </section>
  );
}
