import { useQuery } from "@tanstack/react-query";

import { primarySpec } from "../../api/issue-cache";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import type { Artifact, AuthenticatedUser, IssueDetails } from "../../api/types";
import { useIssuePageChoice } from "../issue-page/choice";
import {
  conversationAskedOf,
  isTreeModeKind,
  parseIssuePath,
  threadsTabOn,
} from "../refs/page-routes";
import { useUserPreference } from "../shell/userPreference";
import { conversationTreeKey } from "./conversation-wire";
import type { ConversationPages } from "./useConversationTree";

export function holdsNodes(read: ConversationPages): boolean {
  return read.pages.some((page) => page.nodes.length > 0);
}

export function treeDrawn(
  switched: boolean,
  parent: string | null | undefined,
  filled: boolean | undefined
): boolean {
  return switched && (typeof parent !== "string" || filled === true);
}

export type TreeViewsDrawn = "tree" | "today" | "wait";

export function holdsSpecDocument(spec: Artifact | undefined): boolean {
  let newest: NonNullable<Artifact["versions"]>[number] | undefined;
  for (const version of spec?.versions ?? []) {
    if (newest === undefined || version.number > newest.number) newest = version;
  }
  return newest !== undefined && (newest.size === undefined || newest.size > 0);
}

export function holdsRequirement(read: ConversationPages): boolean {
  return read.pages.some((page) => page.nodes.some((node) => node.kind === "requirement"));
}

export function holdsWork(read: ConversationPages): boolean {
  return read.pages.some((page) =>
    page.nodes.some((node) => node.kind === "requirement" || node.kind === "check")
  );
}

export function treeViewsDrawn(
  switched: boolean,
  specHeld: boolean,
  requirement: boolean | undefined,
  failed: boolean
): TreeViewsDrawn {
  if (!switched) return "today";
  if (!specHeld) return "tree";
  if (failed) return "today";
  if (requirement === undefined) return "wait";
  return requirement ? "tree" : "today";
}

export type ConversationAsked = "today" | "tree" | undefined;

export function conversationAsked(
  search: string,
  stored: "today" | undefined,
  treeOff = false
): ConversationAsked {
  return conversationAskedOf(search) ?? (treeOff ? "today" : stored);
}

function readStoredConversation(stored: string | null): "today" | undefined {
  return stored === "today" ? "today" : undefined;
}

function writeStoredConversation(choice: "today" | undefined): string {
  return choice ?? "";
}

function useStoredConversation(): "today" | undefined {
  return useUserPreference<"today" | undefined>(
    "conversation.page",
    readStoredConversation,
    writeStoredConversation
  )[0];
}

function treeTurnedOff(user: AuthenticatedUser): boolean {
  return user.conversation_tree_off === true;
}

export function useConversationAsked(search: string): ConversationAsked {
  const stored = useStoredConversation();
  const treeOff = useQuery({ ...whoAmIQuery(), enabled: false, select: treeTurnedOff }).data;
  return conversationAsked(search, stored, treeOff === true);
}

export type TreeIssue = Pick<IssueDetails, "closed_at" | "conversation_nodes" | "parent">;

export function worksInTree(issue: TreeIssue | undefined, shown: boolean | undefined): boolean {
  return issue?.conversation_nodes === true || shown === true;
}

export function conversationTreeDrawn(
  asked: ConversationAsked,
  issue: TreeIssue | undefined,
  works: boolean,
  filled: boolean | undefined
): boolean {
  if (asked === "today") return false;
  if (asked === "tree") return treeDrawn(true, issue?.parent, filled === true || works);
  return works || (typeof issue?.parent !== "string" && (issue?.closed_at ?? null) === null);
}

export function conversationViewsDrawn(
  asked: ConversationAsked,
  works: boolean,
  specHeld: boolean,
  requirement: boolean | undefined,
  failed: boolean
): TreeViewsDrawn {
  if (asked === "today" || (asked === undefined && !works)) return "today";
  return treeViewsDrawn(true, specHeld, requirement, failed);
}

export function threadsShown(search: string, treeDrawnHere: boolean): boolean {
  return threadsTabOn(search) || treeDrawnHere;
}

export interface ConversationHere {
  readonly threads: boolean;
  readonly tree: boolean;
}

const NO_ISSUE_HERE: ConversationHere = { threads: false, tree: false };

type IssueHere = TreeIssue & { readonly specHeld: boolean };

function issueHere(issue: IssueDetails): IssueHere {
  const read: TreeIssue = issue;
  return {
    closed_at: read.closed_at,
    conversation_nodes: read.conversation_nodes === true,
    parent: read.parent,
    specHeld: holdsSpecDocument(primarySpec(issue)),
  };
}

interface TreeHere {
  readonly filled: boolean;
  readonly requirement: boolean;
  readonly works: boolean;
}

function treeHere(read: ConversationPages): TreeHere {
  return { filled: holdsNodes(read), requirement: holdsRequirement(read), works: holdsWork(read) };
}

export function useConversationHere(pathname: string, search: string): ConversationHere {
  const [pageChoice] = useIssuePageChoice();
  const route = pageChoice === "outline" ? undefined : parseIssuePath(pathname, search);
  const key = route?.key;
  const asked = useConversationAsked(search);
  const issue = useQuery({ ...issueQuery(key), enabled: false, select: issueHere }).data;
  const tree = useQuery<ConversationPages, Error, TreeHere>({
    enabled: false,
    queryKey: conversationTreeKey(key ?? ""),
    select: treeHere,
  });
  if (route === undefined) return NO_ISSUE_HERE;
  const works = worksInTree(issue, tree.data?.works);
  const drawn = conversationTreeDrawn(asked, issue, works, tree.data?.filled);
  const threads = threadsShown(search, drawn);
  if (route.kind === "conversation") return { threads, tree: drawn };
  if (!isTreeModeKind(route.kind)) return { threads, tree: false };
  const failed = tree.isError && tree.data === undefined;
  const specHeld = issue?.specHeld ?? true;
  const views = conversationViewsDrawn(asked, works, specHeld, tree.data?.requirement, failed);
  return { threads, tree: views === "tree" };
}
