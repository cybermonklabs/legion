import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueAsksQuery } from "../../api/queries";
import { useIssueReadMark } from "../threads/use-issue-read-mark";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

export function IssueReadMark({ issueKey }: { issueKey: string }): ReactNode {
  const asks = useQuery({ ...issueAsksQuery(issueKey), refetchOnMount: false });
  const comments = useQuery({ ...issueCommentsQuery(issueKey), refetchOnMount: false });
  const messages = useQuery({ ...issueMessagesQuery(issueKey), refetchOnMount: false });
  const register = useIssueReadMark(
    issueKey,
    asks.data !== undefined && comments.data !== undefined && messages.data !== undefined
  );
  return <div aria-hidden="true" className="h-px" data-outline-end="" ref={register} />;
}
