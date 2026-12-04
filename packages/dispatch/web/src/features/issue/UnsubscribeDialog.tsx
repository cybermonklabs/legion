import type { ReactNode } from "react";

import { useTooltips } from "../../components/tooltips";
import {
  backdrop40,
  dangerHoverBorder,
  hoverToDangerText,
  pageHairBorder,
  pagePaperBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  card,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  secondaryButtonBorder,
  secondaryButtonText,
  textMutedHoverToSecondary,
} from "../../theme/shell-classes";
import { useDialog } from "../shell/useDialog";

/**
 * The dialog's colours by where it is drawn: `main`'s on today's pages, and inside `NoTooltips`
 * the new issue page's, as Decline to answer's dialog (`ask-body/DeclineControl.tsx`) draws them,
 * with Confirm turning the page's failed red under the pointer.
 */
export const UNSUBSCRIBE_TONES = {
  main: {
    backdrop: backdrop40,
    cancel: `${secondaryButtonBorder} ${secondaryButtonText} ${textMutedHoverToSecondary}`,
    card,
    confirm: `${secondaryButtonBorder} ${secondaryButtonText} ${hoverToDangerText} ${dangerHoverBorder}`,
    message: textPrimaryOnSurface,
  },
  page: {
    backdrop: "bg-icon-rail/40",
    cancel: `${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
    card: `${pageHairBorder} ${pagePaperBg}`,
    confirm: `${pageLineBorder} ${pagePaperBg} ${pageInkText} hover:text-page-failed hover:border-page-failed`,
    message: pageInkText,
  },
} as const;

export interface UnsubscribeDialogProps {
  /** The dialog's accessible name; the action it confirms. */
  label?: string;
  message: string;
  onCancel: () => void;
  onConfirm: () => void;
}

/**
 * Confirms removing a subscriber from an issue's or project document's "Subscribed
 * agents" list (IssueHeader, DocumentPage) or a follower or subscriber from an ask card's
 * "Reaches" list (AskRecipients). Escape, a backdrop click, and Cancel all dismiss without
 * action; Confirm is the only path that removes.
 */
export function UnsubscribeDialog({
  label = "Unsubscribe",
  message,
  onCancel,
  onConfirm,
}: UnsubscribeDialogProps): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: onCancel, open: true });
  const tones = UNSUBSCRIBE_TONES[useTooltips() ? "main" : "page"];

  return (
    <>
      <div
        aria-hidden="true"
        className={`fixed inset-0 z-40 ${tones.backdrop}`}
        onClick={onCancel}
      />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-center justify-center p-4">
        <div
          aria-label={label}
          aria-modal="true"
          className={`pointer-events-auto w-full max-w-sm space-y-4 rounded-lg border p-4 shadow-xl ${tones.card}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <p className={`text-sm ${tones.message}`}>{message}</p>
          <div className="flex justify-end gap-2">
            <button
              className={`rounded border px-3 py-1.5 text-sm font-medium ${tones.cancel}`}
              onClick={onCancel}
              type="button"
            >
              Cancel
            </button>
            <button
              className={`rounded border px-3 py-1.5 text-sm font-medium ${tones.confirm}`}
              onClick={onConfirm}
              type="button"
            >
              Confirm
            </button>
          </div>
        </div>
      </div>
    </>
  );
}
