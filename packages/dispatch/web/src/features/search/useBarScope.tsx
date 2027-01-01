import { type KeyboardEvent, useState } from "react";

import { usePageAddress } from "../../lib/page-address";
import { useThreadsHere } from "../conversation-tree/tree-here";
import { useProjectArtifact } from "../document/useProjectArtifact";
import type { RunContext, RunPlace } from "../going/plan-card/run-api";
import { documentRouteOf, parseAgentLivePath } from "../refs/page-routes";
import {
  type BarScopeLevel,
  type BarScopeName,
  type BarTargets,
  barTargets,
  issueOfPage,
  projectOfPage,
  scopeOfPage,
  scopeOfProject,
  scopeWords,
  selectionContext,
} from "./bar-scope";
import type { Opening } from "./opening";

export interface BarScopeChip {
  readonly scope: BarScopeName;
  readonly widen: (() => void) | undefined;
}

export interface BarScope {
  readonly chip: BarScopeChip | undefined;
  readonly context: RunContext;
  readonly handleKey: (event: KeyboardEvent<HTMLTextAreaElement>) => boolean;
  readonly narrows: boolean;
  readonly place: RunPlace;
  readonly targets: BarTargets;
  readonly widens: boolean;
}

export function useBarScope(openedAt: Opening): BarScope {
  const address = usePageAddress();
  const { address: opened, selectedIssues } = openedAt;
  const { unknownToShell } = useThreadsHere(opened.pathname, opened.search);
  const pageProject = projectOfPage(opened.pathname, unknownToShell);
  const page = `${address.pathname}${address.search}`;
  const [cursor] = useState(() => ({ at: page, scope: openedAt.block }));
  const selected = cursor.at === page ? cursor.scope : undefined;
  const blockScope = selected?.name;
  const projectScope = scopeOfProject(opened.pathname, unknownToShell);
  const [scopeLevel, setScopeLevel] = useState<BarScopeLevel>("page");
  const [documentRoute] = useState(() => documentRouteOf(opened.pathname, opened.search));
  const pageIssue = issueOfPage(opened.pathname, opened.search, unknownToShell);
  const pageSession = parseAgentLivePath(opened.pathname, opened.search)?.left ?? "";
  const documentName = useProjectArtifact(documentRoute).data?.name;
  const pageScope = scopeOfPage(opened.pathname, opened.search, documentName, unknownToShell);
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
  const context: RunContext = {
    ...selectionContext(
      address.pathname.includes("/documents/") ? undefined : selected,
      address.pathname,
      address.search
    ),
    issue: targets.issue ?? "",
    issues: selectedIssues,
    path: address.pathname,
    project: targets.project ?? "",
    session: pageSession === "\u0000" ? pageSession : "",
  };
  return {
    chip:
      scope === undefined
        ? undefined
        : { scope, widen: widens ? () => setScopeLevel("project") : undefined },
    context,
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
    place: { context, scope },
    targets,
    widens,
  };
}
