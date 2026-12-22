import type { ComponentProps, ComponentPropsWithoutRef, ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { DISCARD_LABEL } from "./write-words";

/** A kept write a surface draws from the store (`KeyedWriteResult.kept`), as every surface draws
 *  it: what the surface says of it (`keptNote`), with Retry where the surface offers one, and
 *  Discard, on one line that wraps. Drawn as plain text (no `alert` or `status` role) by default,
 *  and as `role="alert"` only when `alert` is `true` (`KeptSurfaceWrite.alert`: this surface's own
 *  Retry ended in this page, or, under the Inbox's hold of a refused one, the hold announces it
 *  here). `retrying` holds its Retry while the kept write is out again (`QueryError`), for a
 *  surface that keeps the note drawn meanwhile. `className` adds the surface's own place in its
 *  layout; every other prop goes on the line itself. */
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
      <RefusableButton look="secondary-compact" onPress={onDiscard} refusal={null}>
        {DISCARD_LABEL}
      </RefusableButton>
    </div>
  );
}

/** A kept write as a control's own hook reads it for the subject it controls (`useAskHandOn`,
 *  `useAskSnooze`, `useInboxDismiss`): what the control says of it (`keptNote`) - not sent, not
 *  confirmed, or Dispatch's refusal of a control's own Retry of it - whether that note is an
 *  `alert` (`KeptSurfaceWrite.alert`), and its Retry and Discard. */
export interface KeptNote {
  readonly alert: boolean;
  readonly discard: () => void;
  readonly note: string;
  readonly retry: () => void;
}

/** `kept` drawn as every kept write is (`KeptWriteNotice`); every other prop goes on the line. */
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
