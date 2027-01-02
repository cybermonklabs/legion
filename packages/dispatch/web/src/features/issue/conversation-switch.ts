import type { Artifact } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import {
  type ConversationAsked,
  conversationTreeAnswered,
  conversationViewsDrawn,
  holdsNodes,
  holdsRequirement,
  holdsWork,
  isWritten,
  type TreeIssue,
  type TreeViewsDrawn,
  threadsShown,
  useConversationAsked,
  useThreadsHere,
  useThreadsOnEveryIssue,
  useUnsavedLine,
  worksInTree,
} from "../conversation-tree/tree-here";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { buildIssuePath, conversationIsTree, THREADS_TAB, threadsTabOn } from "../refs/page-routes";

export function keptConversationSwitch(search: string): string {
  return conversationIsTree(search) ? "?conversation=tree" : "";
}

export function keptThreadsSwitch(search: string): string {
  const kept = new URLSearchParams(keptConversationSwitch(search));
  if (threadsTabOn(search)) kept.set(THREADS_TAB.name, THREADS_TAB.value);
  const query = kept.toString();
  return query === "" ? "" : `?${query}`;
}

export function threadPath(key: string, record: string, search: string): string {
  return `${buildIssuePath({ key, kind: "threads", record })}${keptThreadsSwitch(search)}`;
}

export function useDrawsThreads(pathname: string, search: string): boolean {
  return useThreadsHere(pathname, search).threads;
}

export interface ConversationPage {
  readonly asked: ConversationAsked;
  readonly threads: boolean | undefined;
  readonly tree: boolean | undefined;
  readonly views: TreeViewsDrawn;
  readonly works: boolean;
  readonly written: boolean;
}

export function useConversationPage(
  issueKey: string,
  issue: TreeIssue | undefined,
  documents: {
    readonly spec: Artifact | undefined;
    readonly verification: Artifact | undefined;
  },
  search: string
): ConversationPage {
  const asked = useConversationAsked(search);
  const onEveryIssue = useThreadsOnEveryIssue();
  const shown = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: false,
    select: holdsWork,
  }).data;
  const works = worksInTree(issue, shown);
  const unsaved = useUnsavedLine(issueKey);
  const stands = works || unsaved;
  const filled = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: asked === "tree" && typeof issue?.parent === "string" && !stands,
    select: holdsNodes,
  });
  const unfilled = filled.isError && filled.data === undefined;
  const answered = conversationTreeAnswered(asked, issue, stands, filled.data, unfilled);
  const written = isWritten(documents.spec, documents.verification);
  const read = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: written && (asked === "tree" || (asked === undefined && works)),
    refetchOnMount: false,
    refetchOnWindowFocus: false,
    select: holdsRequirement,
  });
  const failed = read.isError && read.data === undefined;
  return {
    asked,
    threads: threadsShown(search, answered, onEveryIssue),
    tree: answered,
    views: conversationViewsDrawn(asked, answered, works, written, read.data, failed),
    works,
    written,
  };
}

export function useThreadsRuledOut(search: string): boolean {
  const asked = useConversationAsked(search);
  return !threadsShown(search, asked !== "today", useThreadsOnEveryIssue());
}
