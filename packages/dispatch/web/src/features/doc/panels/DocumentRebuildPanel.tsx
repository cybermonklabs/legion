import type { ReactNode } from "react";

import { useTooltips } from "../../../components/tooltips";
import {
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../../theme/shell-classes";
import { SendStoppedError, stoppedWriteNote } from "../../writes/keyed-write";
import { CONTROL_ON_PAGE, failedTextClass } from "./panel-classes";

export function DocumentRebuildPanel({
  artifactName,
  error,
  isError = false,
  isPending = false,
  message,
  onRebuild,
}: {
  artifactName: string;
  error?: unknown;
  isError?: boolean;
  isPending?: boolean;
  message: string;
  onRebuild(): void;
}): ReactNode {
  const tooltips = useTooltips();
  const failedText = failedTextClass(tooltips);
  return (
    <div className="space-y-3" role="alert">
      <p className={failedText}>{message}</p>
      <p>
        Rebuilding discards the unreadable document history and restores its latest saved version.
      </p>
      <button
        // Inside `NoTooltips` the button keeps its focus while it rebuilds: it is
        // `aria-disabled` then, in place of `disabled`, and a press does nothing. Outside it
        // is `disabled` while it rebuilds.
        aria-disabled={(!tooltips && isPending) || undefined}
        className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${tooltips ? `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}` : CONTROL_ON_PAGE}`}
        disabled={tooltips && isPending}
        onClick={() => {
          if (isPending) return;
          if (
            window.confirm(
              "Rebuild this document from its latest version? This discards its unreadable history."
            )
          ) {
            onRebuild();
          }
        }}
        type="button"
      >
        {isPending ? "Rebuilding…" : "Rebuild from the latest version"}
      </button>
      {isError ? (
        <p className={failedText}>
          {/* A rebuild the reader stopped may have been made, and the button above is a
              press of its own, under a key of its own. */}
          {error instanceof SendStoppedError
            ? stoppedWriteNote(`the rebuild of ${artifactName}`, "made", {
                anew: "Rebuilding again sends a new rebuild.",
              })
            : error instanceof Error
              ? error.message
              : "Could not rebuild this document."}
        </p>
      ) : null}
    </div>
  );
}
