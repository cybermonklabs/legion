import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { pageHeaderControl } from "../../theme/classes";
import { linkHoverText, pageInkText, pageQuietText } from "../../theme/shell-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { ShellNavigationButton, ShellSearchButton } from "../shell/shell-navigation";
import { type IssueAction, IssueActionsMenu } from "./IssueActionsMenu";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export function IssueIdentityRow({
  actions,
  issueKey,
  parent,
  project,
}: {
  actions: readonly IssueAction[];
  issueKey: string;
  parent: string | null;
  project: string;
}): ReactNode {
  const details = useMarginDrawer();
  return (
    <div
      // biome-ignore lint/plugin: main's 10 px between the header's controls, cut to 6 px below sm so that they do not cover each other at 320 px
      className="flex min-h-[22px] min-w-0 flex-nowrap items-center gap-x-1.5 sm:gap-x-2.5"
    >
      <ShellNavigationButton className={pageHeaderControl} />
      <ShellSearchButton className={pageHeaderControl} />
      <div
        // biome-ignore lint/plugin: main's existing spacing, which this header keeps
        className={`flex min-w-0 flex-nowrap items-center gap-1.5 overflow-hidden text-xs leading-[18px] font-medium ${pageQuietText}`}
      >
        <span className="hidden min-w-0 truncate md:inline" {...authorText}>
          {project}
        </span>
        <span aria-hidden="true" className="hidden shrink-0 md:inline" {...pageChrome}>
          ›
        </span>
        {parent === null ? null : (
          <span className="hidden min-w-0 md:contents">
            {}
            <Link
              className={`min-w-0 max-w-24 truncate underline underline-offset-2 ${linkHoverText}`}
              to={buildIssuePath({ key: parent, kind: "issue" })}
              {...authorText}
            >
              {parent}
            </Link>
            <span aria-hidden="true" className="shrink-0" {...pageChrome}>
              ›
            </span>
          </span>
        )}
        <span className={`shrink-0 font-semibold ${pageInkText}`} {...authorText}>
          {issueKey}
        </span>
        {}
        <CopyRefButton
          className="size-6 min-h-6! min-w-6!"
          primary={{ label: `issue key ${issueKey}`, value: issueKey }}
          route={{ key: issueKey, kind: "issue" }}
        />
      </div>
      <IssueActionsMenu actions={actions} />
      <span className="flex-1" />
      {details === undefined ? null : (
        <button
          aria-expanded={details.open}
          className={`shrink-0 ${pageHeaderControl}`}
          data-dd-action-name="Issue details"
          data-testid="issue-details-control"
          {...{ [DETAILS_ATTRIBUTE]: "" }}
          onClick={() => {
            const opening = !details.open;
            if (opening) details.page?.leaveFocusOnNextOpen();
            details.setOpen(opening, "reader");
          }}
          onMouseDown={(event) => event.preventDefault()}
          type="button"
          {...pageChrome}
        >
          {CONTROL_LABELS.details}
        </button>
      )}
    </div>
  );
}
