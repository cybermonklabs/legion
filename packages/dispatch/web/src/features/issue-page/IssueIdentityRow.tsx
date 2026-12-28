import type { ReactNode } from "react";
import type { IssueDetails } from "../../api/types";
import { CloseIssueIcon, dsGhostControl } from "../../components/design-controls";
import { heldPress } from "../../components/held-press";
import { PinButton } from "../../components/PinButton";

import { pageHeaderControl } from "../../theme/classes";
import { HeaderTree } from "../issue/HeaderTree";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { type IssueAction, IssueActionsMenu } from "./IssueActionsMenu";

export function IssueIdentityRow({
  actions,
  issue,
}: {
  actions: readonly IssueAction[];
  issue: IssueDetails;
}): ReactNode {
  const pin = actions.find((action) => action.id === "pin");
  const status = actions.find((action) => action.id === "close" || action.id === "reopen");
  const menu = actions.filter((action) => action !== pin && action !== status);
  return (
    <div className="flex min-w-0 items-center gap-2">
      <ShellNavigationButton className={pageHeaderControl} />
      <HeaderTree issue={issue} />
      <div className="flex shrink-0 items-center gap-2">
        {pin === undefined ? null : (
          <PinButton
            busy={pin.disabled ? "Saving pin status…" : undefined}
            design
            issueAction
            label={pin.text}
            onClick={pin.run}
            pinned={pin.pressed === true}
          />
        )}
        {status === undefined ? null : (
          <button
            className={dsGhostControl}
            data-issue-action={status.id}
            type="button"
            {...heldPress(status.disabled === true, status.run)}
          >
            {status.id === "close" ? <CloseIssueIcon className="md:hidden" /> : null}
            <span className={status.id === "close" ? "max-md:sr-only" : undefined}>
              {status.text}
            </span>
          </button>
        )}
        <IssueActionsMenu actions={menu} />
      </div>
    </div>
  );
}
