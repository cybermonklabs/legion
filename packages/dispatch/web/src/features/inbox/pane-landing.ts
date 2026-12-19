import type { QueryClient } from "@tanstack/react-query";

import type { LandingInboxPage } from "../../api/types";

interface PaneLanding {
  readonly artifact: string;
  readonly item: string;
}

const selections = new WeakMap<QueryClient, PaneLanding>();

/** The selected row answered by the cold Inbox landing, before any reader changes selection. */
export function seedPaneLanding(
  client: QueryClient,
  page: Pick<LandingInboxPage, "inbox" | "opened"> & {
    readonly opened_reads: Pick<
      NonNullable<LandingInboxPage["opened_reads"]>,
      "artifact_id"
    > | null;
  }
): void {
  selections.delete(client);
  if (page.opened == null) return;
  const ask = page.inbox?.find((row) => row.id === page.opened);
  const artifact =
    page.opened_reads?.artifact_id ?? ask?.approval?.artifact_id ?? ask?.anchor?.artifact_id;
  if (artifact == null) return;
  selections.set(client, { artifact, item: page.opened.replace(/^(?:reply|agent):/, "") });
}

/** The same cold selection, for the early pane reader before the page's chunk arrives. */
export function selectedPaneLanding(client: QueryClient): PaneLanding | undefined {
  return selections.get(client);
}

/** Only the row selected by that landing can start its pane without the stepping debounce. */
export function paneLanding(
  client: QueryClient,
  artifact: string,
  item: string
): PaneLanding | undefined {
  const selected = selections.get(client);
  return selected?.artifact === artifact && selected.item === item ? selected : undefined;
}

/** Consume after commit, so StrictMode's render replay cannot consume another mount's selection. */
export function finishPaneLanding(client: QueryClient, selected: PaneLanding | undefined): void {
  if (selected !== undefined && selections.get(client) === selected) selections.delete(client);
}
