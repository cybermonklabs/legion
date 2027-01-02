import type { Actor } from "@legion/contracts";
import { Button, PaletteScope } from "@legion/design/ui";
import type { MutationKey } from "@tanstack/react-query";
import type { ReactNode, RefCallback } from "react";

import { heldPress } from "../../components/held-press";
import { quoteAccentBorder, quoteBodyText } from "../../theme/classes";
import { dangerText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { endedWithoutVerdict, SendInterruptedError } from "../writes/keyed-write";
import type { AgentNames } from "./CachedAuthor";
import type { TONES } from "./composer-look";
import type { ComposerKind, ReplyTarget } from "./composer-model";
import { composerNameOf } from "./composer-names";
import {
  CHANGED_EDIT_LEAD,
  KEPT_EDIT_WORDS,
  KEPT_REPLY_NOTE,
  OFFER_LABELS,
} from "./composer-words";
import { useHeldSend, useHeldSends } from "./held-sends";
import { GoneReply } from "./KeptReply";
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

export function DraftOffer({
  body,
  children,
  drop,
  left,
  note,
  replacement = "",
  take,
}: {
  readonly body: string;
  readonly children: ReactNode;
  readonly drop: OfferPress;
  readonly left?: RefCallback<HTMLElement>;
  readonly note?: string;
  readonly replacement?: string;
  readonly take?: OfferPress;
}): ReactNode {
  return (
    <div className="space-y-2" ref={left}>
      <div className={`space-y-1 text-sm ${textMutedOnSurfaceMuted}`} role="status">
        <p>{children}</p>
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
            <Button onClick={heldPress(false, () => take.press()).onClick} variant="link" wrap>
              {take.label}
            </Button>
          </div>
        )}
        <div className="flex items-center any-pointer-coarse:min-h-11">
          <Button onClick={heldPress(false, () => drop.press()).onClick} variant="link-danger" wrap>
            {drop.label}
          </Button>
        </div>
      </div>
    </div>
  );
}

export function KeptReplyOffer({
  children,
  mutationKey,
}: {
  readonly children: ReactNode;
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
        note={
          refused?.refusal instanceof SendInterruptedError
            ? KEPT_REPLY_NOTE.interrupted
            : endedWithoutVerdict(refused?.refusal)
              ? KEPT_REPLY_NOTE.unconfirmed
              : undefined
        }
        replacement={draft.replacement}
      >
        {children}
      </DraftOffer>
    </div>
  );
}

export function KeptReplyToDeleted({
  actor,
  agentNames = "live",
  mutationKey,
  parentKind,
}: {
  readonly actor: Actor;
  readonly agentNames?: AgentNames;
  readonly mutationKey: MutationKey;
  readonly parentKind: ReplyTarget["parentKind"];
}): ReactNode {
  return (
    <KeptReplyOffer mutationKey={mutationKey}>
      <GoneReply actor={actor} agentNames={agentNames} deleted parentKind={parentKind} />
    </KeptReplyOffer>
  );
}

export function KeptDraftOffers({
  changed,
  gone,
  goneTakes,
  keptEdit,
  kind,
  left,
  newerRead,
  offered,
  onDiscardChanged,
  onDropGone,
  onDropOffered,
  onTakeChanged,
  onTakeGone,
  onTakeOffered,
  palette,
  refusedKind,
}: {
  readonly changed: SentDraft | undefined;
  readonly gone: readonly GoneReplyDraft[];
  readonly goneTakes: KeptDrafts["awayTakes"];
  readonly keptEdit?: "notHeld" | "unchecked";
  readonly kind: ComposerKind;
  readonly left?: RefCallback<HTMLElement>;
  readonly newerRead: boolean;
  readonly offered: OfferedDraft | undefined;
  readonly onDiscardChanged: () => void;
  readonly onDropGone: (away: GoneReplyDraft) => void;
  readonly onDropOffered: () => void;
  readonly onTakeChanged: () => void;
  readonly onTakeGone: (away: GoneReplyDraft) => void;
  readonly onTakeOffered: () => void;
  readonly palette: keyof typeof TONES;
  readonly refusedKind: boolean;
}): ReactNode {
  return (
    <PaletteScope name={palette === "page" ? "page" : null}>
      {}
      {changed === undefined ? null : (
        <DraftOffer
          body={changed.body}
          drop={{ label: OFFER_LABELS.dropEdit, press: onDiscardChanged }}
          left={left}
          take={
            newerRead && keptEdit !== "unchecked"
              ? { label: OFFER_LABELS.takeEdit, press: onTakeChanged }
              : undefined
          }
        >
          {keptEdit === undefined ? CHANGED_EDIT_LEAD : KEPT_EDIT_WORDS[keptEdit]}
        </DraftOffer>
      )}
      {}
      {offered === undefined ? null : (
        <DraftOffer
          body={offered.draft.body}
          drop={{ label: "Discard my draft", press: onDropOffered }}
          left={left}
          note={offered.note}
          replacement={offered.draft.replacement}
          take={refusedKind ? undefined : { label: "Use my draft", press: onTakeOffered }}
        >
          {`You wrote this draft${offered.kind === undefined || offered.kind === kind ? "" : ` as ${KIND_WORDS[offered.kind]},`} ${offered.anchor === undefined ? "on a saved version" : `for other words: “${offered.anchor.quote}”`}. It is kept here:`}
        </DraftOffer>
      )}
      {}
      {gone.map((away) => (
        <DraftOffer
          body={away.draft.body}
          drop={{ label: OFFER_LABELS.dropDraft, press: () => onDropGone(away) }}
          key={away.replyTo.id}
          left={left}
          replacement={away.draft.replacement}
          take={
            goneTakes === "here"
              ? { label: OFFER_LABELS.takeHere, press: () => onTakeGone(away) }
              : undefined
          }
        >
          <GoneReply
            actor={away.replyTo.actor}
            deleted={away.listing === "deleted"}
            parentKind={away.replyTo.parentKind}
            waits={goneTakes === "once empty"}
          />
        </DraftOffer>
      ))}
    </PaletteScope>
  );
}
