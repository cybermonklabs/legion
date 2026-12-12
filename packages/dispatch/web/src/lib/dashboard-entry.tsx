import type { ReactNode } from "react";

import type { AskText } from "../features/ask-body/ask-text";
import type * as DashboardModule from "../features/dashboard/DashboardTab";
import type { DashboardTabProps } from "../features/dashboard/DashboardTab";

type DashboardEntry = typeof DashboardModule;

let ready: DashboardEntry | undefined;
let loading: Promise<DashboardEntry> | undefined;

/** The one Dashboard entry load, shared by the tab and row-reading text. The module is retained
 *  before the load answers, so a ready tab's first ask text and later updates never suspend. */
export function loadDashboardEntry(): Promise<DashboardEntry> {
  loading ??= import("../features/dashboard/DashboardTab").then((entry) => {
    ready = entry;
    return entry;
  });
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

/** A fixed, data-only row reading. Its caller keeps any cold load local to the text. */
export function DashboardAskText({ text }: { text: AskText }): ReactNode {
  const Text = dashboardEntry().DashboardAskText;
  return <Text markdown={text.markdown} source={text.source} tabStops tree={text.tree} />;
}
