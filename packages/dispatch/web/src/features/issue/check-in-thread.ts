import { useQuery } from "@tanstack/react-query";

import { issueCheckInQuery } from "../../api/check-ins";
import type { IssueCheckIn } from "../../api/client";
import { buildIssuePath, THREADS_TAB } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-queries";
import { keptConversationSwitch } from "./conversation-switch";

export function useIssueCheckIn(issueKey: string): IssueCheckIn | undefined {
  const read = useQuery({ ...issueCheckInQuery(issueKey), ...EVENT_FRESH });
  return read.data?.check_in ?? undefined;
}

export function checkInThreadPath(issueKey: string, threadId: string, search: string): string {
  const query = new URLSearchParams(keptConversationSwitch(search));
  query.set(THREADS_TAB.name, THREADS_TAB.value);
  return `${buildIssuePath({ key: issueKey, kind: "threads", record: threadId })}?${query}`;
}
