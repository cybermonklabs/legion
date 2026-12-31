import { Button } from "@legion/design/ui";
import type { MutationKey } from "@tanstack/react-query";
import type { ReactNode, RefCallback } from "react";

import type { Actor } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { focusGoesTo } from "../../components/press-focus";
import { quoteAccentBorder, quoteBodyText } from "../../theme/classes";
import { dangerText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { SendInterruptedError, SendStoppedError } from "../writes/keyed-write";
import type { AgentNames } from "./CachedAuthor";
import type { ComposerKind, ReplyTarget } from "./composer-model";
import { composerNameOf } from "./composer-names";
import {
  CHANGED_EDIT_LEAD,
  KEPT_EDIT_WORDS,
  KEPT_REPLY_NOTE,
  OFFER_LABELS,
} from "./composer-words";
import { useHeldSend, useHeldSends } from "./held-sends";
import { GoneReply, type GoneReplyWords } from "./KeptReply";
import type { SentDraft } from "./send-request";
import { useUnsentDrafts } from "./unsent-drafts";
import type { GoneReplyDraft, KeptDrafts, OfferedDraft } from "./useKeptDrafts";

export const KIND_WORDS: Record<ComposerKind, string> = {
  ask: "an ask",
  comment: "a comment",
  suggestion: "a suggestion",
};

interface OfferPress {
  readonly label: string;
  readonly press: () => void;
}

function handingOn({ label, press }: OfferPress) {
  return { label, press: heldPress(false, () => press()).onClick };
}

export function DraftOffer({
  body,
  drop: dropped,
  landing,
  lead,
  left,
  note,
  replacement = "",
  take: taken,
}: {
  readonly body: string;
  readonly drop: OfferPress;
  readonly landing?: string;
  readonly lead: ReactNode;
  readonly left?: RefCallback<HTMLElement>;
  readonly note?: string;
  readonly replacement?: string;
  readonly take?: OfferPress;
}): ReactNode {
  const free = landing !== undefined;
  const drop = free ? dropped : handingOn(dropped);
  const take = free || taken === undefined ? taken : handingOn(taken);
  return (
    <div className="space-y-2" ref={left} {...(free ? focusGoesTo(landing) : {})}>
      <div className={`space-y-1 text-sm ${textMutedOnSurfaceMuted}`} role="status">
        <p>{lead}</p>
        <blockquote
          className={`border-l-2 pl-2 whitespace-pre-wrap ${quoteAccentBorder} ${quoteBodyText}`}
        >
          {}
          {body}
        </blockquote>
        {replacement === "" ? null : (
          <>
            <p>Replace with:</p>
            <blockquote
              className={`border-l-2 pl-2 whitespace-pre-wrap ${quoteAccentBorder} ${quoteBodyText}`}
            >
              {replacement}
            </blockquote>
          </>
        )}
        {note === undefined ? null : <p className={dangerText}>{note}</p>}
      </div>
      <div className="flex flex-wrap gap-3">
        {take === undefined ? null : (
          <div className="flex items-center any-pointer-coarse:min-h-11">
            <Button onClick={take.press} variant="link" wrap>
              {take.label}
            </Button>
          </div>
        )}
        <div className="flex items-center any-pointer-coarse:min-h-11">
          <Button data-acts-at-once="" onClick={drop.press} variant="link-danger" wrap>
            {drop.label}
          </Button>
        </div>
      </div>
    </div>
  );
}

export function KeptReplyOffer({
  landing,
  lead,
  mutationKey,
}: {
  readonly landing?: string;
  readonly lead: ReactNode;
  readonly mutationKey: MutationKey;
}): ReactNode {
  const store = useHeldSends();
  const unsent = useUnsentDrafts();
  const name = composerNameOf(mutationKey);
  const held = useHeldSend(mutationKey);
  const typed = unsent.useUnsent(name);
  const refused = held?.status === "refused" ? held : undefined;
  const draft = refused?.draft.draft ?? typed;
  if (draft === undefined) return null;
  return (
    <div className="mt-2">
      <DraftOffer
        body={draft.body}
        drop={{
          label: OFFER_LABELS.dropDraft,
          press: () => {
            if (refused !== undefined) store.discard(mutationKey);
            else unsent.write(name, undefined);
          },
        }}
        landing={landing}
        lead={lead}
        note={
          refused?.refusal instanceof SendInterruptedError
            ? KEPT_REPLY_NOTE.interrupted
            : refused?.refusal instanceof SendStoppedError
              ? KEPT_REPLY_NOTE.unconfirmed
              : undefined
        }
        replacement={draft.replacement}
      />
    </div>
  );
}

export function KeptReplyToDeleted({
  actor,
  agentNames = "live",
  landing,
  mutationKey,
  parentKind,
}: {
  readonly actor: Actor;
  readonly agentNames?: AgentNames;
  readonly landing?: string;
  readonly mutationKey: MutationKey;
  readonly parentKind: ReplyTarget["parentKind"];
}): ReactNode {
  return (
    <KeptReplyOffer
      landing={landing}
      lead={<GoneReply actor={actor} agentNames={agentNames} deleted parentKind={parentKind} />}
      mutationKey={mutationKey}
    />
  );
}

export function KeptDraftOffers({
  changed,
  gone,
  goneTakes,
  keptEdit,
  kind,
  left,
  offered,
  onDiscardChanged,
  onDropGone,
  onDropOffered,
  onTakeChanged,
  onTakeGone,
  onTakeOffered,
  words,
}: {
  readonly changed: SentDraft | undefined;
  readonly gone: readonly GoneReplyDraft[];
  readonly goneTakes: KeptDrafts["awayTakes"];
  readonly keptEdit?: "notHeld" | "unchecked";
  readonly kind: ComposerKind;
  readonly left?: RefCallback<HTMLElement>;
  readonly offered: OfferedDraft | undefined;
  readonly onDiscardChanged: () => void;
  readonly onDropGone: (away: GoneReplyDraft) => void;
  readonly onDropOffered: () => void;
  readonly onTakeChanged: (() => void) | undefined;
  readonly onTakeGone: (away: GoneReplyDraft) => void;
  readonly onTakeOffered: (() => void) | undefined;
  readonly words?: { readonly changedLead: string; readonly goneReply: GoneReplyWords };
}): ReactNode {
  return (
    <>
      {}
      {changed === undefined ? null : (
        <DraftOffer
          body={changed.body}
          drop={{ label: OFFER_LABELS.dropEdit, press: onDiscardChanged }}
          lead={
            keptEdit === undefined
              ? (words?.changedLead ?? CHANGED_EDIT_LEAD)
              : KEPT_EDIT_WORDS[keptEdit]
          }
          left={left}
          take={
            onTakeChanged === undefined
              ? undefined
              : { label: OFFER_LABELS.takeEdit, press: onTakeChanged }
          }
        />
      )}
      {}
      {offered === undefined ? null : (
        <DraftOffer
          body={offered.draft.body}
          drop={{ label: "Discard my draft", press: onDropOffered }}
          lead={`You wrote this draft${offered.kind === undefined || offered.kind === kind ? "" : ` as ${KIND_WORDS[offered.kind]},`} for other words: “${offered.anchor.quote}”. It is kept here:`}
          left={left}
          note={offered.note}
          replacement={offered.draft.replacement}
          take={
            onTakeOffered === undefined
              ? undefined
              : { label: "Use my draft", press: onTakeOffered }
          }
        />
      )}
      {}
      {gone.map((away) => (
        <DraftOffer
          body={away.draft.body}
          drop={{ label: OFFER_LABELS.dropDraft, press: () => onDropGone(away) }}
          key={away.replyTo.id}
          lead={
            <GoneReply
              actor={away.replyTo.actor}
              deleted={away.listing === "deleted"}
              parentKind={away.replyTo.parentKind}
              waits={goneTakes === "once empty"}
              words={words?.goneReply}
            />
          }
          left={left}
          replacement={away.draft.replacement}
          take={
            goneTakes === "here"
              ? { label: OFFER_LABELS.takeHere, press: () => onTakeGone(away) }
              : undefined
          }
        />
      ))}
    </>
  );
}
