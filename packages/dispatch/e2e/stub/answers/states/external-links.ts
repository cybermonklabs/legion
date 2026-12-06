/** State of `e2e/external-links.stub.e2e.ts`: one issue of `CORE` holding one external link whose
 *  address is unsafe (`javascript:`).
 *
 *  The API refuses such a link, so the state writes it straight into `issue_external_links` with
 *  `e2e/seed.ts#insertExternalLink`, the helper the family's seed called. */
import { defineState } from "../types";

export interface ExternalLinksScene {
  readonly issue: string;
}

export const EXTERNAL_LINKS_TITLE = "Unsafe link";

/** The stored address no page may open. */
export const UNSAFE_URL = "javascript:alert(document.domain)";

export const externalLinksState = defineState({
  id: "external-links",
  fixed: {
    issueKey: "CORE-1",
    specId: "7bc9873d-f03b-46fa-98e4-af171a0654eb",
  },
  scene: (ids): ExternalLinksScene => ({ issue: ids.issueKey }),
  make: async ({ api, seed }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: EXTERNAL_LINKS_TITLE });
    await seed.insertExternalLink(issue.key, UNSAFE_URL);
    const detail = await api.getIssue(issue.key);
    return { issueKey: issue.key, specId: detail.primary_artifact_id };
  },
});
