import type { ProjectV2 } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import { useContext } from "react";
import { projectsQuery } from "../../api/queries";
import { issueProject } from "../../lib/issue-key";
import { ReferenceReadsHeld } from "./reference-reads-held";

const PROJECTS_PENDING: ReadonlySet<string> = new Set();

let lastKeys: ReadonlySet<string> | undefined;

function projectKeys(projects: readonly ProjectV2[]): ReadonlySet<string> {
  const keys = new Set(projects.map((project) => project.key));
  if (lastKeys?.size === keys.size && [...keys].every((key) => lastKeys?.has(key))) {
    return lastKeys;
  }
  lastKeys = keys;
  return keys;
}

export function useProjectKeys(): ReadonlySet<string> | undefined {
  const projects = useQuery({
    ...projectsQuery(),
    enabled: false,
    select: projectKeys,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  return projects.data ?? (projects.fetchStatus === "fetching" ? PROJECTS_PENDING : undefined);
}

export function keyMayNameIssue(key: string, projects: ReadonlySet<string> | undefined): boolean {
  return projects === undefined || projects.has(issueProject(key));
}
