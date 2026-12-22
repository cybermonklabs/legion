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
  /** The composer's field, which keeps the draft once the reply ends. */
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly footTone: string;
  readonly replyQuote: ReactElement | false;
  readonly sending: boolean;
  readonly standing: boolean;
}): ReactElement | null {
  // The reader's own Cancel reply takes this line away under a composer that stays, so the focus
  // goes to its field. A host that takes the whole composer away gives the focus back itself.
  const cancelled = useRef(false);
  const cancelLeft = useFocusHandOff(() => field.current?.textarea(), cancelled);
  if (replyQuote === false) return null;
  return (
    <div className="flex items-center gap-1">
      {replyQuote}
      {/* The reply is part of the message's address, fixed once the send is out, so the
          composer's control fieldset holds it with every other draft control. A standing
          box's reply is the box's own address, which nothing ends, so it offers no Cancel
          reply: the control would do nothing there, and the draft stays in the field. */}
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
