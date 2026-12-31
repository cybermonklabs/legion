import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { pageInkText } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { authorText } from "./page-text-marks";

export function IssueLine({
  issueKey,
  title,
}: {
  issueKey: string;
  title: string | undefined;
}): ReactNode {
  return (
    <span className="block w-full min-w-0 [overflow-wrap:anywhere]">
      <Link
        className={`dispatch-inline-link mr-1.5 font-semibold underline decoration-page-bullet underline-offset-[3px] ${pageInkText}`}
        to={buildIssuePath({ key: issueKey, kind: "issue" })}
        {...authorText}
      >
        {issueKey}
      </Link>
      {title === undefined || title === "" ? null : <span {...authorText}>{title}</span>}
    </span>
  );
}
