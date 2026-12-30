import { usePageAddress } from "../../../lib/page-address";
import { useProjectArtifact } from "../../document/useProjectArtifact";
import { useIssuePageChoice } from "../../issue-page/choice";
import {
  documentRouteOf,
  parseAgentLivePath,
  routeProjectOf,
  unknownToShell,
} from "../../refs/page-routes";
import { issueOfPage, readSelectedIssues, scopeOfPage, scopeWords } from "../../search/bar-scope";
import type { RunContext } from "../plan-card/run-api";

export interface PanelScope {
  readonly chip: string;
  readonly context: RunContext;
}

export function usePanelScope(): PanelScope {
  const address = usePageAddress();
  const newPage = useIssuePageChoice()[0] === "outline";
  const unknown = unknownToShell(address.pathname, address.search, newPage);
  const documentName = useProjectArtifact(documentRouteOf(address.pathname, address.search)).data
    ?.name;
  const scope = scopeOfPage(address.pathname, address.search, documentName, newPage);
  const issue = issueOfPage(address.pathname, address.search, newPage);
  const project = unknown ? undefined : routeProjectOf(address.pathname);
  return {
    chip: scope === undefined ? "this page" : scopeWords(scope),
    context: {
      block: "",
      issue: issue ?? "",
      issues: readSelectedIssues(),
      path: address.pathname,
      project: project ?? "",
      session: parseAgentLivePath(address.pathname, address.search)?.left ?? "",
    },
  };
}
