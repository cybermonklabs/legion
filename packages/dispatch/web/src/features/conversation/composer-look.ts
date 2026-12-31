import type { DispatchWriting } from "@legion/contracts/dispatch-writing-boxes";
import type { MutationKey } from "@tanstack/react-query";
import {
  calloutInfoBg,
  calloutInfoBorder,
  overPageBoxLimit,
  pageComposer,
  pageFailedText,
} from "../../theme/classes";
import {
  borderDefault,
  dangerText,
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

export const TONES = {
  main: { foot: textMutedOnSurfaceMuted, label: undefined },
  page: {
    foot: pageQuietText,
    label: `block text-sm font-medium ${pageMutedText}`,
  },
} as const;

export function isRefusedKind(closed: boolean, kind: ComposerKind): boolean {
  return closed && kind !== "comment";
}

export function isComposerDormant(
  refusedKind: boolean,
  finishing: boolean,
  sending: boolean,
  refusal: Error | undefined,
  offered: OfferedDraft | undefined
): boolean {
  return (refusedKind || finishing) && !sending && refusal === undefined && offered === undefined;
}

export function composerNamesOf(mutationKey: MutationKey | undefined, hosted: boolean) {
  const composerName = mutationKey === undefined ? undefined : composerNameOf(mutationKey);
  return { composerName, keptName: hosted ? undefined : composerName };
}

export function composerReadsAgents(
  suppliedAgents: readonly unknown[] | undefined,
  owner: ComposerOwner
): boolean {
  return suppliedAgents === undefined && owner.kind !== "session";
}

export function composerPillsDraft(compact: boolean, outlined: boolean, body: string): string {
  return compact || outlined ? "" : body;
}

type DeliveryWords = Pick<ComposerWords["delivery"], "plain" | "unsupported">;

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

export function composerFormClass(compact: boolean, docked: boolean, pickerOpen: boolean): string {
  if (compact) return "space-y-2";
  if (docked) {
    // biome-ignore lint/plugin/literal-style: on a phone this box stays under the shade of the comments sheet, and over the closed sheet while its own list is open, all below the popup layer
    return `${pickerOpen ? "z-20" : "z-[8]"} fixed inset-x-0 bottom-16 space-y-2 border-t ${overPageBoxLimit} px-4 py-2 max-sm:[--picker-limit:min(13rem,35dvh)] sm:sticky sm:top-0 sm:z-20 sm:-mx-2 sm:border-b sm:px-2 ${borderDefault} ${surfaceBg}`;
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
            outlined: outline !== undefined,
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

export function composerFootInsetActive(
  dormant: boolean,
  docked: boolean,
  hasFrame: boolean
): boolean {
  return !dormant && (docked || hasFrame);
}
