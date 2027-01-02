import { handoffQuery } from "../../api/queries";
import type { ItemQuery } from "../../api/withdrawn-items";
import { listRowItemQuery } from "../inbox/inbox-list-pane";
import type { ThreadsRow } from "./handoff-rows";

export function threadsItemQuery(row: ThreadsRow): ItemQuery | undefined {
  return row.kind === "handoff" ? handoffQuery(row.handoff.id) : listRowItemQuery(row);
}
