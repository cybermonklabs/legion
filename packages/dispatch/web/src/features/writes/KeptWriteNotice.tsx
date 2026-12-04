import type { ComponentPropsWithoutRef, ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { DISCARD_LABEL } from "./write-words";

/** A write a surface took up after it ended without Dispatch's verdict (`KeyedWriteResult.kept`),
 *  as every surface draws it: what the surface says of it (`keptNote`), with Retry where the
 *  surface offers one, and Discard, on one line that wraps. `className` adds the surface's own
 *  place in its layout; every other prop goes on the line itself. */
export function KeptWriteNotice({
  className,
  message,
  onDiscard,
  onRetry,
  ...line
}: Omit<ComponentPropsWithoutRef<"div">, "children"> & {
  readonly message: string;
  readonly onDiscard: () => void;
  readonly onRetry?: () => void;
}): ReactNode {
  return (
    <div
      className={`${className === undefined ? "" : `${className} `}flex flex-wrap items-center gap-3`}
      {...line}
    >
      <QueryError message={message} onRetry={onRetry} />
      <RefusableButton look="secondary-compact" onPress={onDiscard} refusal={null}>
        {DISCARD_LABEL}
      </RefusableButton>
    </div>
  );
}
