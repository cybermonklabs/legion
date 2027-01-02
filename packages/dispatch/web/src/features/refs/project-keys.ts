import type { Project } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { useContext } from "react";
import { projectsQuery } from "../../api/queries";
import { issueProject } from "../../lib/issue-key";
import { ReferenceReadsHeld } from "./reference-reads-held";

const PROJECTS_PENDING: ReadonlySet<string> = new Set();

let lastKeys: ReadonlySet<string> | undefined;

function projectKeys(projects: readonly Project[]): ReadonlySet<string> {
  const keys = new Set(projects.map((project) => project.key));
  if (lastKeys?.size === keys.size && [...keys].every((key) => lastKeys?.has(key))) {
    return lastKeys;
  }
  lastKeys = keys;
  return keys;
}

export function useProjectKeys(fetchProjects = false): ReadonlySet<string> | undefined {
  const projects = useQuery({
    ...projectsQuery(),
    enabled: fetchProjects,
    select: projectKeys,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  const pending = projects.fetchStatus === "fetching" || (fetchProjects && projects.isPending);
  return projects.data ?? (pending ? PROJECTS_PENDING : undefined);
}

/** Holds the project list where a check-in's report stands: a phone's shut drawer and a hidden
 *  sidebar draw no list, and without one every key-shaped word (SHA-256, UTF-8) in the report is
 *  read as an issue and asks Dispatch for a summary that is not there. A page with no check-in
 *  reads nothing of its own. Nothing redraws when the list changes; the readers above take it
 *  from the cache. */
export function useHoldProjectKeys(): void {
  useQuery({ ...projectsQuery(), notifyOnChangeProps: [] });
}

export function keyMayNameIssue(key: string, projects: ReadonlySet<string> | undefined): boolean {
  return projects === undefined || projects.has(issueProject(key));
}
