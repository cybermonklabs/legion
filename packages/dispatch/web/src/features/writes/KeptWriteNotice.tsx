import type { ComponentProps, ComponentPropsWithoutRef, ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { DISCARD_LABEL } from "./write-words";

export function KeptWriteNotice({
  alert = false,
  className,
  message,
  oneLine = false,
  onDiscard,
  onRetry,
  retrying = false,
  ...line
}: Omit<ComponentProps<"div">, "children"> & {
  readonly alert?: boolean;
  readonly message: string;
  readonly oneLine?: boolean;
  readonly onDiscard: () => void;
  readonly onRetry?: () => void;
  readonly retrying?: boolean;
}): ReactNode {
  return (
    <div
      className={`${className === undefined ? "" : `${className} `}flex items-center gap-3 ${oneLine ? "min-w-0" : "flex-wrap"}`}
      {...line}
    >
      <QueryError
        alert={alert}
        message={message}
        oneLine={oneLine}
        onRetry={onRetry}
        retrying={retrying}
      />
      <RefusableButton
        className={oneLine ? "shrink-0 text-sm underline" : undefined}
        look={oneLine ? "chip-remove" : "secondary-compact"}
        onPress={onDiscard}
        refusal={null}
      >
        {DISCARD_LABEL}
      </RefusableButton>
    </div>
  );
}

export interface KeptNote {
  readonly alert: boolean;
  readonly discard: () => void;
  readonly note: string;
  readonly retry: () => void;
}

export function KeptNoteNotice({
  kept,
  oneLine,
  ...line
}: Omit<ComponentPropsWithoutRef<"div">, "children"> & {
  readonly kept: KeptNote;
  readonly oneLine?: boolean;
}): ReactNode {
  return (
    <KeptWriteNotice
      alert={kept.alert}
      message={kept.note}
      oneLine={oneLine}
      onDiscard={kept.discard}
      onRetry={kept.retry}
      {...line}
    />
  );
}
