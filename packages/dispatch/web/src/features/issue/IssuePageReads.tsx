import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueQuery, userStateQuery } from "../../api/queries";
import { ConversationTabReads } from "../conversation/ConversationTabReads";
import { ProofDocumentReads } from "../doc/ProofDocumentReads";
import { PlanTabReads } from "../plan/PlanTabReads";
import { AgentNameReads } from "../refs/agent-name-reads";
import type { IssueRoute } from "../refs/page-routes";
import { issueDocuments, panelDocument } from "./issue-documents";
import { isItemRoute } from "./useItemLanding";

/**
 * The reads today's issue page (`IssuePage`) makes as it mounts, started while the page's code
 * is still on its way (`features/shell/PageReads.tsx`), for the tab the route opens: the editor's
 * admission read of the live document its panel draws (`panelDocument`, `ProofDocumentReads`),
 * the Plan tab's reads of the blocks its tasks link to (`PlanTabReads`) and the Conversation's
 * reads of the issue's log and of the reader's unread threads (`ConversationTabReads`). It draws
 * nothing.
 *
 * The page draws its tabs once the issue and the reader's state have both answered, so both are
 * read from the cache alone, as the landing put them there: where the cache does not hold them,
 * the page reads them itself and its tabs' reads go out once those have answered. An item's own
 * address (`isItemRoute`) lands on its item before the page draws a tab, by reads of its own
 * (`useItemLanding`), so nothing is read ahead of it there.
 */
export function IssuePageReads({ route }: { route: IssueRoute }): ReactNode {
  const issue = useQuery({ ...issueQuery(route.key), enabled: false }).data;
  const state = useQuery({ ...userStateQuery(), enabled: false }).data;
  if (issue === undefined || state === undefined || isItemRoute(route)) return null;
  const documents = issueDocuments(route, issue);
  // The page draws no tab of an issue whose primary document it cannot find.
  if (documents.drawn.spec === undefined) return null;
  const { activeTab } = documents;
  const document = panelDocument(activeTab, route, documents);
  return (
    <>
      <AgentNameReads actors={[issue.claim?.actor]} />
      {document === undefined ? null : <ProofDocumentReads artifactId={document.id} />}
      {activeTab === "plan" && document !== undefined ? <PlanTabReads artifact={document} /> : null}
      {activeTab === "conversation" ? (
        <ConversationTabReads issueKey={issue.key} state={state} />
      ) : null}
    </>
  );
}
