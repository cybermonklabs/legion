import { useEffect, useSyncExternalStore } from "react";

import { usePageAddress } from "../../../lib/page-address";
import { useProjectArtifact } from "../../document/useProjectArtifact";
import { useIssuePageChoice } from "../../issue-page/choice";
import {
  documentRouteOf,
  parseAgentLivePath,
  routeProjectOf,
  unknownToShell,
} from "../../refs/page-routes";
import {
  issueOfPage,
  leavePageSelection,
  notePageSelection,
  readHeldSelection,
  readSelectedIssues,
  scopeOfPage,
  scopeWords,
  selectionContext,
  watchHeldSelection,
} from "../../search/bar-scope";
import type { RunContext } from "../plan-card/run-api";

export interface PanelScope {
  readonly chip: string;
  readonly context: RunContext;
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
  const newPage = useIssuePageChoice()[0] === "outline";
  const unknown = unknownToShell(address.pathname, newPage);
  const documentName = useProjectArtifact(documentRouteOf(address.pathname, address.search)).data
    ?.name;
  const held = useSyncExternalStore(watchHeldSelection, readHeldSelection);
  const selected = held?.scope;
  const made = new URL(held?.at ?? `${address.pathname}${address.search}`, window.location.origin);
  const carried = selectionContext(selected, made.pathname, made.search);
  const scope = scopeOfPage(address.pathname, address.search, documentName, newPage);
  const issue = issueOfPage(address.pathname, address.search, newPage);
  const project = unknown ? undefined : routeProjectOf(address.pathname);
  return {
    chip:
      selected !== undefined && carried.blocks.length > 0
        ? scopeWords(selected.name)
        : scope === undefined
          ? "this page"
          : scopeWords(scope),
    context: {
      ...carried,
      issue: issue ?? "",
      issues: readSelectedIssues(),
      path: address.pathname,
      project: project ?? "",
      session: parseAgentLivePath(address.pathname, address.search)?.left ?? "",
    },
  };
}
