import type { ReactNode } from "react";

import { linkHoverText, linkText } from "../../theme/shell-classes";

export function ReplyButton({
  className = "",
  comment,
  disabled = false,
  onClick,
}: {
  className?: string;
  comment?: string;
  disabled?: boolean;
  onClick: () => void;
}): ReactNode {
  return (
    <button
      aria-label="Reply"
      className={`inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg disabled:cursor-not-allowed disabled:opacity-50 md:min-h-8 md:min-w-8 ${linkText} ${linkHoverText} ${className}`}
      data-comment-reply={comment}
      disabled={disabled}
      onClick={onClick}
      title="Reply"
      type="button"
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
    </button>
  );
}
