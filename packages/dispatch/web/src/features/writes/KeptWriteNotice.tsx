import type { ComponentProps, ComponentPropsWithoutRef, ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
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
  const discard = (
    <RefusableButton
      className={compact ? "text-sm underline" : undefined}
      look={compact ? "chip-remove" : "secondary-compact"}
      onPress={onDiscard}
      refusal={null}
    >
      {DISCARD_LABEL}
    </RefusableButton>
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
        retrying={retrying}
      >
        {compact ? discard : null}
      </QueryError>
      {compact ? null : discard}
    </div>
  );
}

export interface KeptNote<Retry extends (() => void) | undefined = () => void> {
  readonly alert: boolean;
  readonly discard: () => void;
  readonly note: string;
  readonly retry: Retry;
}

export function KeptNoteNotice({
  compact,
  kept,
  ...line
}: Omit<ComponentPropsWithoutRef<"div">, "children"> & {
  readonly compact?: boolean;
  readonly kept: KeptNote<(() => void) | undefined>;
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
