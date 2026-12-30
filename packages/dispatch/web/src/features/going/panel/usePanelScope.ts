import { usePageAddress } from "../../../lib/page-address";
import { useThreadsHere } from "../../conversation-tree/tree-here";
import { useProjectArtifact } from "../../document/useProjectArtifact";
import { documentRouteOf, parseAgentLivePath } from "../../refs/page-routes";
import {
  issueOfPage,
  projectOfPage,
  readSelectedIssues,
  scopeOfPage,
  scopeWords,
} from "../../search/bar-scope";
import type { RunContext } from "../plan-card/run-api";

export interface PanelScope {
  readonly chip: string;
  readonly context: RunContext;
}

export function usePanelScope(): PanelScope {
  const address = usePageAddress();
  const { unknownToShell } = useThreadsHere(address.pathname, address.search);
  const documentName = useProjectArtifact(documentRouteOf(address.pathname, address.search)).data
    ?.name;
  const scope = scopeOfPage(address.pathname, address.search, documentName, unknownToShell);
  const issue = issueOfPage(address.pathname, address.search, unknownToShell);
  const project = projectOfPage(address.pathname, unknownToShell);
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
