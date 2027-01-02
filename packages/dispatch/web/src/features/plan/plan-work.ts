import type { IssueTimeline } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";

import { issueTimelineQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { ownDocumentRefs, showsWork } from "../issue-page/timeline/own-documents";

export interface PlanlessWork {
  readonly answered: boolean;
  readonly read: IssueTimeline | undefined;
  readonly works: boolean;
}

export function usePlanlessWork(issue: IssueDetails, enabled: boolean): PlanlessWork {
  const read = useQuery({ ...issueTimelineQuery(issue.key), enabled });
  return {
    answered: read.data !== undefined || read.isError,
    read: read.data,
    works: read.data !== undefined && showsWork(read.data, ownDocumentRefs(issue, undefined)),
  };
}
