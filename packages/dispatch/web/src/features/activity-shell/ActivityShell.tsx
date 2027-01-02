import type { ReactNode } from "react";

import { NoProjectPicked } from "../../components/ProjectSelect";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { ActivityScopePicker } from "./ActivityScopePicker";
import { useActivityScope } from "./activity-address";

export function ActivityHeader({
  children,
  finishedSince,
}: {
  readonly children: ReactNode;
  readonly finishedSince?: string | undefined;
}): ReactNode {
  const [scope, setScope] = useActivityScope();
  return (
    <header className="flex flex-wrap items-end gap-x-3 gap-y-1">
      <ActivityScopePicker finishedSince={finishedSince} onChange={setScope} scope={scope} />
      {children}
    </header>
  );
}

export function ActivityShell({ children }: { readonly children: ReactNode }): ReactNode {
  const [scope] = useActivityScope();
  useDocumentTitle("Activity · Dispatch");
  return (
    <section aria-label="Activity" className="@container/activity">
      {scope.project === "" ? (
        <>
          <ActivityHeader>
            <h1 className="sr-only">Activity</h1>
          </ActivityHeader>
          <NoProjectPicked />
        </>
      ) : (
        children
      )}
    </section>
  );
}
