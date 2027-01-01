import { Button, IconButton, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { useMediaQuery } from "../shell/useDialog";
import { HEADER_SCROLLS_QUERY } from "./identity-block";
import { pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

export const PIN_CONTROL = '[data-issue-action="pin"]';

export const CLOSE_CONTROL = '[data-issue-action="close"]';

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
  readonly pinning: boolean;
}): ReactNode {
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  const pinName = pinned ? CONTROL_LABELS.unpin_issue : CONTROL_LABELS.pin_issue;
  const closeWords = closing ? ANSWER_LINES.saving_close : CONTROL_LABELS.close_issue;
  return (
    <PaletteScope name="page">
      <span className="flex shrink-0 items-center gap-1" data-issue-acts="">
        {phone ? (
          <IconButton
            aria-pressed={pinned}
            data-issue-action="pin"
            icon="pin"
            label={pinName}
            onClick={onPin}
            pending={pinning}
            {...pageChrome}
          />
        ) : (
          <Button
            aria-label={pinName}
            aria-pressed={pinned}
            data-issue-action="pin"
            onClick={onPin}
            pending={pinning}
            size="compact"
            variant="ghost"
            {...pageChrome}
          >
            {pinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin}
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
            size="compact"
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
