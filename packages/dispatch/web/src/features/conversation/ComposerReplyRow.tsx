import { IconButton } from "@legion/design/ui";
import { type ReactElement, type RefObject, useRef } from "react";

import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import type { MentionFieldHandle } from "./MentionField";

export function ComposerReplyRow({
  cancelReply,
  field,
  replyQuote,
  sending,
  standing,
}: {
  readonly cancelReply: () => void;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly replyQuote: ReactElement | false;
  readonly sending: boolean;
  readonly standing: boolean;
}): ReactElement | null {
  const cancelled = useRef(false);
  const cancelLeft = useFocusHandOff(() => field.current?.textarea(), cancelled);
  if (replyQuote === false) return null;
  return (
    <div
      className={`flex items-center gap-1 ${standing ? "" : "any-pointer-coarse:min-h-11 xl:any-pointer-coarse:gap-3"}`}
    >
      {replyQuote}
      {}
      {standing ? null : (
        <IconButton
          icon="close"
          label="Cancel reply"
          onClick={() => {
            cancelled.current = true;
            cancelReply();
          }}
          pending={sending}
          ref={cancelLeft}
        />
      )}
    </div>
  );
}
