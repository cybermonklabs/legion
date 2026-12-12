import type { ComponentProps, ReactNode } from "react";

import { DraftOffer, KeptDraftOffers } from "./KeptDraftOffers";
import type { GoneReplyWords } from "./KeptReply";
import type { StatementAnchor } from "./send-request";
import type { AwayAddress, AwayDraft } from "./unsent-drafts";

type KeptDraftOfferProps = ComponentProps<typeof KeptDraftOffers>;

interface StatementOfferWords {
  readonly drawn: (statement: StatementAnchor) => boolean;
  readonly drop: string;
  readonly gone: string;
  readonly goneWaits: string;
  readonly take: string;
}

/** The key of a draft kept for another address than the composer shows. Two drafts kept on the
 *  same statement row still have different addresses if the statement's words changed. The key
 *  names each field of `AwayAddress`, so the compiler asks for a field the address gains. */
export function awayKey({ anchor, replyTo, statement }: AwayDraft): string {
  return JSON.stringify({
    anchor: [anchor?.artifact, anchor?.mark_id, anchor?.quote, anchor?.occurrence],
    replyTo: replyTo?.id,
    statement: [statement?.artifact, statement?.quote],
  } satisfies Record<keyof AwayAddress, unknown>);
}

/** A draft for a statement the host no longer draws needs an offer, not a line naming the way
 *  back to its statement. */
export function splitKeptAway(
  keptAway: readonly AwayDraft[],
  statementLook: Pick<StatementOfferWords, "drawn"> | undefined
) {
  const goneStatements: AwayDraft[] = [];
  const keptWithLine: AwayDraft[] = [];
  for (const away of keptAway) {
    if (away.statement !== undefined && statementLook?.drawn(away.statement) === false) {
      goneStatements.push(away);
    } else {
      keptWithLine.push(away);
    }
  }
  return { goneStatements, keptWithLine };
}

export function ComposerKeptOffers({
  answers,
  refusedKind,
  takeOffered,
  ...offers
}: Omit<KeptDraftOfferProps, "onTakeOffered" | "words"> & {
  readonly answers:
    | { readonly changedEdit: string; readonly goneReply: GoneReplyWords }
    | undefined;
  readonly refusedKind: boolean;
  readonly takeOffered: () => void;
}): ReactNode {
  return (
    <KeptDraftOffers
      {...offers}
      // A draft of a kind the issue refuses can only be discarded: putting it into the field
      // would end the margin composer without warning, once its offer is gone.
      onTakeOffered={refusedKind ? undefined : takeOffered}
      words={
        answers === undefined
          ? undefined
          : { changedLead: answers.changedEdit, goneReply: answers.goneReply }
      }
    />
  );
}

/** Where the composer writes on the issue with an empty draft, Use it here moves the draft from
 *  the missing statement into the field as a comment on the issue. */
export function ComposerGoneStatementOffers({
  goneStatements,
  goneTakes,
  onDrop,
  onTake,
  words,
}: {
  readonly goneStatements: readonly AwayDraft[];
  readonly goneTakes: KeptDraftOfferProps["goneTakes"];
  readonly onDrop: (away: AwayDraft) => void;
  readonly onTake: (away: AwayDraft) => void;
  readonly words: Omit<StatementOfferWords, "drawn"> | undefined;
}): ReactNode {
  if (words === undefined) return null;
  return goneStatements.map((away) => (
    <DraftOffer
      body={away.draft.body}
      drop={{ label: words.drop, press: () => onDrop(away) }}
      key={awayKey(away)}
      lead={{ kind: "text", text: goneTakes === "once empty" ? words.goneWaits : words.gone }}
      replacement={away.draft.replacement}
      take={goneTakes === "here" ? { label: words.take, press: () => onTake(away) } : undefined}
    />
  ));
}
