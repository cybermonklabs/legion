import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { surfaceBg } from "../../../theme/shell-classes";

export interface NewReplyModel {
  readonly bring: () => void;
  readonly lift: number;
}

const GAP_PX = 8;

export function NewReply({ reply }: { readonly reply: NewReplyModel | undefined }): ReactNode {
  if (reply === undefined) return null;
  return (
    <div
      className="pointer-events-none absolute inset-x-0 flex justify-center"
      style={{ bottom: reply.lift + GAP_PX }}
    >
      <div className={`pointer-events-auto rounded-md shadow-md ${surfaceBg}`} data-new-reply="">
        <Button aria-label="New reply" onClick={reply.bring} variant="secondary-compact">
          ↓ New reply
        </Button>
      </div>
    </div>
  );
}
