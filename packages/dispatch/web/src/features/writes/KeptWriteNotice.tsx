import { Button } from "@legion/design/ui";
import type { ComponentProps, ComponentPropsWithoutRef, ReactNode } from "react";

import { armHeldClick } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { PagePalette } from "../../components/tooltips";
import { DISCARD_LABEL } from "./write-words";

export function KeptWriteNotice({
  alert = false,
  className,
  compact = false,
  message,
  onDiscard,
  onRetry,
  retrying = false,
  ...line
}: Omit<ComponentProps<"div">, "children"> & {
  readonly alert?: boolean;
  readonly compact?: boolean;
  readonly message: string;
  readonly onDiscard: () => void;
  readonly onRetry?: () => void;
  readonly retrying?: boolean;
}): ReactNode {
  const row = `${className === undefined ? "" : `${className} `}flex flex-wrap items-center gap-3`;
  const note = { alert, message, onRetry, retrying };
  const discard = (
    <PagePalette>
      <Button
        onClick={(event) => {
          armHeldClick(event);
          onDiscard();
        }}
        variant={compact ? "link-danger" : "secondary-compact"}
      >
        {DISCARD_LABEL}
      </Button>
    </PagePalette>
  );
  if (compact) {
    return (
      <div className={`${row} min-w-0`} {...line}>
        <QueryError compact {...note}>
          {discard}
        </QueryError>
      </div>
    );
  }
  return (
    <div className={row} {...line}>
      <QueryError {...note} />
      {discard}
    </div>
  );
}

export interface KeptNote {
  readonly alert: boolean;
  readonly discard: () => void;
  readonly note: string;
  readonly retry: (() => void) | undefined;
}

export function KeptNoteNotice({
  compact,
  kept,
  ...line
}: Omit<ComponentPropsWithoutRef<"div">, "children"> & {
  readonly compact?: boolean;
  readonly kept: KeptNote;
}): ReactNode {
  return (
    <KeptWriteNotice
      alert={kept.alert}
      compact={compact}
      message={kept.note}
      onDiscard={kept.discard}
      onRetry={kept.retry}
      {...line}
    />
  );
}
