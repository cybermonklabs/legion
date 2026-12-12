import type { ComponentProps, ReactElement } from "react";
import { ReplyQuote } from "./ReplyQuote";

export type ComposerQuoteData = false | Omit<ComponentProps<typeof ReplyQuote>, "className">;

export function ComposerReplyRow({
  cancelReply,
  footTone,
  replyQuote,
  sending,
  standing,
}: {
  readonly cancelReply: () => void;
  readonly footTone: string;
  readonly replyQuote: ComposerQuoteData;
  readonly sending: boolean;
  readonly standing: boolean;
}): ReactElement | null {
  if (replyQuote === false) return null;
  return (
    <div className="flex items-center gap-1">
      <ReplyQuote
        agentNames={replyQuote.agentNames}
        author={replyQuote.author}
        block={replyQuote.block}
        className="min-w-0 flex-1"
        deleted={replyQuote.deleted}
        edited={replyQuote.edited}
        excerpt={replyQuote.excerpt}
        excerptTree={replyQuote.excerptTree}
        palette={replyQuote.palette}
        source={replyQuote.source}
        to={replyQuote.to}
      />
      {/* The reply is part of the message's address, fixed once the send is out, so the
          composer's control fieldset holds it with every other draft control. A standing
          box's reply is the box's own address, which nothing ends, so it offers no Cancel
          reply: the control would do nothing there, and the draft stays in the field. */}
      {standing ? null : (
        <button
          aria-disabled={sending || undefined}
          aria-label="Cancel reply"
          className={`inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg text-lg leading-none refused:cursor-not-allowed refused:opacity-50 md:min-h-8 md:min-w-8 ${footTone}`}
          onClick={cancelReply}
          type="button"
        >
          ×
        </button>
      )}
    </div>
  );
}
