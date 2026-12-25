import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useState } from "react";

import { myRepliesKey } from "../../../api/queries";
import { composerNameOf } from "../../conversation/composer-names";
import { type HeldSend, useHeldSend } from "../../conversation/held-sends";
import { MentionComposer } from "../../conversation/MentionComposer";
import { useUnsentDrafts } from "../../conversation/unsent-drafts";
import { THREADS_WORDS } from "../page-words";

export type RootPostKind = "comment" | "ask";

export function rootPostKey(issueKey: string): readonly string[] {
  return ["threads-root-post", issueKey];
}

export function heldRootKind(held: readonly HeldSend[]): RootPostKind | undefined {
  const kind = held[0]?.mutationKey[2];
  return kind === "ask" || kind === "comment" ? kind : undefined;
}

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
  const unsent = useUnsentDrafts();
  const sendKey = [...rootPostKey(issueKey), actualKind];
  const held = useHeldSend(sendKey);
  const legacyName = composerNameOf(["conversation-composer", issueKey]);
  const [legacyDraftKind] = useState(() => {
    const legacy = unsent.readAway(legacyName, null);
    if (
      held !== undefined ||
      legacy?.owner.kind !== "issue" ||
      legacy.owner.issueKey !== issueKey ||
      (legacy.kind ?? "comment") !== actualKind ||
      unsent.readAway(composerNameOf(sendKey), null) !== undefined
    ) {
      return undefined;
    }
    return actualKind;
  });
  return (
    <section aria-labelledby={heading}>
      <h2 className="text-sm font-semibold" id={heading}>
        {actualKind === "ask" ? THREADS_WORDS.new_question : THREADS_WORDS.new_comment}
      </h2>
      <MentionComposer
        autoFocus
        box="threads-root-post"
        closed={closed}
        draftName={legacyDraftKind === actualKind ? legacyName : undefined}
        kind={actualKind}
        mutationKey={sendKey}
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
