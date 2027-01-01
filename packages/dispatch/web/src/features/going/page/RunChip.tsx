import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { badgeHigh, textPrimaryOnSurface, unreadDotBg } from "../../../theme/classes";
import {
  borderDefault,
  calloutWarningBorder,
  surfaceBg,
  textMutedOnSurface,
} from "../../../theme/shell-classes";
import { MarkIcon, Spinner } from "../plan-card/plan-parts";
import type { ChipKind } from "./going-words";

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
  kind,
  more = 0,
  notice,
  onDismiss,
  onHold,
  onOpen,
  title,
  word,
}: {
  readonly kind: ChipKind;
  readonly more?: number;
  readonly notice?: string | undefined;
  readonly onDismiss: (() => void) | undefined;
  readonly onHold?: (held: boolean) => void;
  readonly onOpen: () => void;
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
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) onHold?.(false);
      }}
      onFocus={() => onHold?.(true)}
      onMouseEnter={() => onHold?.(true)}
      onMouseLeave={() => onHold?.(false)}
      role="status"
    >
      <button
        className="-m-px flex min-h-8 min-w-0 items-center gap-2 rounded-full px-3"
        data-testid="going-chip-open"
        onClick={onOpen}
        title="Open this run in the bar"
        type="button"
      >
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
      </button>
      {notice === undefined ? null : (
        <Button onClick={onOpen} variant="secondary-compact">
          {notice}
        </Button>
      )}
      {onDismiss === undefined ? null : (
        <button
          aria-label="Hide this run"
          className={`-m-px flex min-h-8 items-center rounded-full px-2 ${textMutedOnSurface}`}
          data-testid="going-chip-hide"
          onClick={onDismiss}
          type="button"
        >
          ×
        </button>
      )}
    </p>
  );
}
