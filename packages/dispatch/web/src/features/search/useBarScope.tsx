import { type KeyboardEvent, useState } from "react";

import { usePageAddress } from "../../lib/page-address";
import { useProjectArtifact } from "../document/useProjectArtifact";
import { useIssuePageChoice } from "../issue-page/choice";
import { documentRouteOf, routeProjectOf, unknownToShell } from "../refs/page-routes";
import {
  type BarScopeLevel,
  type BarScopeName,
  type BarTargets,
  barTargets,
  issueOfPage,
  readSelectedIssues,
  scopeAtCursor,
  scopeOfPage,
  scopeOfProject,
  scopeWords,
} from "./bar-scope";

export interface BarScopeChip {
  readonly scope: BarScopeName;
  readonly widen: (() => void) | undefined;
}

export interface BarScope {
  readonly chip: BarScopeChip | undefined;
  readonly context: { path: string; project: string; issue: string; block: string };
  readonly handleKey: (event: KeyboardEvent<HTMLTextAreaElement>) => boolean;
  readonly narrows: boolean;
  readonly targets: BarTargets;
  readonly widens: boolean;
}

export function useBarScope(): BarScope {
  const address = usePageAddress();
  const newPage = useIssuePageChoice()[0] === "outline";
  const [pageProject] = useState(() =>
    unknownToShell(address.pathname, newPage) ? undefined : routeProjectOf(address.pathname)
  );
  const [cursor] = useState(scopeAtCursor);
  const blockScope = cursor?.name;
  const [projectScope] = useState(() => scopeOfProject(address.pathname, newPage));
  const [scopeLevel, setScopeLevel] = useState<BarScopeLevel>("page");
  const [selectedIssues] = useState(readSelectedIssues);
  const [documentRoute] = useState(() => documentRouteOf(address.pathname, address.search));
  const [pageIssue] = useState(() => issueOfPage(address.pathname, address.search, newPage));
  const documentName = useProjectArtifact(documentRoute).data?.name;
  const pageScope = scopeOfPage(
    address.pathname,
    address.search,
    documentName,
    selectedIssues,
    newPage
  );
  const scope =
    scopeLevel === "block" ? blockScope : scopeLevel === "project" ? projectScope : pageScope;
  const narrows = blockScope !== undefined && scopeLevel !== "block";
  const widens =
    projectScope !== undefined &&
    scopeLevel !== "project" &&
    (scope === undefined || scopeWords(scope) !== scopeWords(projectScope));
  const targets = barTargets(scopeLevel, {
    block: blockScope === undefined ? undefined : scopeWords(blockScope),
    issue: pageIssue,
    project: pageProject,
  });
  return {
    chip:
      scope === undefined
        ? undefined
        : { scope, widen: widens ? () => setScopeLevel("project") : undefined },
    context: {
      block: targets.block === undefined ? "" : (cursor?.id ?? ""),
      issue: targets.issue ?? "",
      path: address.pathname,
      project: targets.project ?? "",
    },
    handleKey: (event) => {
      if (event.key === "Tab" && !event.shiftKey && narrows) {
        setScopeLevel("block");
        return true;
      }
      const box = event.currentTarget;
      if (
        event.key === "Backspace" &&
        widens &&
        box.selectionStart === 0 &&
        box.selectionEnd === 0
      ) {
        setScopeLevel("project");
        return true;
      }
      return false;
    },
    narrows,
    targets,
    widens,
  };
}
