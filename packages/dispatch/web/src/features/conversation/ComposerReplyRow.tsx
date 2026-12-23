import { type ReactElement, type RefObject, useRef } from "react";

import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import type { MentionFieldHandle } from "./MentionField";

export function ComposerReplyRow({
  cancelReply,
  field,
  footTone,
  replyQuote,
  sending,
  standing,
}: {
  readonly cancelReply: () => void;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly footTone: string;
  readonly replyQuote: ReactElement | false;
  readonly sending: boolean;
  readonly standing: boolean;
}): ReactElement | null {
  const cancelled = useRef(false);
  const cancelLeft = useFocusHandOff(() => field.current?.textarea(), cancelled);
  if (replyQuote === false) return null;
  return (
    <div className="flex items-center gap-1">
      {replyQuote}
      {}
      {standing ? null : (
        <button
          aria-disabled={sending || undefined}
          aria-label="Cancel reply"
          className={`inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg text-lg leading-none refused:cursor-not-allowed refused:opacity-50 md:min-h-8 md:min-w-8 ${footTone}`}
          onClick={() => {
            cancelled.current = true;
            cancelReply();
          }}
          ref={cancelLeft}
          type="button"
        >
          ×
        </button>
      )}
    </div>
  );
}
