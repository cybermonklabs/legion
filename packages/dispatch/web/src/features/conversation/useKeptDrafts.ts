import type { AskUrgency } from "@legion/contracts";
import {
  type Ref,
  type RefObject,
  useEffect,
  useEffectEvent,
  useImperativeHandle,
  useInsertionEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import type { ArtifactOwner } from "../../api/client";
import {
  type AskOptionDraft,
  type Draft,
  freshSeededDraft,
  replyPrefill,
  type SeededMention,
  submittedAskOptions,
  withoutOpeningSeeds,
} from "./composer-draft";
import {
  type ComposerAnchor,
  type DraftIntake,
  hasUnsavedInput,
  type ReplyListing,
  type ReplyTarget,
  sameAnchor,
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

interface KeptField {
  readonly askOptions: readonly AskOptionDraft[];
  readonly body: string;
  readonly multiple: boolean;
  readonly replacement: string;
  readonly urgency: AskUrgency;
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
    body: edit?.body ?? freshSeededDraft(seedMentions),
    changed: undefined,
    replacement: "",
    taken: false,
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

export interface OfferedDraft extends AwayDraft {
  readonly drop: () => void;
  readonly note: string | undefined;
  readonly take: (at: Pick<SentRequest, "anchor" | "kind">) => void;
}

export function stoppedOfferOf(
  held: HeldSend | undefined
): Omit<OfferedDraft, "drop" | "take"> | undefined {
  if (held?.status !== "refused") return undefined;
  return { ...awayDraftOf(held), note: movedSendNote(held.request) };
}

export function keptForOtherWords(
  kept: readonly AwayDraft[],
  anchor: ComposerAnchor | undefined,
  replyTo: ReplyTarget | null
): AwayDraft | undefined {
  if (anchor === undefined) return undefined;
  return kept
    .filter((away) => sameReply(away.replyTo, replyTo) && !sameAnchor(away.anchor, anchor))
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
  mountedHeldRef,
  moves,
  outgoing,
  owner,
  replaceAsk,
  replaceDraft,
  replyTo,
  seedMentions,
  seedsRef,
  standing,
  statement,
  stoppedAside,
  takeSeededDraft,
  unsent,
}: ShownAddress &
  KeptUnder & {
    readonly field: KeptField;
    readonly discard: RefObject<() => void>;
    readonly homes: DraftHomes;
    readonly initial: MountDraft;
    readonly intake: Ref<DraftIntake> | undefined;
    readonly listingOf: (reply: ReplyTarget) => ReplyListing;
    readonly mountedHeldRef: RefObject<boolean>;
    readonly moves: number;
    readonly outgoing: ComposerSend;
    readonly replaceAsk: (ask: SentRequest["ask"]) => void;
    readonly replaceDraft: (draft: Draft) => void;
    readonly seedMentions: readonly { readonly target: string; readonly title: string }[];
    readonly seedsRef?: RefObject<readonly SeededMention[]>;
    readonly stoppedAside: OfferedDraft | undefined;
    readonly takeSeededDraft: (draft: SentDraft) => void;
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
    if (stoppedAside !== undefined) return stoppedAside;
    if (anchor === undefined) return undefined;
    if (keptOffer === undefined || awayName === undefined) return undefined;
    const forget = () => unsent.forgetAway(awayName, awayAddressOf(keptOffer));
    return { ...keptOffer, drop: forget, note: undefined, take: forget };
  }, [anchor, awayName, keptOffer, stoppedAside, unsent]);
  const [changed, setChanged] = useState<SentDraft | undefined>(initial.changed);
  const keepsNothing = useRef(false);
  const seedsField = () =>
    seedsRef === undefined || seedsRef.current.length === 0 ? {} : { seeds: seedsRef.current };
  const keep = (kept: KeptField): void => {
    if (elsewhere !== undefined || changed !== undefined) return;
    outgoing.keep({
      ask: {
        multiple: kept.multiple,
        options: submittedAskOptions(kept.askOptions),
        urgency: kept.urgency,
      },
      draft: { body: kept.body, replacement: kept.replacement },
      ...seedsField(),
    });
  };
  const keepDraft = useRef(() => {});
  useInsertionEffect(() => {
    keepDraft.current = () => keep(field);
  });
  const keepFields = useEffectEvent(keep);
  useEffect(() => () => keepDraft.current(), []);
  useLayoutEffect(() => {
    keepFields({ askOptions, body, multiple, replacement, urgency });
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
    edit?.body ?? (replyTo === null ? freshSeededDraft(seedMentions) : replyPrefill(replyTo).body);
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
  useInsertionEffect(() => {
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
  });
  useImperativeHandle(
    intake,
    () => ({
      drop: () => discard.current(),
      take: (draft, to) => takeDraft.current(draft, to),
    }),
    [discard]
  );
  const keepAway = useEffectEvent((): boolean => {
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
  });
  useEffect(() => () => void keepAway(), []);
  const takeBack = useEffectEvent(() => {
    if (awayName !== undefined) unsent.forgetAway(awayName, here);
  });
  useEffect(() => {
    let keptAsThePageWent = false;
    const going = () => {
      keptAsThePageWent = keepAway();
    };
    const shownAgain = (event: PageTransitionEvent) => {
      if (!event.persisted || !keptAsThePageWent) return;
      keptAsThePageWent = false;
      takeBack();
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
  const editBodyChanged = useEffectEvent((editBody: string) => {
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
  });
  useEffect(() => {
    if (editBody === undefined || editedFrom.current === editBody) return;
    editBodyChanged(editBody);
  }, [editBody]);
  const keepsUnsent = wroteOver(replyTo === null ? "" : replyPrefill(replyTo).body);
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
      if (seedsRef !== undefined) {
        const carried = withoutOpeningSeeds(body, seedsRef.current);
        seedsRef.current = [];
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
        (replyTo === null ? { body: freshSeededDraft(seedMentions) } : undefined));
    if (seedsRef !== undefined) {
      seedsRef.current = refusalHere ? heldSeeds(heldRefusal?.request) : (kept?.seeds ?? []);
    }
    if (next === undefined) return;
    replaceDraft(next);
    if (replyTo !== null) mountedHeldRef.current = true;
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
      takeSeededDraft(away.draft);
      unsent.forgetAway(awayName, awayAddressOf(away));
    },
    takeChanged: () => {
      if (changed === undefined) return;
      replaceDraft(changed);
      setChanged(undefined);
      if (awayName !== undefined) unsent.forgetAway(awayName, here);
    },
    takeOffered: () => {
      if (offered === undefined) return;
      replaceDraft(
        anchor === undefined && body !== ""
          ? { ...offered.draft, body: `${offered.draft.body.trimEnd()}\n\n${body}` }
          : offered.draft
      );
      if (offered.ask !== undefined) replaceAsk(offered.ask);
      offered.take({ anchor, kind });
    },
  };
}
