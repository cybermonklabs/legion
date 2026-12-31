import { CONTROL_CLEARANCE, CONTROL_TARGET, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { linkHoverText, pageInkText, pageQuietText } from "../../theme/shell-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { useMediaQuery } from "../shell/useDialog";
import { DetailsControl } from "./DetailsControl";
import { type IssueAction, IssueActionsMenu } from "./IssueActionsMenu";
import { DETAILS_IN_VIEW_ROW_QUERY } from "./identity-block";
import { authorText, pageChrome } from "./page-structure";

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
  const detailsInViewRow = useMediaQuery(DETAILS_IN_VIEW_ROW_QUERY);
  return (
    <div
      // biome-ignore lint/plugin/literal-style: 10 px over and under a button of 24 px make its press area of 44 px, and the header has a limit of height
      className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 any-pointer-coarse:max-[761px]:pt-0.5 any-pointer-coarse:max-[761px]:pb-2.5 any-pointer-coarse:min-[761px]:pt-1 ${CONTROL_CLEARANCE}`}
    >
      <PaletteScope name="page">
        <ShellNavigationButton variant="secondary-small" />
      </PaletteScope>
      <div
        className={`flex max-w-fit min-w-0 grow basis-36 flex-wrap items-center gap-1 text-xs font-medium any-pointer-coarse:mr-2 ${CONTROL_CLEARANCE} ${pageQuietText}`}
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
              className={`${CONTROL_TARGET} min-w-0 underline underline-offset-2 [overflow-wrap:anywhere] ${linkHoverText}`}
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
          className={`${CONTROL_TARGET} size-6 min-h-6! min-w-6!`}
          primary={{ label: `issue key ${issueKey}`, value: issueKey }}
          route={{ key: issueKey, kind: "issue" }}
        />
      </div>
      <IssueActionsMenu actions={actions} />
      {detailsInViewRow ? null : (
        <span className="ml-auto inline-flex">
          <DetailsControl variant="secondary-small" />
        </span>
      )}
    </div>
  );
}
