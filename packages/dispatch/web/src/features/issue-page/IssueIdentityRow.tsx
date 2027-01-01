import { CONTROL_CLEARANCE, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { useMediaQuery } from "../shell/useDialog";
import { DetailsControl } from "./DetailsControl";
import { HeaderPath } from "./HeaderPath";
import type { HeaderAncestor } from "./header-ancestors";
import { type IssueAction, IssueActionsMenu } from "./IssueActionsMenu";
import { DETAILS_IN_VIEW_ROW_QUERY } from "./identity-block";
import { authorText, pageChrome } from "./page-structure";

export const SCROLLED_TITLE_ATTRIBUTE = "data-scrolled-title";

export function IssueIdentityRow({
  children: acts,
  actions,
  ancestors,
  issueKey,
  note,
  project,
  title,
  titleGone,
}: {
  readonly children?: ReactNode;
  readonly actions: readonly IssueAction[];
  readonly ancestors: readonly HeaderAncestor[];
  readonly issueKey: string;
  readonly note: string | null;
  readonly project: string;
  readonly title: string;
  readonly titleGone: boolean;
}): ReactNode {
  const detailsInViewRow = useMediaQuery(DETAILS_IN_VIEW_ROW_QUERY);
  return (
    <div
      className={`flex min-w-0 items-center gap-x-2 gap-y-1 any-pointer-coarse:max-[761px]:pt-1 any-pointer-coarse:max-[761px]:pb-2 ${CONTROL_CLEARANCE}`}
      data-testid="issue-identity"
    >
      <PaletteScope name="page">
        <ShellNavigationButton variant="ghost" />
      </PaletteScope>
      <div className="grid min-w-0 flex-1 items-center">
        <div
          aria-hidden={titleGone || undefined}
          className={`[grid-area:1/1] min-w-0 ${titleGone ? "invisible" : ""}`}
          inert={titleGone}
        >
          <HeaderPath ancestors={ancestors} issueKey={issueKey} project={project} />
        </div>
        <p
          aria-hidden={titleGone ? undefined : true}
          className={`[grid-area:1/1] flex min-w-0 items-baseline gap-2 text-sm ${titleGone ? "" : "invisible"}`}
          inert={!titleGone}
          {...{ [SCROLLED_TITLE_ATTRIBUTE]: titleGone ? "shown" : "hidden" }}
        >
          <span className={`shrink-0 text-xs font-semibold ${pageQuietText}`} {...authorText}>
            {issueKey}
          </span>
          <span className={`min-w-0 truncate font-semibold ${pageInkText}`} {...authorText}>
            {title}
          </span>
        </p>
      </div>
      {acts}
      {detailsInViewRow ? null : <DetailsControl variant="quiet" />}
      <IssueActionsMenu actions={actions} />
      <span
        aria-live="polite"
        className={`shrink-0 text-xs empty:hidden ${pageMutedText}`}
        {...pageChrome}
      >
        {note}
      </span>
    </div>
  );
}
