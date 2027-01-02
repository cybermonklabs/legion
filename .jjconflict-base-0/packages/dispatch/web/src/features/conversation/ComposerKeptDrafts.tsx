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

export function awayKey({ anchor, replyTo, statement }: AwayDraft): string {
  return JSON.stringify({
    anchor: [anchor?.artifact, anchor?.mark_id, anchor?.quote, anchor?.occurrence],
    replyTo: replyTo?.id,
    statement: [statement?.artifact, statement?.quote],
  } satisfies Record<keyof AwayAddress, unknown>);
}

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
      onTakeOffered={refusedKind ? undefined : takeOffered}
      words={
        answers === undefined
          ? undefined
          : { changedLead: answers.changedEdit, goneReply: answers.goneReply }
      }
    />
  );
}

export function ComposerGoneStatementOffers({
  goneStatements,
  goneTakes,
  left,
  onDrop,
  onTake,
  words,
}: {
  readonly goneStatements: readonly AwayDraft[];
  readonly goneTakes: KeptDraftOfferProps["goneTakes"];
  readonly left: KeptDraftOfferProps["left"];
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
      left={left}
      replacement={away.draft.replacement}
      take={goneTakes === "here" ? { label: words.take, press: () => onTake(away) } : undefined}
    >
      {goneTakes === "once empty" ? words.goneWaits : words.gone}
    </DraftOffer>
  ));
}
