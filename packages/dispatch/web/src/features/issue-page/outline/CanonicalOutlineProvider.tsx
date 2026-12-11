import { createContext, type ReactNode, useContext, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import type { DisplayTree } from "../../../api/types";
import { NOTHING_PUBLISHED } from "../../refs/reference-names";
import { criterionNodeAuthor } from "../criteria-view/criteria-model";
import { type GraphRow, projectGraphView } from "../graph-view/graph-model";
import { issueAddress } from "../issue-address";
import type { TreeNode } from "../issue-tree";
import { NODE_TYPE_NAMES, type NodeType } from "../page-words";
import type { SlotProps } from "../slot-props";
import { NO_FAILED_READS } from "../tree-read-state";
import type { IssueTreeView } from "../useIssueTree";
import { outlineKind } from "./node-kind-tables";
import { type CanonicalOutline, useCanonicalOutline } from "./outline-client";
import type { OutlineNode, OutlineSource } from "./outline-source";

interface PageOutline {
  readonly outline: CanonicalOutline;
  readonly tree: IssueTreeView;
}

const CanonicalContext = createContext<PageOutline | undefined>(undefined);

/** Undefined only for standalone legacy renderers, never while a live scoped read is pending. */
export function usePageOutline(): PageOutline | undefined {
  return useContext(CanonicalContext);
}

function treeType(node: OutlineNode): NodeType {
  const kind = outlineKind(node);
  if (kind === "criterion") return "requirement";
  if (kind === "issue") return "child_issue";
  return kind !== undefined && Object.hasOwn(NODE_TYPE_NAMES, kind)
    ? (kind as NodeType)
    : "callout";
}

/** A renderer adapter for Contents and existing context consumers. It uses only canonical
 * placements; no legacy read or client-inferred parent contributes to this tree. */
function contextTree(issueKey: string, title: string, source: OutlineSource | undefined): TreeNode {
  const row = (node: OutlineNode, children: readonly TreeNode[]): TreeNode => {
    const author = criterionNodeAuthor(node);
    return {
      alsoUnder: [],
      ...(node.made_at === null ? {} : { at: node.made_at }),
      ...(author === undefined ? {} : { author }),
      children,
      chips: [],
      facts: [],
      gaps: [],
      held: children.reduce((count, child) => count + 1 + child.held, 0),
      id: node.id,
      question: false,
      replaced: false,
      ...(outlineKind(node) === "requirement" || outlineKind(node) === "criterion"
        ? { statement: true as const }
        : {}),
      text: node.text,
      ...(node.text_tree === undefined ? {} : { tree: node.text_tree as DisplayTree }),
      transcluded: false,
      type: treeType(node),
      waiting: false,
    };
  };
  const branch = (entry: GraphRow): TreeNode => row(entry.node, entry.children.map(branch));
  const children = source === undefined ? [] : projectGraphView(source).rows.map(branch);
  return {
    alsoUnder: [],
    children,
    chips: [],
    facts: [],
    gaps: [],
    held: children.reduce((count, child) => count + 1 + child.held, 0),
    id: issueKey,
    question: false,
    replaced: false,
    text: title,
    transcluded: false,
    type: "issue",
    waiting: false,
  };
}

/** Mounted once by the live shell. Dashboard, Threads and Documents send no outline request.
 * Every outline-backed slot shares this owner, including its loading and failed states. */
export function CanonicalOutlineProvider({
  children,
  issue,
  route,
}: SlotProps & { readonly children: ReactNode }): ReactNode {
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const node = route.kind === "graph" ? route.node : undefined;
  const outline = useCanonicalOutline(issue.key, address.preset, { node });
  const { failure, source } = outline;
  const root = useMemo(
    () => contextTree(issue.key, issue.title, source),
    [issue.key, issue.title, source]
  );
  const tree = useMemo<IssueTreeView>(
    () => ({
      blocksHeld: source !== undefined,
      blocksRead: source !== undefined,
      failed: failure === undefined ? NO_FAILED_READS : [failure],
      namesFailure: undefined,
      namesHeld: source !== undefined,
      published: NOTHING_PUBLISHED,
      reads: {
        asks: undefined,
        comments: undefined,
        held: source !== undefined,
        messages: undefined,
      },
      readsSettled: source !== undefined || failure !== undefined,
      root,
    }),
    [failure, root, source]
  );
  const value = { outline, tree };
  return <CanonicalContext.Provider value={value}>{children}</CanonicalContext.Provider>;
}
