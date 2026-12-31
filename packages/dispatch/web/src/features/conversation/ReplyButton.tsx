import { IconButton } from "@legion/design/ui";
import type { ReactNode } from "react";

export function ReplyButton({
  comment,
  disabled = false,
  onClick,
}: {
  comment?: string;
  disabled?: boolean;
  onClick: () => void;
}): ReactNode {
  return (
    <span className="flex size-11 shrink-0 items-center justify-center md:size-8 any-pointer-coarse:size-[44px] [&>button]:max-h-full [&>button]:max-w-full">
      <IconButton
        data-acts-at-once={undefined}
        data-comment-reply={comment}
        icon="reply"
        label="Reply"
        onClick={onClick}
        pending={disabled}
        tabIndex={disabled ? -1 : undefined}
        title="Reply"
      />
    </span>
  );
}
