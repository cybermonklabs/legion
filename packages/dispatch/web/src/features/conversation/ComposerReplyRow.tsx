import { type ReactElement, type RefObject, useRef } from "react";

import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import type { MentionFieldHandle } from "./MentionField";

export function ComposerReplyRow({
  cancelReply,
  children,
  field,
  footTone,
  sending,
  standing,
}: {
  readonly cancelReply: () => void;
  readonly children: ReactElement | false;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly footTone: string;
  readonly sending: boolean;
  readonly standing: boolean;
}): ReactElement | null {
  const cancelled = useRef(false);
  const cancelLeft = useFocusHandOff(() => field.current?.textarea(), cancelled);
  if (children === false) return null;
  return (
    <div className="flex items-center gap-1">
      {children}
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
