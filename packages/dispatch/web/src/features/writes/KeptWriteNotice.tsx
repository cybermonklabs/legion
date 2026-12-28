import { Button } from "@legion/design/ui/compact";
import type { ComponentProps, ComponentPropsWithoutRef, ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { heldPress } from "../../components/held-press";
import { DISCARD_LABEL } from "./write-words";

export function KeptWriteNotice({
  alert = false,
  className,
  message,
  onDiscard,
  onRetry,
  retrying = false,
  ...line
}: Omit<ComponentProps<"div">, "children"> & {
  readonly alert?: boolean;
  readonly message: string;
  readonly onDiscard: () => void;
  readonly onRetry?: () => void;
  readonly retrying?: boolean;
}): ReactNode {
  return (
    <div
      className={`${className === undefined ? "" : `${className} `}flex flex-wrap items-center gap-3`}
      {...line}
    >
      <QueryError alert={alert} message={message} onRetry={onRetry} retrying={retrying} />
      <Button variant="secondary-compact" {...heldPress(false, onDiscard)}>
        {DISCARD_LABEL}
      </Button>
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
  ...line
}: Omit<ComponentPropsWithoutRef<"div">, "children"> & { readonly kept: KeptNote }): ReactNode {
  return (
    <KeptWriteNotice
      alert={kept.alert}
      message={kept.note}
      onDiscard={kept.discard}
      onRetry={kept.retry}
      {...line}
    />
  );
}
