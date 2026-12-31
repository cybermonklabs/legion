import { PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";
import type { IssueDetails } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { PinButton } from "../../components/PinButton";
import { textSecondaryHoverToPrimary } from "../../theme/classes";
import { secondaryButtonDisabledText } from "../../theme/shell-classes";

import { HeaderTree } from "../issue/HeaderTree";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { type IssueAction, IssueActionsMenu } from "./IssueActionsMenu";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

/** Shows navigation, the issue tree, Pin, Close or Reopen, and the actions menu in that order. */
export function IssueIdentityRow({
  actions,
  isClosed,
  issue,
  onPin,
  pendingStatus,
  pinPending,
  pinned,
  requestStatus,
  statusBusy,
}: {
  actions: readonly IssueAction[];
  isClosed: boolean;
  issue: IssueDetails;
  onPin: () => void;
  pendingStatus: string | undefined;
  pinPending: boolean;
  pinned: boolean;
  requestStatus: (next: "backlog" | "done") => void;
  statusBusy: boolean;
}): ReactNode {
  const status = isClosed ? "backlog" : "done";
  const label = isClosed ? CONTROL_LABELS.reopen_into_backlog : CONTROL_LABELS.close_issue;
  const pendingLabel = isClosed ? ANSWER_LINES.saving_reopen : ANSWER_LINES.saving_close;
  const statusLabel = pendingStatus === status ? pendingLabel : label;

  return (
    <div className="flex min-w-0 items-center gap-2 [&>button:first-child]:size-7 pointer-coarse:[&>button:first-child]:size-9">
      <PaletteScope name="page">
        <ShellNavigationButton variant="ghost" />
      </PaletteScope>
      <HeaderTree issue={issue} />
      <PinButton
        busy={pinPending ? ANSWER_LINES.saving_field : undefined}
        className="ds-control min-h-7! min-w-7! pointer-coarse:min-h-9! pointer-coarse:min-w-9!"
        label={pinned ? CONTROL_LABELS.unpin_issue : CONTROL_LABELS.pin_issue}
        onClick={onPin}
        pinned={pinned}
        quiet
      />
      <button
        aria-label={statusLabel}
        className={`ds-control flex h-7 shrink-0 items-center justify-center rounded-md px-2 text-sm font-medium max-md:w-9 pointer-coarse:h-9 ${textSecondaryHoverToPrimary} ${secondaryButtonDisabledText}`}
        key={status}
        type="button"
        {...heldPress(statusBusy, () => requestStatus(status))}
      >
        <span aria-hidden="true" className="md:hidden">
          {isClosed ? "↶" : "✓"}
        </span>
        <span className="max-md:sr-only">{statusLabel}</span>
      </button>
      <IssueActionsMenu actions={actions} issueKey={issue.key} />
    </div>
  );
}
