import type { MouseEvent } from "react";
import { createPortal } from "react-dom";
import { CopyResult, useCopy } from "./copy";
import { IconButton } from "./IconButton";

export interface CopyButtonProps {
  readonly className?: string;
  readonly copiedMark?: boolean;
  readonly failureIn?: Element | null;
  readonly label: string;
  readonly text: string | ((event: MouseEvent<HTMLElement>) => string);
}

export function CopyButton({
  className = "",
  copiedMark = false,
  failureIn,
  label,
  text,
}: CopyButtonProps) {
  const { copy, failedText, status } = useCopy();
  const marked = copiedMark && status === "copied";
  const host = status === "failed" ? (failureIn ?? null) : null;
  const note = (
    <CopyResult
      className={host === null ? "ml-1" : ""}
      failedText={failedText}
      marked={copiedMark}
      status={status}
    />
  );
  return (
    <>
      <span
        className={`inline-flex shrink-0 items-center justify-center *:max-h-full *:max-w-full ${className}`}
      >
        <IconButton
          data-copy-mark={marked ? "" : undefined}
          icon={marked ? "check" : "copy"}
          label={label}
          onClick={(event) =>
            copy(typeof text === "string" ? text : text(event), event.currentTarget)
          }
          pending={status === "pending"}
          title={label}
        />
      </span>
      {host === null ? note : createPortal(note, host)}
    </>
  );
}
