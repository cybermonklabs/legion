import type { IssueDetails } from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { usePageAddress } from "../../lib/page-address";
import { useThreadsHere } from "../conversation-tree/tree-here";
import { projectArtifactQuery } from "../document/useProjectArtifact";
import { useIssuePageChoice } from "../issue-page/choice";
import {
  buildIssuePath,
  buildProjectPath,
  documentRouteOf,
  parseIssuePath,
} from "../refs/page-routes";

export const RECENT_LIMIT = 8;

export interface RecentItem {
  label: string;
  path: string;
}

function storageKey(login: string): string {
  return userPreferenceStorageKey(login, "search.recents");
}

function storedItems(value: string | null): RecentItem[] {
  if (value === null) {
    return [];
  }
  try {
    const parsed: unknown = JSON.parse(value);
    if (!Array.isArray(parsed)) {
      return [];
    }
    return parsed.filter(
      (item): item is RecentItem =>
        typeof item === "object" &&
        item !== null &&
        typeof (item as RecentItem).label === "string" &&
        typeof (item as RecentItem).path === "string"
    );
  } catch {
    return [];
  }
}

export function readRecents(login: string | undefined): RecentItem[] {
  return login === undefined
    ? []
    : storedItems(window.localStorage.getItem(storageKey(login))).slice(0, RECENT_LIMIT);
}

export function recordRecent(login: string | undefined, item: RecentItem): void {
  if (login === undefined) {
    return;
  }
  const kept = [item, ...readRecents(login).filter((older) => older.path !== item.path)].slice(
    0,
    RECENT_LIMIT
  );
  try {
    window.localStorage.setItem(storageKey(login), JSON.stringify(kept));
  } catch {}
}

const titleOf = (issue: IssueDetails): string => issue.title;
const nameOf = (artifact: ArtifactV2): string => artifact.name;

export function useRecordRecents(): void {
  const login = useQuery(whoAmIQuery()).data?.login;
  const address = usePageAddress();
  const newPage = useIssuePageChoice()[0] === "outline";
  const here = useThreadsHere(address.pathname, address.search);
  const issueRoute = here.unknownToShell
    ? undefined
    : parseIssuePath(address.pathname, address.search);
  const issueKey = issueRoute?.key;
  const undecided = here.undecided;
  const documentRoute = documentRouteOf(address.pathname, address.search);
  const issueTitle = useQuery({
    ...issueQuery(issueKey, newPage),
    enabled: issueKey !== undefined,
    select: titleOf,
  }).data;
  const documentName = useQuery({ ...projectArtifactQuery(documentRoute), select: nameOf }).data;
  const documentProject = documentRoute?.project;
  const documentSlug = documentRoute?.slug;

  useEffect(() => {
    if (issueKey !== undefined) {
      if (undecided) return;
      recordRecent(login, {
        label: issueTitle === undefined ? issueKey : `${issueKey} ${issueTitle}`,
        path: buildIssuePath({ key: issueKey, kind: "issue" }),
      });
      return;
    }
    if (documentProject !== undefined && documentSlug !== undefined) {
      recordRecent(login, {
        label: documentName ?? documentSlug,
        path: buildProjectPath({
          kind: "document",
          project: documentProject,
          slug: documentSlug,
        }),
      });
    }
  }, [documentName, documentProject, documentSlug, issueKey, issueTitle, login, undecided]);
}
