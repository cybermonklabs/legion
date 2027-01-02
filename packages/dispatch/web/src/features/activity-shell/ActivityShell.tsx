import type { ReactNode } from "react";

import { NoProjectPicked } from "../../components/ProjectSelect";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { ActivityScopePicker } from "./ActivityScopePicker";
import { useActivityScope } from "./activity-address";

export function ActivityShell({
  children,
  head,
}: {
  readonly children: ReactNode;
  readonly head?: ReactNode;
}): ReactNode {
  const [scope, setScope] = useActivityScope();
  useDocumentTitle("Activity · Dispatch");
  const picked = scope.project !== "";
  return (
    <section aria-label="Activity" className="@container/activity">
      <header className="flex flex-wrap items-end gap-x-3 gap-y-1">
        <ActivityScopePicker onChange={setScope} scope={scope} />
        {picked ? head : <h1 className="sr-only">Activity</h1>}
      </header>
      {picked ? children : <NoProjectPicked />}
    </section>
  );
}
