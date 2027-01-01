import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { surfaceBg } from "../../../theme/shell-classes";

export function NewReply({ onClick }: { readonly onClick: (() => void) | undefined }): ReactNode {
  if (onClick === undefined) return null;
  return (
    <div className="pointer-events-none absolute inset-x-0 bottom-2 flex justify-center">
      <div className={`pointer-events-auto rounded-md shadow-md ${surfaceBg}`} data-new-reply="">
        <Button aria-label="New reply" onClick={onClick} variant="secondary-compact">
          ↓ New reply
        </Button>
      </div>
    </div>
  );
}
