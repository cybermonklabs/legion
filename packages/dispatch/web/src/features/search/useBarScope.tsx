import { type KeyboardEvent, type ReactNode, useState } from "react";

import { usePageAddress } from "../../lib/page-address";
import {
  borderDefault,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useThreadsHere } from "../conversation-tree/tree-here";
import { useProjectArtifact } from "../document/useProjectArtifact";
import { documentRouteOf } from "../refs/page-routes";
import type { Opening } from "../shell/early-words";
import { KeyHints } from "../shell/KeyHints";
import {
  type BarScopeLevel,
  type BarTargets,
  barTargets,
  issueOfPage,
  projectOfPage,
  readSelectedIssues,
  scopeAtCursor,
  scopeOfPage,
  scopeOfProject,
} from "./bar-scope";

export interface BarScope {
  readonly handleKey: (event: KeyboardEvent<HTMLInputElement>) => boolean;
  readonly header: ReactNode;
  readonly targets: BarTargets;
  readonly context: { path: string; project: string; issue: string; block: string };
}

export function useBarScope(query: string, openedAt?: Opening): BarScope {
  const address = usePageAddress();
  const [opened] = useState(() => address);
  const { unknownToShell } = useThreadsHere(opened.pathname, opened.search);
  const pageProject = projectOfPage(opened.pathname, unknownToShell);
  const [cursor] = useState(() => (openedAt === undefined ? scopeAtCursor() : openedAt.block));
  const blockScope = cursor?.label;
  const projectScope = scopeOfProject(opened.pathname, unknownToShell);
  const [scopeLevel, setScopeLevel] = useState<BarScopeLevel>("page");
  const [selectedIssues] = useState(readSelectedIssues);
  const [documentRoute] = useState(() => documentRouteOf(opened.pathname, opened.search));
  const pageIssue = issueOfPage(opened.pathname, opened.search, unknownToShell);
  const documentName = useProjectArtifact(documentRoute).data?.name;
  const pageScope = scopeOfPage(
    opened.pathname,
    opened.search,
    documentName,
    selectedIssues,
    unknownToShell
  );
  const scope =
    scopeLevel === "block" ? blockScope : scopeLevel === "project" ? projectScope : pageScope;
  const canNarrow = blockScope !== undefined && scopeLevel !== "block";
  const canWiden = projectScope !== undefined && scopeLevel !== "project" && scope !== projectScope;
  const targets = barTargets(scopeLevel, {
    block: blockScope,
    issue: pageIssue,
    project: pageProject,
  });
  return {
    context: {
      block: targets.block === undefined ? "" : (cursor?.id ?? ""),
      issue: targets.issue ?? "",
      path: address.pathname,
      project: targets.project ?? "",
    },
    handleKey: (event) => {
      if (event.key === "Tab" && !event.shiftKey && canNarrow) {
        setScopeLevel("block");
        return true;
      }
      if (event.key === "Backspace" && query === "" && canWiden) {
        setScopeLevel("project");
        return true;
      }
      return false;
    },
    header:
      scope === undefined ? null : (
        <div
          className={`flex shrink-0 flex-wrap items-center gap-x-3 gap-y-1 border-b px-3 py-2 text-xs ${borderDefault} ${textSecondaryOnSurface}`}
          data-testid="search-scope"
          role="status"
        >
          <span className="min-w-0">
            Acting on <span className="font-medium">{scope}</span>
          </span>
          {canNarrow ? (
            <span className={`inline-flex items-center gap-1 ${textMutedOnSurface}`}>
              <KeyHints keys={["Tab"]} />
              for the block you are writing in
            </span>
          ) : null}
          {canWiden ? (
            <span className={`inline-flex items-center gap-1 ${textMutedOnSurface}`}>
              <KeyHints keys={["Backspace"]} />
              for the whole project
            </span>
          ) : null}
        </div>
      ),
    targets,
  };
}
