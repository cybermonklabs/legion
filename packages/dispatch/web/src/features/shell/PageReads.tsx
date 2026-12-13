import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { DocumentPageReads } from "../document/DocumentPageReads";
import { InboxPageReads } from "../inbox/InboxPageReads";
import { IssuePageReads } from "../issue/IssuePageReads";
import { useIssuePageChoice } from "../issue-page/choice";
import { OutlinePageReads } from "../issue-page/OutlinePageReads";
import { ProjectPageReads } from "../project/ProjectPageReads";
import {
  parseIssuePath,
  parseProjectPath,
  routeIsInbox,
  unknownToShell,
} from "../refs/page-routes";
import { EarlyReferenceScope } from "../refs/reference-target";

/**
 * The reads the page at the browser's address makes as it mounts, started while that page's code
 * is still on its way: the app draws this in the page's place until the page's chunk arrives
 * (`app.tsx`'s `Suspense` around its routes), as the shell draws the margin's card reads in the
 * margin's place (`MarginCardReads`). A page's reads would otherwise go out only once its code
 * has arrived and run, a wave after the reads beside them wherever that code comes after the
 * landing's answer, as on a slow link; started here, a late chunk delays the page and adds no wave
 * of reads ("render as you fetch").
 *
 * Each page's reads are the ones its own components make as they mount, read by the components'
 * own rules from what the cache holds, under the keys and through the hooks they read them by,
 * so the page finds each answered or still out and sends none of its own. The address is read by
 * the router's own parses (`features/refs/page-routes.ts`), as `app.tsx` and the issue page draw
 * it: an issue's address is the new issue page for a reader who chose it (`OutlinePageReads`),
 * and today's issue page for every other reader (`IssuePageReads`), whose page draws nothing but
 * its not-found page at an address of the new page alone (`unknownToShell`); a project's document
 * address is the document page (`DocumentPageReads`). Inbox uses its drawn bands and selected
 * pane (`InboxPageReads`); project issue views use their table/board model (`ProjectPageReads`).
 * Settings, Agents and machines start no page-specific read here. This draws nothing.
 */
export function PageReads(): ReactNode {
  return (
    <EarlyReferenceScope.Provider value={true}>
      <PageProjectionReads />
    </EarlyReferenceScope.Provider>
  );
}

function PageProjectionReads(): ReactNode {
  const { pathname, search } = useLocation();
  const [choice] = useIssuePageChoice();
  if (routeIsInbox(pathname)) return <InboxPageReads />;
  const issue = parseIssuePath(pathname, search);
  if (issue !== undefined) {
    if (choice === "outline") return <OutlinePageReads route={issue} />;
    return unknownToShell(pathname) ? null : <IssuePageReads route={issue} />;
  }
  const project = parseProjectPath(pathname, search);
  return project === undefined ? null : project.kind === "document" ? (
    <DocumentPageReads route={project} />
  ) : (
    <ProjectPageReads route={project} />
  );
}
