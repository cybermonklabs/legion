import { Button, IconButton, TextButton } from "@legion/design/ui";
import type { ReactNode, RefObject } from "react";

import { ARM_ON_PRESS } from "../../../components/focus-place";
import { badgeHigh, textPrimaryOnSurface, unreadDotBg } from "../../../theme/classes";
import {
  borderDefault,
  calloutWarningBorder,
  surfaceBg,
  textMutedOnSurface,
} from "../../../theme/shell-classes";
import { MarkIcon, Spinner } from "../plan-card/plan-parts";
import type { ChipKind } from "./going-words";
import type { NoticeHold } from "./useHeldNotice";

function ChipMark({ kind }: { readonly kind: ChipKind }): ReactNode {
  switch (kind) {
    case "working":
      return <Spinner />;
    case "approval":
      return <MarkIcon kind="waiting" />;
    case "done":
      return (
        <span
          aria-hidden="true"
          className={`inline-block size-2 shrink-0 rounded-full ${unreadDotBg}`}
        />
      );
    case "failed":
      return <MarkIcon kind="failed" />;
    case "stopped":
      return <MarkIcon kind="undone" />;
  }
}

export function RunChip({
  hold,
  kind,
  more = 0,
  notice,
  onDismiss,
  onOpen,
  place,
  title,
  word,
}: {
  readonly hold?: NoticeHold;
  readonly kind: ChipKind;
  readonly more?: number;
  readonly notice?: string | undefined;
  readonly onDismiss: (() => void) | undefined;
  readonly onOpen: () => void;
  readonly place?: RefObject<HTMLParagraphElement | null>;
  readonly title: string;
  readonly word: string;
}): ReactNode {
  const look =
    kind === "approval"
      ? `${badgeHigh.bg} ${badgeHigh.text} ${calloutWarningBorder}`
      : `${surfaceBg} ${borderDefault} ${textPrimaryOnSurface}`;
  return (
    <p
      className={`pointer-events-auto flex max-w-[min(28rem,calc(100vw-2rem))] items-center rounded-full border text-xs shadow-lg ${look}`}
      data-state={kind}
      data-testid="going-chip"
      {...hold}
      {...ARM_ON_PRESS}
      ref={place}
      role="status"
    >
      <TextButton
        corner="full"
        data-testid="going-chip-open"
        onClick={onOpen}
        title="Open this run in the bar"
        tone="inherit"
        wrap
      >
        <span className="flex min-h-8 min-w-0 items-center gap-2 px-3">
          <ChipMark kind={kind} />
          <span className="min-w-0 truncate" data-testid="going-chip-text">
            {word} · {title}
          </span>
          {more === 0 ? null : (
            <span className={`shrink-0 tabular-nums ${textMutedOnSurface}`}>
              <span aria-hidden="true">+{more}</span>
              <span className="sr-only"> and {more} more</span>
            </span>
          )}
        </span>
      </TextButton>
      {notice === undefined ? null : (
        <Button onClick={onOpen} variant="secondary-compact">
          {notice}
        </Button>
      )}
      {onDismiss === undefined ? null : (
        <IconButton
          data-testid="going-chip-hide"
          icon="close"
          label="Hide this run"
          onClick={onDismiss}
        />
      )}
    </p>
  );
}
