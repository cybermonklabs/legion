import type { ReactNode } from "react";

import type { AskText } from "../features/ask-body/ask-text";
import type * as RowTextModule from "../features/dashboard/dashboard-ask-text";

type RowTextEntry = typeof RowTextModule;

let ready: RowTextEntry | undefined;
let loading: Promise<RowTextEntry> | undefined;

/** Both row hosts await this entry before revealing their content. Retain the leaf before the
 *  promise resolves, so their first ask text and later updates render synchronously. */
export function loadRowTextEntry(): Promise<RowTextEntry> {
  loading ??= import("../features/dashboard/dashboard-ask-text").then((entry) => {
    ready = entry;
    return entry;
  });
  return loading;
}

/** The fixed row reading of a primed host. Rendering never starts a load or suspends. */
export function DashboardAskText({ text }: { text: AskText }): ReactNode {
  if (ready === undefined) throw new Error("The host entry has not loaded row text");
  const Text = ready.DashboardAskText;
  return <Text markdown={text.markdown} source={text.source} tabStops tree={text.tree} />;
}
