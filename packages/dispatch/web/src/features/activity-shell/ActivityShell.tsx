import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { exactTimeLabel } from "../../components/list/age";
import { PageHeader } from "../../components/PageHeader";
import { NoProjectPicked } from "../../components/ProjectSelect";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { ActivityScopePicker } from "./ActivityScopePicker";
import { type ActivityWindow, activityAddress, useActivityScope } from "./activity-address";
import { ACTIVITY_VIEWS } from "./activity-views";

export function ActivityWindowWords({ window }: { readonly window: ActivityWindow }): ReactNode {
  return (
    <p className={`text-sm ${textSecondaryOnCanvas}`}>
      Window <time dateTime={window.from}>{exactTimeLabel(new Date(window.from))}</time> to{" "}
      <time dateTime={window.to}>{exactTimeLabel(new Date(window.to))}</time>
    </p>
  );
}

export function ActivityShell({
  children,
  view,
}: {
  readonly children: ReactNode;
  readonly view: string;
}): ReactNode {
  const [scope, setScope] = useActivityScope();
  useDocumentTitle("Activity · Dispatch");
  return (
    <section aria-label="Activity">
      <PageHeader title="Activity">
        <p className={`mt-1 text-sm ${textMutedOnCanvas}`}>
          Where the work of a project stands in a window of at most 7 days.
        </p>
        <div className="mt-3 flex flex-wrap items-end gap-4">
          <ActivityScopePicker onChange={setScope} scope={scope} />
          <ActivityWindowWords window={scope.window} />
        </div>
      </PageHeader>
      <nav aria-label="Activity views" className="mb-4 flex flex-wrap gap-4 text-sm">
        {ACTIVITY_VIEWS.map((one) => (
          <Link
            aria-current={one.name === view ? "page" : undefined}
            className={`min-h-11 py-2 ${linkText} ${linkHoverText} aria-[current=page]:font-semibold`}
            key={one.name}
            to={activityAddress(one.path, scope)}
          >
            {one.label}
          </Link>
        ))}
      </nav>
      {scope.project === "" ? <NoProjectPicked /> : children}
    </section>
  );
}
