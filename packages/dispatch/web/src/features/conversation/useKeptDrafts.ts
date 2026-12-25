import {
  type Ref,
  type RefObject,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import type { ArtifactOwner } from "../../api/client";
import type { AskUrgency } from "../../api/types";
import {
  type AskOptionDraft,
  type Draft,
  replyPrefill,
  type SeededMention,
  seededDraft,
  submittedAskOptions,
  withoutOpeningSeeds,
} from "./composer-draft";
import {
  type ComposerAnchor,
  type DraftIntake,
  hasUnsavedInput,
  type ReplyListing,
  type ReplyTarget,
} from "./composer-model";
import { WRITTEN_ELSEWHERE_WORDS } from "./composer-words";
import { type HeldSend, heldText } from "./held-sends";
import {
  type Address,
  addressWords,
  EDIT_TRIMS_BODY,
  heldSeeds,
  movedSendNote,
  offeredBesideComment,
  readsAsSent,
  type SentDraft,
  type SentRequest,
  sameAddress,
  sameAnchor,
} from "./send-request";
import {
  type AwayAddress,
  type AwayDraft,
  awayAddressOf,
  awayDraftOf,
  sameReply,
  sameTarget,
  type UnsentDrafts,
} from "./unsent-drafts";
import type { ComposerSend } from "./useComposerSend";
import type { DraftHomes } from "./useDraftHomes";

interface ShownAddress extends Address {
  readonly edit: { readonly body: string; readonly id: string } | undefined;
}

interface KeptUnder {
  readonly composerName: string | undefined;
  readonly inline: boolean;
  readonly standing: boolean;
}

function keptNames({ composerName, inline, standing }: KeptUnder) {
  return {
    awayName: standing || inline ? undefined : composerName,
    unsentName: standing || inline ? composerName : undefined,
  };
}

function writtenElsewhere(
  held: SentRequest,
  standing: boolean,
  listingOf: (reply: ReplyTarget) => ReplyListing
): string {
  if (held.replyTo !== null) {
    const listing = listingOf(held.replyTo);
    if (listing !== "standing") {
      return (
        WRITTEN_ELSEWHERE_WORDS.gone.before[held.replyTo.parentKind] +
        WRITTEN_ELSEWHERE_WORDS.gone.became[listing] +
        WRITTEN_ELSEWHERE_WORDS.gone.after
      );
    }
    return standing
      ? "This message was written as a reply to an earlier message, and this box now replies " +
          "to a newer one. Discard it to write a reply here."
      : WRITTEN_ELSEWHERE_WORDS.reply;
  }
  return `${WRITTEN_ELSEWHERE_WORDS.address.before}${addressWords(held, "for")}${WRITTEN_ELSEWHERE_WORDS.address.after}`;
}

function changedUnder(
  sent: Pick<SentRequest, "draft" | "trimsBody">,
  base: string | undefined,
  body: string
): boolean {
  return base !== body && !readsAsSent(body, sent);
}

export interface MountDraft {
  readonly ask: SentRequest["ask"] | undefined;
  readonly away: boolean;
  readonly body: string;
  readonly changed: SentDraft | undefined;
  readonly replacement: string;
  readonly taken: boolean;
}

export function mountDraft({
  anchor,
  edit,
  fallbackBody = "",
  held,
  kind,
  owner,
  replyTo,
  seedMentions,
  statement,
  unsent,
  ...names
}: ShownAddress &
  KeptUnder & {
    readonly fallbackBody?: string | undefined;
    readonly held: HeldSend | undefined;
    readonly seedMentions: readonly { readonly target: string; readonly title: string }[];
    readonly unsent: UnsentDrafts;
  }): MountDraft {
  const { awayName, unsentName } = keptNames(names);
  const unsentHere = unsentName === undefined ? undefined : unsent.read(unsentName);
  const kept:
    | { readonly ask?: SentRequest["ask"]; readonly base?: string; readonly draft: SentDraft }
    | undefined =
    unsentHere === undefined
      ? awayName === undefined
        ? undefined
        : unsent.readAway(awayName, replyTo, anchor, statement)
      : { draft: unsentHere };
  const heldElsewhere =
    held?.status === "refused" &&
    !sameAddress(held.request, { anchor, edit, kind, owner, replyTo, statement });
  const fresh = {
    ask: undefined,
    away: false,
    body: edit?.body ?? seededDraft(seedMentions, fallbackBody, owner),
    changed: undefined,
    replacement: "",
    taken: edit === undefined && fallbackBody !== "",
  };
  if (held !== undefined && !(heldElsewhere && kept !== undefined)) {
    if (
      held.status === "refused" &&
      edit !== undefined &&
      (offeredBesideComment(held.request, held.refusal)
        ? !readsAsSent(edit.body, heldText(held))
        : changedUnder(heldText(held), held.request.edit?.base, edit.body))
    ) {
      return { ...fresh, changed: held.draft.draft };
    }
    return {
      ask: held.draft.ask,
      away: false,
      body: held.draft.draft.body,
      changed: undefined,
      replacement: held.draft.draft.replacement,
      taken: true,
    };
  }
  if (kept !== undefined) {
    if (
      edit !== undefined &&
      changedUnder({ draft: kept.draft, trimsBody: EDIT_TRIMS_BODY }, kept.base, edit.body)
    ) {
      return { ...fresh, changed: kept.draft };
    }
    return {
      ask: kept.ask,
      away: unsentHere === undefined,
      body: kept.draft.body,
      changed: undefined,
      replacement: kept.draft.replacement,
      taken: true,
    };
  }
  return fresh;
}

type KeptForWords = AwayDraft & { readonly anchor: ComposerAnchor };

export interface OfferedDraft extends AwayDraft {
  readonly anchor: ComposerAnchor;
  readonly drop: () => void;
  readonly note: string | undefined;
  readonly take: (at: Pick<SentRequest, "anchor" | "kind">) => void;
}

export function stoppedOfferOf(
  held: HeldSend | undefined
): Omit<OfferedDraft, "drop" | "take"> | undefined {
  if (held?.status !== "refused" || held.request.anchor === undefined) return undefined;
  return { ...awayDraftOf(held), anchor: held.request.anchor, note: movedSendNote(held.request) };
}

export function keptForOtherWords(
  kept: readonly AwayDraft[],
  anchor: ComposerAnchor | undefined,
  replyTo: ReplyTarget | null
): KeptForWords | undefined {
  if (anchor === undefined) return undefined;
  return kept
    .filter(
      (away): away is KeptForWords =>
        sameReply(away.replyTo, replyTo) &&
        away.anchor !== undefined &&
        !sameAnchor(away.anchor, anchor)
    )
    .at(-1);
}

export type GoneReplyDraft = AwayDraft & {
  readonly listing: Exclude<ReplyListing, "standing">;
  readonly replyTo: ReplyTarget;
};

export interface KeptDrafts {
  readonly awayTakes: "here" | "nowhere" | "once empty";
  readonly changed: SentDraft | undefined;
  readonly dropAway: (away: AwayDraft) => void;
  readonly dropChanged: () => void;
  readonly dropOffered: () => void;
  readonly elsewhere: string | undefined;
  readonly forgetUnsent: () => void;
  readonly goneAway: readonly GoneReplyDraft[];
  readonly keepDraft: () => void;
  readonly keepNothing: () => void;
  readonly keptAway: readonly AwayDraft[];
  readonly offered: OfferedDraft | undefined;
  readonly offerRefused: (held: Pick<SentRequest, "draft" | "trimsBody">) => void;
  readonly takeAway: (away: AwayDraft) => void;
  readonly takeChanged: () => void;
  readonly takeOffered: () => void;
}

const KEEP_DRAFT_MS = 300;

export function useKeptDrafts({
  anchor,
  composerName,
  discard,
  edit,
  field,
  homes,
  initial,
  inline,
  intake,
  kind,
  listingOf,
  mountedHeld,
  moves,
  outgoing,
  owner,
  replaceAsk,
  replaceDraft,
  replyTo,
  seedMentions,
  seeds,
  standing,
  statement,
  stoppedAside,
  unsent,
}: ShownAddress &
  KeptUnder & {
    readonly field: {
      readonly askOptions: readonly AskOptionDraft[];
      readonly body: string;
      readonly multiple: boolean;
      readonly replacement: string;
      readonly urgency: AskUrgency;
    };
    readonly discard: RefObject<() => void>;
    readonly homes: DraftHomes;
    readonly initial: MountDraft;
    readonly intake: Ref<DraftIntake> | undefined;
    readonly listingOf: (reply: ReplyTarget) => ReplyListing;
    readonly mountedHeld: RefObject<boolean>;
    readonly moves: number;
    readonly outgoing: ComposerSend;
    readonly replaceAsk: (ask: SentRequest["ask"]) => void;
    readonly replaceDraft: (draft: Draft) => void;
    readonly seedMentions: readonly { readonly target: string; readonly title: string }[];
    readonly seeds?: RefObject<readonly SeededMention[]>;
    readonly stoppedAside: OfferedDraft | undefined;
    readonly unsent: UnsentDrafts;
  }): KeptDrafts {
  const { askOptions, body, multiple, replacement, urgency } = field;
  const { awayName, unsentName } = keptNames({ composerName, inline, standing });
  const here: AwayAddress = { anchor, replyTo, statement };
  const keptByAddress = unsent.useAway(awayName ?? "");
  const goneAway: GoneReplyDraft[] = [];
  const keptAway: AwayDraft[] = [];
  for (const away of keptByAddress) {
    if (sameTarget(away, here)) continue;
    if (away.replyTo === null) {
      keptAway.push(away);
      continue;
    }
    const listing = listingOf(away.replyTo);
    if (listing === "standing") keptAway.push(away);
    else goneAway.push({ ...away, listing, replyTo: away.replyTo });
  }
  const keptOffer =
    stoppedAside === undefined ? keptForOtherWords(keptByAddress, anchor, replyTo) : undefined;
  const offered = useMemo((): OfferedDraft | undefined => {
    if (anchor === undefined) return undefined;
    if (stoppedAside !== undefined) return stoppedAside;
    if (keptOffer === undefined || awayName === undefined) return undefined;
    const forget = () => unsent.forgetAway(awayName, keptOffer);
    return { ...keptOffer, drop: forget, note: undefined, take: forget };
  }, [anchor, awayName, keptOffer, stoppedAside, unsent]);
  const [changed, setChanged] = useState<SentDraft | undefined>(initial.changed);
  const keepsNothing = useRef(false);
  const seedsField = () =>
    seeds === undefined || seeds.current.length === 0 ? {} : { seeds: seeds.current };
  const keepDraft = useRef(() => {});
  keepDraft.current = () => {
    if (elsewhere !== undefined || changed !== undefined) return;
    outgoing.keep({
      ask: { multiple, options: submittedAskOptions(askOptions), urgency },
      draft: { body, replacement },
      ...seedsField(),
    });
  };
  useEffect(() => () => keepDraft.current(), []);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the draft's own fields are the trigger; the write reads them as they stand
  useEffect(() => {
    const write = window.setTimeout(() => keepDraft.current(), KEEP_DRAFT_MS);
    return () => window.clearTimeout(write);
  }, [askOptions, body, multiple, replacement, urgency]);
  useEffect(() => {
    const keepNow = () => keepDraft.current();
    window.addEventListener("pagehide", keepNow);
    return () => window.removeEventListener("pagehide", keepNow);
  }, []);
  const holdsSend = outgoing.held !== undefined;
  const heldRefusal = outgoing.held?.status === "refused" ? outgoing.held : undefined;
  const refusedElsewhere =
    heldRefusal !== undefined &&
    !sameAddress(heldRefusal.request, { anchor, edit, kind, owner, replyTo, statement });
  const freshBody =
    edit?.body ??
    (replyTo === null ? seededDraft(seedMentions, "", owner) : replyPrefill(replyTo).body);
  const wroteOver = (fresh: string): boolean =>
    hasUnsavedInput(body === fresh ? "" : body, replacement, askOptions) &&
    (heldRefusal === undefined ||
      body !== heldRefusal.draft.draft.body ||
      replacement !== heldRefusal.draft.draft.replacement);
  const awayTakes =
    replyTo !== null || statement !== undefined || edit !== undefined
      ? "nowhere"
      : holdsSend || wroteOver(freshBody)
        ? "once empty"
        : "here";
  const takeDraft = useRef<DraftIntake["take"]>(() => false);
  takeDraft.current = (draft, to) => {
    if (
      holdsSend ||
      hasUnsavedInput(body, replacement, askOptions) ||
      !sameAddress(
        { anchor, edit, kind, owner, replyTo, statement },
        { ...to, anchor: undefined, edit: undefined, kind }
      )
    ) {
      return false;
    }
    replaceDraft(draft);
    return true;
  };
  useImperativeHandle(
    intake,
    () => ({
      drop: () => discard.current(),
      take: (draft, to) => takeDraft.current(draft, to),
    }),
    [discard]
  );
  const keepAway = useRef((): boolean => false);
  keepAway.current = () => {
    if (
      awayName === undefined ||
      keepsNothing.current ||
      changed !== undefined ||
      (holdsSend && !refusedElsewhere) ||
      !wroteOver(freshBody)
    ) {
      return false;
    }
    unsent.keepAway(awayName, {
      anchor,
      ask: { multiple, options: submittedAskOptions(askOptions), urgency },
      base: edit?.body,
      draft: { body, replacement },
      kind,
      owner,
      replyTo,
      ...seedsField(),
      statement,
    });
    return true;
  };
  useEffect(() => () => void keepAway.current(), []);
  const takeBack = useRef(() => {});
  takeBack.current = () => {
    if (awayName !== undefined) unsent.forgetAway(awayName, here);
  };
  useEffect(() => {
    let keptAsThePageWent = false;
    const going = () => {
      keptAsThePageWent = keepAway.current();
    };
    const shownAgain = (event: PageTransitionEvent) => {
      if (!event.persisted || !keptAsThePageWent) return;
      keptAsThePageWent = false;
      takeBack.current();
    };
    window.addEventListener("pagehide", going);
    window.addEventListener("pageshow", shownAgain);
    return () => {
      window.removeEventListener("pagehide", going);
      window.removeEventListener("pageshow", shownAgain);
    };
  }, []);
  const editBody = edit?.body;
  const editedFrom = useRef(editBody);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the comment's body is the trigger; the field, the send and the keeps are read as they stand at the change
  useEffect(() => {
    if (editBody === undefined || editedFrom.current === editBody) return;
    const writtenOver = editedFrom.current;
    editedFrom.current = editBody;
    const written = { body, replacement };
    if (
      changed === undefined &&
      !(holdsSend && heldRefusal === undefined) &&
      body !== writtenOver &&
      changedUnder(
        {
          draft: written,
          trimsBody: heldRefusal === undefined ? EDIT_TRIMS_BODY : heldRefusal.request.trimsBody,
        },
        writtenOver,
        editBody
      )
    ) {
      if (heldRefusal !== undefined) keepDraft.current();
      else if (awayName !== undefined) {
        unsent.keepAway(awayName, {
          anchor,
          base: writtenOver,
          draft: written,
          owner,
          replyTo,
          statement,
        });
      }
      setChanged(written);
    }
    replaceDraft({ body: editBody });
  }, [editBody]);
  const keepsUnsent = wroteOver("");
  useEffect(() => {
    if (unsentName === undefined || (holdsSend && !refusedElsewhere)) return;
    unsent.write(unsentName, keepsUnsent ? { body, replacement } : undefined);
  }, [body, holdsSend, keepsUnsent, refusedElsewhere, replacement, unsent, unsentName]);
  const elsewhere =
    heldRefusal !== undefined && refusedElsewhere
      ? writtenElsewhere(heldRefusal.request, standing, listingOf)
      : undefined;
  const shown = useRef<
    | {
        readonly address: Address;
        readonly fresh: string;
        readonly moves: number;
        readonly uploadOwner: ArtifactOwner | undefined;
      }
    | undefined
  >(undefined);
  useLayoutEffect(() => {
    const address: Address = { anchor, edit, kind, owner, replyTo, statement };
    const before = shown.current;
    shown.current = { address, fresh: freshBody, moves, uploadOwner: homes.uploadOwner };
    keepsNothing.current = false;
    if (before === undefined) {
      if (initial.away && awayName !== undefined) {
        unsent.forgetAway(awayName, here);
      }
      return;
    }
    if (sameAddress(before.address, address)) return;
    const refusalAt = (at: Address) =>
      heldRefusal !== undefined && sameAddress(heldRefusal.request, at);
    const targetMoved = !sameTarget(before.address, here);
    const sendOut = holdsSend && heldRefusal === undefined;
    const kept =
      targetMoved && awayName !== undefined && !sendOut
        ? unsent.readAway(awayName, replyTo, anchor, statement)
        : undefined;
    const arrivesAtOwn = targetMoved && !sendOut && (refusalAt(address) || kept !== undefined);
    if (before.moves !== moves && !arrivesAtOwn) {
      outgoing.carry(before.address, { owner, replyTo, statement });
      homes.carry(before.uploadOwner);
      if (seeds !== undefined) {
        const carried = withoutOpeningSeeds(body, seeds.current);
        seeds.current = [];
        if (carried !== body) replaceDraft({ body: carried, replacement });
      }
      return;
    }
    if (!targetMoved || sendOut) return;
    const leaving = { body, replacement };
    const ask = { multiple, options: submittedAskOptions(askOptions), urgency };
    const offRefusal = refusalAt(before.address);
    if (offRefusal) {
      outgoing.keep({ ask, draft: leaving, ...seedsField() });
    } else if (awayName !== undefined && wroteOver(before.fresh)) {
      unsent.keepAway(awayName, {
        anchor: before.address.anchor,
        ask,
        draft: leaving,
        kind,
        owner: before.address.owner,
        replyTo: before.address.replyTo,
        ...seedsField(),
        statement: before.address.statement,
      });
    }
    if (awayName === undefined) return;
    if (kept !== undefined) unsent.forgetAway(awayName, here);
    const refusalHere = refusalAt(address);
    const next = refusalHere
      ? heldRefusal?.draft.draft
      : (kept?.draft ??
        (offRefusal ? leaving : heldRefusal?.draft.draft) ??
        (replyTo === null ? { body: seededDraft(seedMentions, "", owner) } : undefined));
    if (seeds !== undefined) {
      seeds.current = refusalHere ? heldSeeds(heldRefusal?.request) : (kept?.seeds ?? []);
    }
    if (next === undefined) return;
    replaceDraft(next);
    if (replyTo !== null) mountedHeld.current = true;
  });
  return {
    awayTakes,
    changed,
    dropAway: (away) => {
      if (awayName !== undefined) {
        unsent.forgetAway(awayName, awayAddressOf(away));
      }
    },
    dropChanged: () => {
      if (changed !== undefined && awayName !== undefined) {
        unsent.forgetAway(awayName, here);
      }
      setChanged(undefined);
    },
    dropOffered: () => offered?.drop(),
    elsewhere,
    forgetUnsent: () => {
      if (unsentName !== undefined) unsent.write(unsentName, undefined);
    },
    goneAway,
    keepDraft: () => keepDraft.current(),
    keepNothing: () => {
      keepsNothing.current = true;
    },
    keptAway,
    offered,
    offerRefused: (held) => {
      if (edit === undefined || readsAsSent(edit.body, held)) {
        replaceDraft(held.draft);
        return;
      }
      setChanged(held.draft);
      replaceDraft({ body: edit.body });
    },
    takeAway: (away) => {
      if (awayTakes !== "here" || awayName === undefined) return;
      replaceDraft({
        body: seededDraft(seedMentions, away.draft.body, owner),
        replacement: away.draft.replacement,
      });
      unsent.forgetAway(awayName, awayAddressOf(away));
    },
    takeChanged: () => {
      if (changed === undefined) return;
      replaceDraft(changed);
      setChanged(undefined);
      if (awayName !== undefined) unsent.forgetAway(awayName, here);
    },
    takeOffered: () => {
      if (offered === undefined || anchor === undefined) return;
      replaceDraft(offered.draft);
      if (offered.ask !== undefined) replaceAsk(offered.ask);
      offered.take({ anchor, kind });
    },
  };
}
