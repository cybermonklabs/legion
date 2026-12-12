import { quoteAccentBorder, quoteBodyText } from "@legion/design/theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  textMutedOnSurfaceMuted,
} from "@legion/design/theme/shell-classes";
import type { MutationKey } from "@tanstack/react-query";
import type { ComponentProps, ReactNode } from "react";
import type { Actor } from "../../api/types";
import { AgentName } from "../refs/AgentName";
import { SendInterruptedError, SendStoppedError } from "../writes/keyed-write";
import type { AgentNames } from "./CachedAuthor";
import type { ComposerKind, ReplyTarget } from "./composer-model";
import { composerNameOf } from "./composer-names";
import {
  CHANGED_EDIT_LEAD,
  DECIDED_REPLY_WORDS,
  KEPT_EDIT_WORDS,
  KEPT_REPLY_NOTE,
  OFFER_LABELS,
} from "./composer-words";
import { useHeldSend, useHeldSends } from "./held-sends";
import { GoneReply, type GoneReplyWords } from "./KeptReply";
import type { SentDraft } from "./send-request";
import { useUnsentDrafts } from "./unsent-drafts";
import type { GoneReplyDraft, KeptDrafts, OfferedDraft } from "./useKeptDrafts";

/** Each kind as a kept draft names the one it was written as, beside a compose of another
 *  (`KeptDraftOffers`) or in the margin's list of what its compose kept (`MarginKeptDrafts`). */
export const KIND_WORDS: Record<ComposerKind, string> = {
  ask: "an ask",
  comment: "a comment",
  suggestion: "a suggestion",
};

/** One of the reader's presses for a draft offered beside a field. */
interface OfferPress {
  readonly label: string;
  readonly press: () => void;
}

export type OfferLead =
  | { readonly kind: "text"; readonly text: string }
  | ({ readonly kind: "gone-reply" } & ComponentProps<typeof GoneReply>)
  | {
      readonly kind: "decided-suggestion";
      readonly actor: Actor;
      readonly decision: "accepted" | "rejected";
    };

export type KeptReplyOfferLead = Exclude<OfferLead, { kind: "text" }>;

function DraftOfferLead({ lead }: { readonly lead: OfferLead }): ReactNode {
  switch (lead.kind) {
    case "text":
      return lead.text;
    case "gone-reply":
      return <GoneReply {...lead} />;
    case "decided-suggestion":
      return (
        <>
          {DECIDED_REPLY_WORDS.before}
          <AgentName actor={lead.actor} inline />
          {DECIDED_REPLY_WORDS.answered}
          {DECIDED_REPLY_WORDS.decided[lead.decision]}
          {DECIDED_REPLY_WORDS.kept}
        </>
      );
  }
}

/**
 * A draft the reader wrote that waits outside the field: the line that says why, the draft's text,
 * a suggestion's replacement where it has one, and a warning where its send may have been
 * delivered (`note`), then the reader's presses for it - one that takes it into the field, which
 * a host that could not send it leaves out (`take`), and one that drops it. The margin draws the
 * drafts its compose kept for words of a document the same way (`MarginKeptDrafts`).
 */
export function DraftOffer({
  body,
  drop,
  lead,
  note,
  replacement = "",
  take,
}: {
  readonly body: string;
  readonly drop: OfferPress;
  readonly lead: OfferLead;
  readonly note?: string;
  readonly replacement?: string;
  readonly take?: OfferPress;
}): ReactNode {
  return (
    <div className="space-y-2">
      <div className={`space-y-1 text-sm ${textMutedOnSurfaceMuted}`} role="status">
        <p>
          <DraftOfferLead lead={lead} />
        </p>
        <blockquote
          className={`border-l-2 pl-2 whitespace-pre-wrap ${quoteAccentBorder} ${quoteBodyText}`}
        >
          {/* The reader's own text as the field holds it: the reading list's `kept-draft`. */}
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
          <button
            className={`text-sm font-medium ${linkText} ${linkHoverText}`}
            onClick={take.press}
            type="button"
          >
            {take.label}
          </button>
        )}
        <button
          className={`text-sm font-medium underline ${dangerText}`}
          onClick={drop.press}
          type="button"
        >
          {drop.label}
        </button>
      </div>
    </div>
  );
}

/**
 * The reply the reader kept for a thread that takes no reply, where the host draws no reply
 * composer: its own words are drawn after the host's words for why (`lead`), from where the
 * thread's reply composer kept them under `mutationKey` - typed and never sent
 * (`unsent-drafts.ts`, an inline reply's or a standing box's), or a send Dispatch refused or the
 * reader stopped (`held-sends.ts`) - with Discard my draft, which drops them where they are kept.
 * A send that ended without Dispatch's verdict says what became of it (`KEPT_REPLY_NOTE`): one a
 * reload interrupted before any request of it went out was not sent, and any other may have been
 * posted. Nothing is sent. It stands under a root its author deleted (`KeptReplyToDeleted`), and
 * under a suggestion accepted or rejected, where no send of the reply is held (`ThreadCard`'s
 * `KeptReplyToDecided`).
 */
export function KeptReplyOffer({
  lead,
  mutationKey,
}: {
  readonly lead: KeptReplyOfferLead;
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

/**
 * The reply the reader kept for a thread whose root its author deleted (`KeptReplyOffer`): the
 * post keeps its place, but Dispatch takes no reply to it (`409 POST_DELETED`), so no Reply or
 * Send goes on with the reply. Its words say the post was deleted and give no word of it. The
 * margin's thread card draws it under a deleted root (`ThreadCard`), and so does the Inbox's
 * thread (`ThreadBody`).
 */
export function KeptReplyToDeleted({
  actor,
  agentNames = "live",
  mutationKey,
  parentKind,
}: {
  /** The deleted post's author. */
  readonly actor: Actor;
  /** How the deleted post's author is named (`GoneReply`): `cache` for a host that sends no
   *  agents read when it draws. */
  readonly agentNames?: AgentNames;
  readonly mutationKey: MutationKey;
  readonly parentKind: ReplyTarget["parentKind"];
}): ReactNode {
  return (
    <KeptReplyOffer
      lead={{ kind: "gone-reply", actor, agentNames, deleted: true, parentKind }}
      mutationKey={mutationKey}
    />
  );
}

/**
 * What a composer offers beside its field that the field does not hold (`useKeptDrafts`): an
 * edit written over a body the comment no longer holds (`changed`), a draft a margin compose
 * kept for other words of its document (`offered`), and each reply it keeps whose comment or
 * message its host no longer lists, or lists deleted (`gone`). Each waits with the words that say
 * why - a host's own sentences for the edit and the replies where it has them (`words`, the issue
 * page's box) - and with the reader's presses for it: one takes it into the field, where the
 * composer can send it, and the other drops it. Nothing is saved or sent meanwhile.
 */
export function KeptDraftOffers({
  changed,
  gone,
  goneTakes,
  keptEdit,
  kind,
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
  /** Where Use it here can put a draft of `gone` (`KeptDrafts.awayTakes`). */
  readonly goneTakes: KeptDrafts["awayTakes"];
  /** Where the edit waiting beside the comment (`changed`) is one an older build kept: one the
   *  comment does not hold (`notHeld`), or one whose read failed or was stopped (`unchecked`).
   *  Its words say so (`KEPT_EDIT_WORDS`), never that the comment changed. */
  readonly keptEdit?: "notHeld" | "unchecked";
  /** The kind the composer writes now, which an offered draft names its own beside. */
  readonly kind: ComposerKind;
  readonly offered: OfferedDraft | undefined;
  /** Discard my edit: the composer's Discard, which drops the draft the reader wrote there. */
  readonly onDiscardChanged: () => void;
  /** Discard my draft for a draft of `gone`. */
  readonly onDropGone: (away: GoneReplyDraft) => void;
  readonly onDropOffered: () => void;
  /** Use my edit, which a composer leaves out while it has not yet read the comment as it reads
   *  now (a refused save's read still out, or failed, or an older build's edit not yet checked),
   *  so the edit waits with Discard alone. */
  readonly onTakeChanged: (() => void) | undefined;
  /** Use it here for a draft of `gone`, drawn while `goneTakes` says `"here"`. */
  readonly onTakeGone: (away: GoneReplyDraft) => void;
  /** Use my draft, which a compose that could not send the draft - a kind its closed issue
   *  refuses - leaves out, so the offer waits until the reader drops it. */
  readonly onTakeOffered: (() => void) | undefined;
  /** The host's own sentence before an edit that waits beside a newer comment (`changedLead`),
   *  and for a reply whose post is gone (`goneReply`); with none, the composer's own. */
  readonly words?: { readonly changedLead: string; readonly goneReply: GoneReplyWords };
}): ReactNode {
  return (
    <>
      {/* An edit written over a body the comment no longer holds: the field shows the comment as
          it reads now, and the edit waits beside it with the words that say why, until the reader
          takes it back into the field or drops it. Nothing is saved meanwhile. An edit an older
          build kept waits the same way, in words of its own. */}
      {changed === undefined ? null : (
        <DraftOffer
          body={changed.body}
          drop={{ label: OFFER_LABELS.dropEdit, press: onDiscardChanged }}
          lead={{
            kind: "text",
            text:
              keptEdit === undefined
                ? (words?.changedLead ?? CHANGED_EDIT_LEAD)
                : KEPT_EDIT_WORDS[keptEdit],
          }}
          take={
            onTakeChanged === undefined
              ? undefined
              : { label: OFFER_LABELS.takeEdit, press: onTakeChanged }
          }
        />
      )}
      {/* A draft the margin's compose kept for other words of the document: a newer compose there
          carried nothing, so it waits beside this one, naming the words it was written for, and
          the kind it was written as where this compose is another, since what it brings back -
          an ask's options, a suggestion's replacement - shows only under that kind. Only the
          reader's own press puts it in this field, and nothing is sent meanwhile. A draft whose
          send the reader stopped may have been delivered there, and taken here it goes as a new
          message, so the offer says so before that press, as the stopped send's note did. */}
      {offered === undefined ? null : (
        <DraftOffer
          body={offered.draft.body}
          drop={{ label: "Discard my draft", press: onDropOffered }}
          // The words the draft was written for, as the document has them: `anchor-quote`.
          lead={{
            kind: "text",
            text: `You wrote this draft${offered.kind === undefined || offered.kind === kind ? "" : ` as ${KIND_WORDS[offered.kind]},`} for other words: “${offered.anchor.quote}”. It is kept here:`,
          }}
          note={offered.note}
          replacement={offered.draft.replacement}
          take={
            onTakeOffered === undefined
              ? undefined
              : { label: "Use my draft", press: onTakeOffered }
          }
        />
      )}
      {/* A reply kept for a comment or message the host no longer lists, or lists deleted, which
          takes no reply: the Reply its kept line would name goes nowhere, so the reply itself
          waits here, with the words that say whose comment or message it answered and what
          became of it - never a word of that post - and Discard my draft. At the owner's own
          address, Use it here puts it in the field as a message that answers none, once nothing
          of the field's own is there to be written over, and the words say when it waits for
          that. */}
      {gone.map((away) => (
        <DraftOffer
          body={away.draft.body}
          drop={{ label: OFFER_LABELS.dropDraft, press: () => onDropGone(away) }}
          key={away.replyTo.id}
          lead={{
            kind: "gone-reply",
            actor: away.replyTo.actor,
            deleted: away.listing === "deleted",
            parentKind: away.replyTo.parentKind,
            waits: goneTakes === "once empty",
            words: words?.goneReply,
          }}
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
