import { useQuery } from "@tanstack/react-query";
import { useContext } from "react";

import { projectsQuery } from "../../api/queries";
import type { Project } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { ReferenceReadsHeld } from "./reference-reads-held";

let lastKeys: ReadonlySet<string> | undefined;

function projectKeys(projects: readonly Project[]): ReadonlySet<string> {
  const keys = new Set(projects.map((project) => project.key));
  if (lastKeys?.size === keys.size && [...keys].every((key) => lastKeys?.has(key))) {
    return lastKeys;
  }
  lastKeys = keys;
  return keys;
}

export function useProjectKeys(): ReadonlySet<string> | undefined {
  return useQuery({
    ...projectsQuery(),
    enabled: false,
    select: projectKeys,
    subscribed: !useContext(ReferenceReadsHeld),
  }).data;
}

export function keyMayNameIssue(key: string, projects: ReadonlySet<string> | undefined): boolean {
  return projects === undefined || projects.has(issueProject(key));
}
