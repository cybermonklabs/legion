import type { ReactNode } from "react";

import type * as DashboardModule from "../features/dashboard/DashboardTab";
import type { DashboardTabProps } from "../features/dashboard/DashboardTab";
import { loadRowTextEntry } from "./row-text-entry";

type DashboardEntry = typeof DashboardModule;

let ready: DashboardEntry | undefined;
let loading: Promise<DashboardEntry> | undefined;

/** Retains the tab after its own module and row reading are ready, so the host's first reveal
 *  and later ask updates draw their text and controls together. */
export function loadDashboardEntry(): Promise<DashboardEntry> {
  loading ??= Promise.all([import("../features/dashboard/DashboardTab"), loadRowTextEntry()]).then(
    ([entry]) => {
      ready = entry;
      return entry;
    }
  );
  return loading;
}

function dashboardEntry(): DashboardEntry {
  if (ready === undefined) throw loadDashboardEntry();
  return ready;
}

/** The whole tab uses its host's entry-loading boundary, not an ask-text boundary. */
export function DashboardTab(props: DashboardTabProps): ReactNode {
  const Tab = dashboardEntry().default;
  return <Tab {...props} />;
}
