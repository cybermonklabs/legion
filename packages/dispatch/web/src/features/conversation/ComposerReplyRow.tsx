import type { ReactElement } from "react";

export function ComposerReplyRow({
  cancelReply,
  controlClassName,
  footTone,
  replyQuote,
  sending,
  standing,
}: {
  readonly cancelReply: () => void;
  /** Cancel reply's box in place of its own - its height, its corners and the size of its ×:
   *  none, as every host draws it, unless the host draws its controls at another height, as
   *  Threads' boxes draw them by the pointer (`CardReplyLook.controlClassName`). */
  readonly controlClassName?: string;
  readonly footTone: string;
  readonly replyQuote: ReactElement | false;
  readonly sending: boolean;
  readonly standing: boolean;
}): ReactElement | null {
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
          className={
            controlClassName === undefined
              ? `inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg text-lg leading-none refused:cursor-not-allowed refused:opacity-50 md:min-h-8 md:min-w-8 ${footTone}`
              : `${controlClassName} justify-center refused:cursor-not-allowed refused:opacity-50 ${footTone}`
          }
          onClick={cancelReply}
          type="button"
        >
          ×
        </button>
      )}
    </div>
  );
}
