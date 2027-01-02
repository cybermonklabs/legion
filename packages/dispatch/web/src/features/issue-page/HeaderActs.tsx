import { Button, IconButton, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { useMediaQuery } from "../../hooks/useDialog";
import { HEADER_SCROLLS_QUERY } from "./identity-block";
import { pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

export const PIN_CONTROL = '[data-issue-action="pin"]';

export const CLOSE_CONTROL = '[data-issue-action="close"]';

const PINNING = {
  pin: { name: ANSWER_LINES.saving_pin_issue, words: ANSWER_LINES.saving_pin },
  unpin: { name: ANSWER_LINES.saving_unpin_issue, words: ANSWER_LINES.saving_unpin },
} as const;

export function HeaderActs({
  closing,
  isClosed,
  onClose,
  onPin,
  pinned,
  pinning,
}: {
  readonly closing: boolean;
  readonly isClosed: boolean;
  readonly onClose: () => void;
  readonly onPin: () => void;
  readonly pinned: boolean;
  readonly pinning: keyof typeof PINNING | undefined;
}): ReactNode {
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  const pin =
    pinning !== undefined
      ? PINNING[pinning]
      : pinned
        ? { name: CONTROL_LABELS.unpin_issue, words: CONTROL_LABELS.unpin }
        : { name: CONTROL_LABELS.pin_issue, words: CONTROL_LABELS.pin };
  const closeWords = closing ? ANSWER_LINES.saving_close : CONTROL_LABELS.close_issue;
  return (
    <PaletteScope name="page">
      <span
        className="ml-auto flex shrink-0 items-center gap-1 any-pointer-coarse:gap-2"
        data-issue-acts=""
      >
        {phone ? (
          <IconButton
            data-issue-action="pin"
            icon="pin"
            label={pin.name}
            onClick={onPin}
            pending={pinning !== undefined}
            {...pageChrome}
          />
        ) : (
          <Button
            aria-label={pin.name}
            data-issue-action="pin"
            onClick={onPin}
            pending={pinning !== undefined}
            variant="ghost"
            {...pageChrome}
          >
            {pin.words}
          </Button>
        )}
        {isClosed ? null : phone ? (
          <IconButton
            data-issue-action="close"
            icon="close-issue"
            label={closeWords}
            onClick={onClose}
            pending={closing}
            {...pageChrome}
          />
        ) : (
          <Button
            data-issue-action="close"
            onClick={onClose}
            pending={closing}
            variant="ghost"
            {...pageChrome}
          >
            {closeWords}
          </Button>
        )}
      </span>
    </PaletteScope>
  );
}
