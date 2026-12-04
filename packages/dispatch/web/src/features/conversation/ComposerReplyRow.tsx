import type { ReactNode } from "react";

export function ComposerReplyRow({
  cancelReply,
  replyQuote,
  sending,
  standing,
  textMutedOnSurfaceMuted,
}: {
  readonly cancelReply: () => void;
  readonly replyQuote: ReactNode;
  readonly sending: boolean;
  readonly standing: boolean;
  readonly textMutedOnSurfaceMuted: string;
}): ReactNode {
  if (!replyQuote) return null;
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
          className={`inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg text-lg leading-none refused:cursor-not-allowed refused:opacity-50 md:min-h-8 md:min-w-8 ${textMutedOnSurfaceMuted}`}
          onClick={cancelReply}
          type="button"
        >
          ×
        </button>
      )}
    </div>
  );
}
