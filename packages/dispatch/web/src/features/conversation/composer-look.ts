import type { DispatchWriting } from "@legion/contracts/dispatch-writing-boxes";
import type { MutationKey } from "@tanstack/react-query";
import {
  calloutInfoBg,
  calloutInfoBorder,
  focusBorder,
  pageComposer,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
} from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  pageInkText,
  pageMutedText,
  pageQuietText,
  surfaceBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import type { ComposerKind, ComposerOwner, ReplyTarget } from "./composer-model";
import { composerNameOf } from "./composer-names";
import {
  COMPOSER_WORDS,
  type ComposerWords,
  EDIT_READING,
  KEPT_EDIT_WORDS,
} from "./composer-words";
import type { HeldSend } from "./held-sends";
import type { OfferedDraft } from "./useKeptDrafts";

/** The body's field and label, and the composer's muted lines, by the host's palette. */
export const TONES = {
  main: { field: undefined, foot: textMutedOnSurfaceMuted, label: undefined },
  page: {
    field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
    foot: pageQuietText,
    label: `block text-sm font-medium ${pageMutedText}`,
  },
} as const;

export function isRefusedKind(closed: boolean, kind: ComposerKind): boolean {
  return closed && kind !== "comment";
}

/** A closed or finishing composer stays visible while it has a send, refusal or offered draft. */
export function isComposerDormant(
  refusedKind: boolean,
  finishing: boolean,
  sending: boolean,
  refusal: Error | undefined,
  offered: OfferedDraft | undefined
): boolean {
  return (refusedKind || finishing) && !sending && refusal === undefined && offered === undefined;
}

/** This composer's send by name, which is what the margin looks it up by, and the name the
 *  reader's unsent drafts are kept under (`useKeptDrafts`): none where the host keeps the draft
 *  itself (`hostDraft`). */
export function composerNamesOf(mutationKey: MutationKey | undefined, hosted: boolean) {
  const composerName = mutationKey === undefined ? undefined : composerNameOf(mutationKey);
  return { composerName, keptName: hosted ? undefined : composerName };
}

/** Whether the composer reads the registry itself: not where its host hands it the rows, nor in a
 *  session's own thread, whose one party the session's own page reads. */
export function composerReadsAgents(
  suppliedAgents: readonly unknown[] | undefined,
  owner: ComposerOwner
): boolean {
  return suppliedAgents === undefined && owner.kind !== "session";
}

/** The draft the pills under it read: none in a compact box - an inline reply, an edit - or on
 *  the issue page's line, which show no pills and ask nothing for them. */
export function composerPillsDraft(compact: boolean, outlined: boolean, body: string): string {
  return compact || outlined ? "" : body;
}

type DeliveryWords = Pick<ComposerWords["delivery"], "plain" | "unsupported">;

/** Why Send refuses and what it would deliver, in the host's words if supplied. */
export function composerWords(
  answers:
    | { readonly refusals: ComposerWords["refusals"]; readonly delivery: DeliveryWords }
    | undefined
) {
  return {
    refusalWords: answers?.refusals ?? COMPOSER_WORDS.refusals,
    deliveryWords: answers?.delivery ?? COMPOSER_WORDS.delivery,
  };
}

export function composerOwnLabel(editing: boolean, inline: boolean, kind: ComposerKind): string {
  if (editing) return "Edit comment";
  if (inline) return "Reply";
  if (kind === "ask") return "Question";
  if (kind === "suggestion") return "Reason";
  return "Comment";
}

/** The issue page supplies its own labels for a comment, an edit and a question. */
export function composerBodyLabel(
  ownLabel: string,
  editing: boolean,
  kind: ComposerKind,
  hostField: { readonly ask: string; readonly comment: string; readonly edit: string } | undefined
): string {
  if (hostField === undefined) return ownLabel;
  if (editing) return hostField.edit;
  return kind === "ask" ? hostField.ask : hostField.comment;
}

export function composerTitle(editing: boolean, kind: ComposerKind): string {
  if (editing) return "Save";
  return kind === "ask" ? "Ask" : "Send";
}

/** The write that selects the field's row in the writing list. */
export function composerWrites(
  editing: boolean,
  kind: ComposerKind,
  owner: ComposerOwner,
  replyTo: Pick<ReplyTarget, "parentKind"> | null
): DispatchWriting {
  if (editing) return "comment-edit";
  if (kind === "ask" || kind === "suggestion") return kind;
  if (owner.kind === "session") return "agent-message";
  return replyTo?.parentKind === "message" ? "message-reply" : "comment";
}

/** An issue picker offers its people and stopped roles. A project document has no issue. */
export function composerPickerScope(owner: ComposerOwner) {
  return {
    pickerIssue: owner.kind === "issue" ? owner.issueKey : undefined,
    pickerProject: owner.kind === "artifact" ? owner.project : undefined,
  };
}

export function composerTones(palette: keyof typeof TONES, outlined: boolean) {
  const tones = TONES[palette];
  return {
    tones,
    mutedTone: outlined ? pageMutedText : textMutedOnSurface,
    quietTone: outlined ? pageMutedText : tones.foot,
    failedTone: outlined ? pageFailedText : dangerText,
  };
}

/** What Send says while it is busy: a send out, an upload into the draft, or the read of the
 *  edited comment's body a save waits on (`reading`, `useEditBlocks`). */
export function composerSendBusy(
  sending: boolean,
  pendingUploads: number,
  outlineWords: { readonly sending: string; readonly uploading: string } | undefined,
  reading: boolean
): string | undefined {
  if (sending) return outlineWords?.sending ?? "Sending…";
  if (pendingUploads > 0) return outlineWords?.uploading ?? "Uploading file…";
  if (reading) return EDIT_READING;
  return undefined;
}

/** The standard form is a compact box, docked at the screen's foot, or a callout. */
export function composerFormClass(compact: boolean, docked: boolean, pickerOpen: boolean): string {
  if (compact) return "space-y-2";
  if (docked) {
    return `${pickerOpen ? "z-20" : "z-[8]"} fixed inset-x-0 bottom-16 space-y-2 border-t px-4 py-2 sm:sticky sm:top-0 sm:z-20 sm:-mx-2 sm:border-b sm:px-2 ${borderDefault} ${surfaceBg}`;
  }
  return `space-y-3 rounded-xl border p-3 ${calloutInfoBorder} ${calloutInfoBg}`;
}

export function composerFormPresentation(
  outline:
    | { readonly names?: { readonly form: string }; readonly answers?: { readonly late: string } }
    | undefined,
  compact: boolean,
  docked: boolean,
  pickerOpen: boolean,
  held: HeldSend | undefined,
  onStop: () => void,
  quietTone: string
) {
  // A late send is still the server's: it offers Stop trying, not Retry, which could send twice.
  // An edit an older build kept sends nothing, only reads the comment, so it says that.
  return {
    ariaLabel: outline?.names?.form ?? "Comment composer",
    className:
      outline === undefined ? composerFormClass(compact, docked, pickerOpen) : pageComposer.box,
    late:
      held?.status === "late"
        ? {
            message:
              held.request.edit?.olderBuild === true
                ? KEPT_EDIT_WORDS.checking
                : (outline?.answers?.late ?? COMPOSER_WORDS.late),
            onStop,
            quietTone,
            stopping: held.stopping,
          }
        : undefined,
  };
}

export function composerFieldsetClass(compact: boolean, docked: boolean): string {
  if (compact) return "min-w-0 space-y-2 border-0 p-0";
  if (docked) return "min-w-0 border-0 p-0";
  return "min-w-0 space-y-3 border-0 p-0";
}

/** The gap between the parts of a composer's foot (`ComposerFoot`): the space its fieldset sets
 *  between its other parts (`composerFieldsetClass`), as a flex column's gap, which follows the
 *  order the parts are drawn in where `composerRedrawOrder` moves some of them. */
export function composerFootGap(compact: boolean, docked: boolean): string {
  if (compact) return "gap-2";
  if (docked) return "";
  return "gap-3";
}

/**
 * Where a composer's foot draws the parts that redraw without the reader's own act - the draft's
 * pills once the typing rests, the kept offers and the delivery notices once a read answers, the
 * send state once a send, an upload or the host's read answers (`ComposerFoot`'s group): on the
 * side of Send away from the edge the composer's box is held at. Growth then changes only the
 * box's free side. Ordering cannot prevent document scroll clamping when the group shrinks.
 * `ComposerFoot` holds the group's minimum height through a page press to prevent that shrinkage.
 *
 * A box in the page's flow, or stuck to the top of the screen, is held at its top and grows
 * downward: the parts go after Send, in the document's order. A box fixed at the foot of the screen
 * is held at its bottom and grows upward: the parts go before Send (`order-first`). The docked look
 * is fixed at the foot below `sm` and sticks to the top from `sm` up (`composerFormClass`), so its
 * order switches at `sm`; a compact composer is never drawn docked. A host's frame fixed at the
 * foot (`ComposerFrame`'s `atFoot`) is fixed there at every width. The document keeps one order
 * everywhere, Send and its line first, so only the drawn order changes.
 */
export function composerRedrawOrder(
  compact: boolean,
  docked: boolean,
  frameAtFoot: boolean
): string {
  if (frameAtFoot) return "order-first";
  if (docked && !compact) return "order-first sm:order-none";
  return "";
}

export function composerFootInsetActive(
  dormant: boolean,
  docked: boolean,
  hasFrame: boolean
): boolean {
  return !dormant && (docked || hasFrame);
}
