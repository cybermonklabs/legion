import type { VersionBrief } from "@legion/contracts";

import type { ArtifactWithTrees, IssueDetails } from "../../api/types";
import type { IssueRoute } from "../refs/page-routes";

/** An artifact of the page's issue, as either issue read holds it (`PageIssue`): with no
 *  `created_by`, and its versions with no `authors`. The brief read's `versions` holds the newest
 *  version alone, and its `version_count` says how many the artifact holds; the whole read's
 *  `versions` holds every version, and it carries no `version_count`. */
export type PageArtifact = Omit<ArtifactWithTrees, "created_by" | "versions"> & {
  readonly version_count?: number;
  readonly versions: VersionBrief[] | null;
};

/** The issue as the new page reads it: brief (`issueBriefQuery`, dispatch://INFRA-6679 K2), each
 *  artifact with its newest version alone and `version_count`. It is what the brief answer and the
 *  whole one (`issueQuery`, today's page's read, and a test's whole fixture) both hold, so a part
 *  the page shares with a reader of the whole issue takes either, and a part that read an
 *  artifact's author or a version's authors would read what the brief answer leaves out, and does
 *  not type-check. */
export type PageIssue = Omit<IssueDetails, "artifacts"> & {
  readonly artifacts: PageArtifact[] | null;
};

/** The one object the root hands to every slot: the issue as `issueBriefQuery` loaded it, and the
 *  address as `parseIssuePath` read it. Every slot takes the same object, so a part that fills a
 *  slot reads what it needs from here and does not change the root. */
export interface SlotProps {
  readonly issue: PageIssue;
  readonly route: IssueRoute;
}
