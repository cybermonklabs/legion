import { TextButton } from "@legion/design/ui";
import type { ReactNode } from "react";

import { badgeHigh, textPrimaryOnSurface, unreadDotBg } from "../../../theme/classes";
import {
  borderDefault,
  calloutWarningBorder,
  surfaceBg,
  textMutedOnSurface,
} from "../../../theme/shell-classes";
import { MarkIcon, Spinner } from "../plan-card/PlanCard";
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
  onDismiss,
  onOpen,
  title,
  word,
}: {
  readonly kind: ChipKind;
  readonly onDismiss: (() => void) | undefined;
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
      className={`pointer-events-auto flex min-h-8 max-w-[min(28rem,calc(100vw-2rem))] items-center gap-2 rounded-full border pl-3 text-xs shadow-lg ${look} ${onDismiss === undefined ? "pr-3" : "pr-1"}`}
      data-state={kind}
      data-testid="going-chip"
      role="status"
    >
      <ChipMark kind={kind} />
      <span className="flex min-w-0 flex-1" data-testid="going-chip-text">
        <TextButton
          data-testid="going-chip-open"
          onClick={onOpen}
          title="Open this run in the bar"
          tone="inherit"
        >
          {`${word} · ${title}`}
        </TextButton>
      </span>
      {onDismiss === undefined ? null : (
        <span className={`flex shrink-0 px-2 ${textMutedOnSurface}`}>
          <TextButton
            aria-label="Hide this run"
            data-testid="going-chip-hide"
            onClick={onDismiss}
            title="Hide this run"
            tone="inherit"
          >
            ×
          </TextButton>
        </span>
      )}
    </p>
  );
}
