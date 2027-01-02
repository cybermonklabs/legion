import type { Artifact, AuthenticatedUser, IssueDetails } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { primarySpec, roleDocument } from "../../api/issue-cache";
import { pageIssueRead, whoAmIQuery } from "../../api/queries";
import { useUserPreference } from "../../hooks/userPreference";
import { useIssuePageChoice } from "../issue-page/choice";
import {
  conversationAskedOf,
  type IssueRoute,
  isTreeModeKind,
  parseIssuePath,
  routeProjectOf,
  threadsTabOn,
  unknownToShell,
} from "../refs/page-routes";
import { rowIdOf } from "./row-id";
import { holdsUnsavedLine } from "./unsaved-line";
import { type ConversationPages, conversationTreeQuery } from "./useConversationTree";

export function holdsNodes(read: ConversationPages): boolean {
  return read.pages.some((page) => page.nodes.length > 0);
}

export function treeRowHolding(
  read: ConversationPages,
  kind: string | undefined,
  id: string | undefined
): string | undefined {
  if (kind === undefined || id === undefined) return undefined;
  const held = read.pages.some(({ nodes }) =>
    nodes.some((node) => node.kind === kind && node.id === id)
  );
  return held ? rowIdOf(kind, id) : undefined;
}

export function treeDrawn(
  switched: boolean,
  parent: string | null | undefined,
  filled: boolean | undefined
): boolean {
  return switched && (typeof parent !== "string" || filled === true);
}

export type TreeViewsDrawn = "tree" | "today" | "both" | "wait";

export function holdsSpecDocument(spec: Artifact | undefined): boolean {
  let newest: NonNullable<Artifact["versions"]>[number] | undefined;
  for (const version of spec?.versions ?? []) {
    if (newest === undefined || version.number > newest.number) newest = version;
  }
  return (
    newest !== undefined && (newest.number > 1 || newest.size === undefined || newest.size > 0)
  );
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
  return requirement ? "both" : "today";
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

function loginOf(user: AuthenticatedUser): string {
  return user.login;
}

function onOtherTabs(listener: () => void): () => void {
  window.addEventListener("storage", listener);
  return () => window.removeEventListener("storage", listener);
}

export function useUnsavedLine(issueKey: string | undefined): boolean {
  const login = useQuery({ ...whoAmIQuery(), enabled: false, select: loginOf }).data;
  return useSyncExternalStore(
    onOtherTabs,
    () => login !== undefined && issueKey !== undefined && holdsUnsavedLine(login, issueKey)
  );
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

export function conversationTreeAnswered(
  asked: ConversationAsked,
  issue: TreeIssue | undefined,
  works: boolean,
  filled: boolean | undefined,
  failed: boolean
): boolean | undefined {
  const waits = asked === "tree" && typeof issue?.parent === "string" && !works;
  if (waits && filled === undefined && !failed) return undefined;
  return conversationTreeDrawn(asked, issue, works, filled);
}

export function conversationViewsDrawn(
  asked: ConversationAsked,
  drawn: boolean | undefined,
  works: boolean,
  written: boolean,
  requirement: boolean | undefined,
  failed: boolean
): TreeViewsDrawn {
  if (drawn === undefined) return "wait";
  if (!drawn || (written && asked === undefined && !works)) return "today";
  return treeViewsDrawn(true, written, requirement, failed);
}

export function threadsShown(
  search: string,
  treeDrawnHere: boolean,
  onEveryIssue: boolean
): boolean;
export function threadsShown(
  search: string,
  treeDrawnHere: boolean | undefined,
  onEveryIssue: boolean
): boolean | undefined;
export function threadsShown(
  search: string,
  treeDrawnHere: boolean | undefined,
  onEveryIssue: boolean
): boolean | undefined {
  return onEveryIssue || threadsTabOn(search) || treeDrawnHere;
}

export function useThreadsOnEveryIssue(): boolean {
  return useIssuePageChoice()[0] === "outline";
}

export interface ThreadsHere {
  readonly threads: boolean;
  readonly undecided: boolean;
  readonly unknownToShell: boolean;
}

export interface ConversationHere extends ThreadsHere {
  readonly tree: boolean;
}

const NO_ISSUE_HERE: ConversationHere = {
  threads: false,
  tree: false,
  undecided: false,
  unknownToShell: false,
};

function issueHere(issue: IssueDetails): TreeIssue {
  const read: TreeIssue = issue;
  return {
    closed_at: read.closed_at,
    conversation_nodes: read.conversation_nodes === true,
    parent: read.parent,
  };
}

export function isWritten(spec: Artifact | undefined, verification: Artifact | undefined): boolean {
  return holdsSpecDocument(spec) || holdsSpecDocument(verification);
}

function writtenHere(issue: IssueDetails): boolean {
  return isWritten(primarySpec(issue), roleDocument(issue, "verification"));
}

interface TreeHere {
  readonly filled: boolean;
  readonly works: boolean;
}

function treeHere(read: ConversationPages): TreeHere {
  return { filled: holdsNodes(read), works: holdsWork(read) };
}

interface DrawnHere extends ThreadsHere {
  readonly asked: ConversationAsked;
  readonly drawn: boolean;
  readonly newPage: boolean;
  readonly route: IssueRoute;
  readonly works: boolean;
}

function useDrawnHere(pathname: string, search: string): DrawnHere | undefined {
  const route = parseIssuePath(pathname, search);
  const key = route?.key;
  const asked = useConversationAsked(search);
  const onEveryIssue = useThreadsOnEveryIssue();
  const issue = useQuery({ ...pageIssueRead(key, onEveryIssue, issueHere), enabled: false }).data;
  const tree = useQuery({
    ...conversationTreeQuery(key ?? ""),
    enabled: false,
    select: treeHere,
  }).data;
  const unsaved = useUnsavedLine(key);
  if (route === undefined) return undefined;
  const works = worksInTree(issue, tree?.works);
  const stands = works || unsaved;
  const drawn = conversationTreeDrawn(asked, issue, stands, tree?.filled);
  const threads = threadsShown(search, drawn, onEveryIssue);
  const answered =
    issue === undefined
      ? undefined
      : conversationTreeAnswered(asked, issue, stands, tree?.filled, false);
  return {
    asked,
    drawn,
    newPage: onEveryIssue,
    route,
    threads,
    undecided:
      route.kind === "threads" && threadsShown(search, answered, onEveryIssue) === undefined,
    unknownToShell: unknownToShell(pathname, threads),
    works,
  };
}

export function useThreadsHere(pathname: string, search: string): ThreadsHere {
  const here = useDrawnHere(pathname, search);
  return here === undefined
    ? NO_ISSUE_HERE
    : { threads: here.threads, undecided: here.undecided, unknownToShell: here.unknownToShell };
}

export function useProjectHere(pathname: string, search: string): string | undefined {
  return useThreadsHere(pathname, search).unknownToShell ? undefined : routeProjectOf(pathname);
}

export function useConversationHere(pathname: string, search: string): ConversationHere {
  const here = useDrawnHere(pathname, search);
  const key = here?.route.key;
  const written = useQuery({
    ...pageIssueRead(key, here?.newPage === true, writtenHere),
    enabled: false,
  }).data;
  const requirement = useQuery({
    ...conversationTreeQuery(key ?? ""),
    enabled: false,
    select: holdsRequirement,
  });
  if (here === undefined) return NO_ISSUE_HERE;
  const { asked, drawn, route, threads, undecided, works } = here;
  if (route.kind === "conversation") {
    return { threads, tree: drawn, undecided, unknownToShell: here.unknownToShell };
  }
  if (!isTreeModeKind(route.kind)) {
    return { threads, tree: false, undecided, unknownToShell: here.unknownToShell };
  }
  const failed = requirement.isError && requirement.data === undefined;
  const views = conversationViewsDrawn(
    asked,
    drawn,
    works,
    written ?? true,
    requirement.data,
    failed
  );
  return { threads, tree: views === "tree", undecided, unknownToShell: here.unknownToShell };
}
