import { Button, Tooltip } from "@legion/design";
import type { ReactNode } from "react";

/** Reply stays unavailable while the composer it addresses is sending. */
export function ReplyButton({
  className = "",
  disabled = false,
  onClick,
}: {
  className?: string;
  disabled?: boolean;
  onClick: () => void;
}): ReactNode {
  return (
    <Tooltip content="Reply">
      <Button
        aria-label="Reply"
        className={`shrink-0 ${className}`}
        disabled={disabled}
        iconOnly
        onClick={onClick}
        variant="ghost"
      >
        <svg aria-hidden="true" className="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
          <path
            d="M8 5 3.5 9.5 8 14M4 9.5h7.5a4.5 4.5 0 0 1 4.5 4.5V16"
            stroke="currentColor"
            strokeLinecap="round"
            strokeLinejoin="round"
            strokeWidth="1.5"
          />
        </svg>
      </Button>
    </Tooltip>
  );
}
