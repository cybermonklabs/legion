import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../api/issue-cache";
import { handoffsQuery, issueHeadEventQuery, issueQuery } from "../../api/queries";
import { ProofDocumentReads } from "../doc/ProofDocumentReads";
import type { IssueRoute } from "../refs/page-routes";
import { drawsDashboard, drawsReadMark, issueAddress } from "./issue-address";
import { artifactsBySlug } from "./issue-artifacts";
import { OutlineFrontierReads } from "./OutlineFrontierReads";

/** What Dashboard reads as it mounts on the new page (`DashboardTab`) of the reads this reads
 *  ahead of its code: the issue's phase handoffs, which its phase track draws. It draws nothing. */
function DashboardReads({ issueKey }: { issueKey: string }): null {
  useQuery(handoffsQuery(issueKey));
  return null;
}

/** What the end of the outline reads as it mounts (`IssueReadMark`) of the reads this reads
 *  ahead of its code: the issue's head, which a dwell on the end marks read. It draws nothing. */
function ReadMarkReads({ issueKey }: { issueKey: string }): null {
  useQuery(issueHeadEventQuery(issueKey));
  return null;
}

/**
 * The reads the new issue page (`IssueOutlinePage`) makes as it mounts, started while the page's
 * code is still on its way (`features/shell/PageReads.tsx`), at the address `route` names, by
 * the page's own rules for what that address draws: the outline's where the stage draws the
 * outline (`OutlineFrontierReads`), Dashboard's where the address draws Dashboard
 * (`drawsDashboard`, `DashboardReads`), and the end of the outline's where the foot draws it
 * (`issueAddress`, `drawsReadMark`, `ReadMarkReads`). It draws nothing.
 *
 * The stage draws the outline at every address that opens no document but a view's own:
 * Threads draws none, and Dashboard none at its own address. An address that opens Dashboard and
 * names a node beside it (`/dashboard?comment=<id>`, `?ask=`, `#b-`) draws no Dashboard
 * (`drawsDashboard`), and the stage draws the outline in its place (`slots/stage.tsx`'s
 * `beside`, `slots/view-dashboard.tsx`), so the outline's reads start there too.
 *
 * The page mounts its slots once the issue has answered, so the issue is read from the cache
 * alone, as the landing put it there: where the cache does not hold it, the page reads it itself
 * and its slots' reads go out once it has answered.
 */
export function OutlinePageReads({ route }: { route: IssueRoute }): ReactNode {
  const { hash, search } = useLocation();
  const issue = useQuery({ ...issueQuery(route.key), enabled: false }).data;
  if (issue === undefined) return null;
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const document =
    address.document === undefined ? undefined : artifactsBySlug(issue).get(address.document);
  const dashboard = drawsDashboard(route, search, hash);
  return (
    <>
      {address.document === undefined && address.preset !== "threads" && !dashboard ? (
        <OutlineFrontierReads address={address} issue={issue} />
      ) : null}
      {document?.kind === "doc" && address.version === undefined ? (
        <ProofDocumentReads artifactId={document.id} />
      ) : null}
      {dashboard ? <DashboardReads issueKey={issue.key} /> : null}
      {drawsReadMark(address) ? <ReadMarkReads issueKey={issue.key} /> : null}
    </>
  );
}
