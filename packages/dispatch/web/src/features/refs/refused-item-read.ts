import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { api } from "../../api/client";
import {
  agentMessagesQuery,
  agentMessageThreadQuery,
  askThreadQuery,
  issueQuery,
  projectArchitectureSourcesQuery,
} from "../../api/queries";
import {
  agentArtifactQuery,
  architectureQuery,
  askQuery,
  commentQuery,
  documentSummaryQuery,
  issueSummaryQuery,
  messageQuery,
} from "./reference-target";

const once = { retry: false, staleTime: 0 } as const;

export function readRefusedItem(client: QueryClient, key: QueryKey): Promise<unknown> | undefined {
  const [kind, id, part, record, reply] = key;
  if (typeof id !== "string") return;
  const fetch = (queryFn: () => Promise<unknown>) =>
    client.fetchQuery({ queryKey: key, queryFn, ...once });
  switch (kind) {
    case "ask":
      return client.fetchQuery({ ...askQuery(id), ...once });
    case "ask-thread":
      return client.fetchQuery({ ...askThreadQuery(id), ...once });
    case "comment":
      return client.fetchQuery({ ...commentQuery(id), ...once });
    case "issue":
      return client.fetchQuery({ ...issueQuery(id, part === "full"), ...once });
    case "issue-summary":
      return client.fetchQuery({ ...issueSummaryQuery(id), ...once });
    case "issue-message":
      if (part === "thread" && typeof record === "string")
        return fetch(() => api.getMessageThread(record));
      if (typeof part === "string")
        return client.fetchQuery({ ...messageQuery(id, part), ...once });
      return;
    case "artifact":
      return fetch(() => api.getArtifact(id));
    case "artifacts":
      if (typeof part === "string") return fetch(() => api.getIssueArtifact(id, part));
      return;
    case "artifact-ref": {
      const [project, slug, ...tail] = id.split("/");
      if (project && slug && tail.length === 0)
        return fetch(() => api.getProjectArtifact(project, slug));
      return;
    }
    case "doc-summary":
      if (typeof part === "string")
        return client.fetchQuery({ ...documentSummaryQuery(id, part), ...once });
      return;
    case "agent-artifacts":
      if (typeof part === "string")
        return client.fetchQuery({ ...agentArtifactQuery(id, part), ...once });
      return;
    case "architecture":
      return client.fetchQuery({ ...architectureQuery(id), ...once });
    case "agents":
      if (part !== "messages") return;
      if (record === "message" && typeof reply === "string") {
        return client.fetchQuery({ ...agentMessageThreadQuery(id, reply), ...once });
      }
      return client.fetchQuery({ ...agentMessagesQuery(id), ...once });
    case "project":
      if (part === "visibility")
        return client.fetchQuery({ ...projectArchitectureSourcesQuery(id), ...once });
  }
}
