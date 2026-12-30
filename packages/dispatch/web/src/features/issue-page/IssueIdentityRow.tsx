import { PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { pageHeaderControl } from "../../theme/classes";
import { linkHoverText, pageInkText, pageQuietText } from "../../theme/shell-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { ShellNavigationButton, ShellSearchButton } from "../shell/shell-navigation";
import { type IssueAction, IssueActionsMenu } from "./IssueActionsMenu";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { PageButton } from "./PageButton";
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
      // biome-ignore lint/plugin: main's 10 px between the header's controls from md up; below md the row wraps, 6 px between controls and 4 px between lines, so that they fit at 320 px
      className="flex min-h-[22px] min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 md:flex-nowrap md:gap-x-2.5"
    >
      <PaletteScope name="page">
        <ShellNavigationButton variant="secondary-small" />
      </PaletteScope>
      <ShellSearchButton className={pageHeaderControl} />
      <div
        // biome-ignore lint/plugin: main's existing spacing, which this header keeps
        className={`flex min-w-0 flex-wrap items-center gap-1.5 text-xs leading-[18px] font-medium md:flex-nowrap md:overflow-hidden ${pageQuietText}`}
      >
        <span className="min-w-0 [overflow-wrap:anywhere]" {...authorText}>
          {project}
        </span>
        <span aria-hidden="true" className="shrink-0" {...pageChrome}>
          ›
        </span>
        {parent === null ? null : (
          <>
            {}
            <Link
              className={`min-w-0 underline underline-offset-2 [overflow-wrap:anywhere] ${linkHoverText}`}
              to={buildIssuePath({ key: parent, kind: "issue" })}
              {...authorText}
            >
              {parent}
            </Link>
            <span aria-hidden="true" className="shrink-0" {...pageChrome}>
              ›
            </span>
          </>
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
        <PageButton
          aria-expanded={details.open}
          data-dd-action-name="Issue details"
          data-testid="issue-details-control"
          {...{ [DETAILS_ATTRIBUTE]: "" }}
          onClick={() => {
            const opening = !details.open;
            if (opening) details.page?.leaveFocusOnNextOpen();
            details.setOpen(opening, "reader");
          }}
          onMouseDown={(event) => event.preventDefault()}
        >
          {CONTROL_LABELS.details}
        </PageButton>
      )}
    </div>
  );
}
