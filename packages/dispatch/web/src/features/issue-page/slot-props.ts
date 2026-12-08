import type { FileVersionNumber, VersionBrief } from "@legion/contracts";

import type { ArtifactWithTrees, IssueDetails } from "../../api/types";
import type { IssueRoute } from "../refs/page-routes";

/** A document of the page's issue (kind `doc`), as either issue read holds it (`PageIssue`): with
 *  no `created_by`, and its versions with no `authors`. The brief read's `versions` holds the
 *  newest version alone, and its `version_count` says how many the document holds; the whole
 *  read's `versions` holds every version, and it carries no `version_count`. */
export type PageDocument = Omit<ArtifactWithTrees, "created_by" | "versions"> & {
  readonly version_count?: number;
  readonly versions: VersionBrief[] | null;
};

/** A file or a picture of the page's issue, as either issue read holds it: what both hold of it.
 *  The brief read answers one with these fields alone (`ArtifactFileBrief`): its newest version's
 *  number, and `version_count`, how many versions it holds; the whole read answers it whole, every
 *  version listed, with no `version_count`. */
export type PageFile = Pick<ArtifactWithTrees, "id" | "kind" | "name" | "primary" | "slug"> & {
  readonly version_count?: number;
  readonly versions: readonly FileVersionNumber[] | null;
};

/** An artifact of the page's issue, as either issue read holds it: a document whole, or a file or
 *  a picture with what both reads hold of it (`isDocument`, `api/issue-cache.ts`, tells them
 *  apart). */
export type PageArtifact = PageDocument | PageFile;

/** The issue as the new page reads it: brief (`issueBriefQuery`, each document with its newest
 *  version alone and `version_count`, each file and picture with what the page draws of it alone).
 *  It is what the brief answer and the whole one (`issueQuery`, today's page's read, and a test's
 *  whole fixture) both hold, so a part the page shares with a reader of the whole issue takes
 *  either, and a part that read an artifact's author, a version's authors, or a document's fields
 *  of a file would read what the brief answer leaves out, and does not type-check. */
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
