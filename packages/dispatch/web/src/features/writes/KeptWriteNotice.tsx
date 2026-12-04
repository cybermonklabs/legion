import type { ComponentPropsWithoutRef, ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { DISCARD_LABEL } from "./write-words";

/** A kept write a surface draws from the store (`KeyedWriteResult.kept`), as every surface draws
 *  it: what the surface says of it (`keptNote`), with Retry where the surface offers one, and
 *  Discard, on one line that wraps. Drawn as plain text (no `alert` or `status` role) by default,
 *  and as `role="alert"` only when `alert` is `true` (this surface's own Retry ended in this page).
 *  `className` adds the surface's own place in its layout; every other prop goes on the line itself. */
export function KeptWriteNotice({
  alert = false,
  className,
  message,
  onDiscard,
  onRetry,
  ...line
}: Omit<ComponentPropsWithoutRef<"div">, "children"> & {
  readonly alert?: boolean;
  readonly message: string;
  readonly onDiscard: () => void;
  readonly onRetry?: () => void;
}): ReactNode {
  return (
    <div
      className={`${className === undefined ? "" : `${className} `}flex flex-wrap items-center gap-3`}
      {...line}
    >
      <QueryError alert={alert} message={message} onRetry={onRetry} />
      <RefusableButton look="secondary-compact" onPress={onDiscard} refusal={null}>
        {DISCARD_LABEL}
      </RefusableButton>
    </div>
  );
}
