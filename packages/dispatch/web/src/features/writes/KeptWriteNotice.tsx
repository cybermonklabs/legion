import { Button, PaletteScope } from "@legion/design/ui";
import type { ComponentProps, ComponentPropsWithoutRef, ReactNode } from "react";

import { armHeldClick } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { useTooltips } from "../../components/tooltips";
import { DISCARD_LABEL } from "./write-words";

export function KeptWriteNotice({
  alert = false,
  className,
  compact = false,
  message,
  onDiscard,
  onRetry,
  refusal,
  retrying = false,
  ...line
}: Omit<ComponentProps<"div">, "children"> & {
  readonly alert?: boolean;
  readonly compact?: boolean;
  readonly message: string;
  readonly onDiscard: () => void;
  readonly onRetry?: () => void;
  readonly refusal?: string | null;
  readonly retrying?: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  const discard = compact ? (
    <RefusableButton
      className="text-sm underline"
      look="chip-remove"
      onPress={onDiscard}
      refusal={null}
    >
      {DISCARD_LABEL}
    </RefusableButton>
  ) : (
    <PaletteScope name={tooltips ? null : "page"}>
      <Button
        onClick={(event) => {
          armHeldClick(event);
          onDiscard();
        }}
        variant="secondary-compact"
      >
        {DISCARD_LABEL}
      </Button>
    </PaletteScope>
  );
  return (
    <div
      className={`${className === undefined ? "" : `${className} `}flex flex-wrap items-center gap-3 ${compact ? "min-w-0" : ""}`}
      {...line}
    >
      <QueryError
        alert={alert}
        compact={compact}
        message={message}
        onRetry={onRetry}
        refusal={refusal}
        retrying={retrying}
      >
        {compact ? discard : null}
      </QueryError>
      {compact ? null : discard}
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
