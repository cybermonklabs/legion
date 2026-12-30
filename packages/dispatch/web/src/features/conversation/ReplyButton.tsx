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
    <span className="flex size-11 shrink-0 items-center justify-center max-sm:any-pointer-coarse:w-auto md:size-8 md:any-pointer-coarse:size-11">
      <IconButton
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
