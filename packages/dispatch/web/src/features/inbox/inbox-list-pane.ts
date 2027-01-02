import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { agentMessageThreadQuery, askThreadQuery } from "../../api/queries";
import type { ItemQuery } from "../../api/withdrawn-items";
import type { ListAddress, ListPaneState, RowFacts } from "../../components/list-pane/ListPane";
import { pickEntry } from "../../components/list-pane/pane-selection";
import type { useAddressNavigate } from "../../lib/page-address";
import { commentQuery, messageQuery } from "../refs/reference-target";
import type { InboxEntryState } from "./entry-state";
import { buildInboxPath, type InboxRoute } from "./inbox-route";
import type { InboxListRow } from "./list-row";

export type InboxListPane = ListPaneState<InboxListRow>;

export function inboxAddress(
  filter: InboxRoute,
  viewer: string | undefined,
  entry: InboxEntryState,
  navigate: ReturnType<typeof useAddressNavigate>
): ListAddress {
  return {
    automatic: entry.inboxDefaultPick === true,
    item: filter.item,
    overList: entry.inboxOverList === true,
    write: (id, how) => {
      const written: InboxEntryState =
        how === "push"
          ? { inboxOverList: true }
          : id === undefined
            ? {}
            : pickEntry(how === "column-default", viewer, entry.inboxOverList);
      if (
        id === filter.item &&
        written.inboxDefaultPick === entry.inboxDefaultPick &&
        written.inboxDefaultPickFor === entry.inboxDefaultPickFor &&
        written.inboxOverList === entry.inboxOverList
      ) {
        return;
      }
      if (entry.inboxRememberedFor !== undefined)
        written.inboxRememberedFor = entry.inboxRememberedFor;
      if (entry.inboxRememberedFields !== undefined) {
        written.inboxRememberedFields = entry.inboxRememberedFields;
      }
      navigate(buildInboxPath({ ...filter, item: id }), {
        replace: how !== "push",
        state: Object.keys(written).length === 0 ? undefined : written,
      });
    },
  };
}

export function inboxRowFacts(row: InboxListRow): RowFacts {
  const answers = row.kind === "ask" && row.ask.kind !== "approval";
  return {
    answers,
    copyOpens: row.kind === "ask",
    options: answers ? (row.ask.options?.length ?? 0) : 0,
    replies: row.kind === "thread",
  };
}

export function listRowItemQuery(
  row: InboxListRow,
  issueKey: string | undefined
): ItemQuery | undefined {
  if (row.kind === "ask") return askThreadQuery(row.ask.id);
  if (row.kind === "answered") return askThreadQuery(row.answered.id);
  const thread = inboxThreadRow(row.thread);
  if (thread.kind === "agent") return agentMessageThreadQuery(thread.session.id, thread.thread_id);
  if (thread.kind === "ask") return askThreadQuery(thread.thread_id);
  if (thread.kind === "comment") return commentQuery(thread.thread_id);
  if (thread.kind !== "message") return undefined;
  const key = issueKey ?? thread.issue?.key;
  return key === undefined ? undefined : messageQuery(key, thread.thread_id);
}
