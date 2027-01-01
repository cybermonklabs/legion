import { useEffect, useState, useSyncExternalStore } from "react";

import { usePageAddress } from "../../../lib/page-address";
import { useThreadsHere } from "../../conversation-tree/tree-here";
import { useProjectArtifact } from "../../document/useProjectArtifact";
import { documentRouteOf, parseAgentLivePath } from "../../refs/page-routes";
import {
  issueOfPage,
  leavePageSelection,
  notePageSelection,
  projectOfPage,
  readHeldSelection,
  readSelectedIssues,
  scopeOfPage,
  selectionContext,
  watchHeldSelection,
} from "../../search/bar-scope";
import { NO_PLACE, type RunPlace } from "../plan-card/run-api";

export interface PanelScope {
  readonly drop: () => void;
  readonly place: RunPlace;
}

export function useWatchPageSelection(): void {
  const address = usePageAddress();
  const page = `${address.pathname}${address.search}`;
  useEffect(() => {
    leavePageSelection(page);
    const note = () => notePageSelection(page);
    document.addEventListener("selectionchange", note);
    return () => document.removeEventListener("selectionchange", note);
  }, [page]);
}

export function usePanelScope(): PanelScope {
  const address = usePageAddress();
  const page = `${address.pathname}${address.search}`;
  const [dropped, setDropped] = useState<string | undefined>(undefined);
  const { unknownToShell } = useThreadsHere(address.pathname, address.search);
  const documentName = useProjectArtifact(documentRouteOf(address.pathname, address.search)).data
    ?.name;
  const held = useSyncExternalStore(watchHeldSelection, readHeldSelection);
  const drop = () => setDropped(page);
  if (dropped === page) return { drop, place: NO_PLACE };
  const selected = held?.at === page ? held.scope : undefined;
  const carried = selectionContext(selected, address.pathname, address.search);
  const issues = readSelectedIssues();
  const pageScope = scopeOfPage(
    address.pathname,
    address.search,
    documentName,
    issues,
    unknownToShell
  );
  const scope = selected !== undefined && carried.blocks.length > 0 ? selected.name : pageScope;
  const issue = issueOfPage(address.pathname, address.search, unknownToShell);
  const project = projectOfPage(address.pathname, unknownToShell);
  return {
    drop,
    place: {
      context: {
        ...carried,
        issue: issue ?? "",
        issues,
        path: address.pathname,
        project: project ?? "",
        session: parseAgentLivePath(address.pathname, address.search)?.left ?? "",
      },
      scope,
    },
  };
}
