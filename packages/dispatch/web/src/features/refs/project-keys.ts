import { useQuery } from "@tanstack/react-query";
import { useContext } from "react";

import { projectsQuery } from "../../api/queries";
import type { Project } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { ReferenceReadsHeld } from "./reference-reads-held";

/**
 * Which bare issue keys a reader of a text asks Dispatch about. A word of prose shaped like an
 * issue key - `UTF-16`, `SHA-256` - names an issue only where its prefix is a project. Where the
 * page already holds its project list (the sidebar reads it, `GET /api/v1/projects`, every
 *  project there is), a key of no project is asked nothing and stays the words written. While
 *  that list is on its way, bare keys wait for it; without a list or a pending read they ask.
 * The rule is shared by the rendered body and the plain-text projection.
 */

const PROJECTS_PENDING: ReadonlySet<string> = new Set();

/** The key set `projectKeys` answered last. */
let lastKeys: ReadonlySet<string> | undefined;

/** The keys of a project list: the set it answered last while the list names the same keys. A
 *  reader is drawn again whenever its selected data is another object, and every body on the
 *  page reads this, so a read of the list that changes a project's other fields - its counts, its
 *  settings - draws no body again. */
function projectKeys(projects: readonly Project[]): ReadonlySet<string> {
  const keys = new Set(projects.map((project) => project.key));
  if (lastKeys?.size === keys.size && [...keys].every((key) => lastKeys?.has(key))) {
    return lastKeys;
  }
  lastKeys = keys;
  return keys;
}

/** The keys the project list holds, empty while the first read is pending, and otherwise
 *  undefined if no list is available. The reader never fetches the list. Under `ReferenceReadsHeld`
 *  the observer stays unsubscribed and reads the list the cache holds as it renders: a thousand
 *  bodies each subscribing to it would cost the page a scan of every observer the list already
 *  has, each time one more subscribes. */
export function useProjectKeys(): ReadonlySet<string> | undefined {
  const projects = useQuery({
    ...projectsQuery(),
    enabled: false,
    select: projectKeys,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  return projects.data ?? (projects.fetchStatus === "fetching" ? PROJECTS_PENDING : undefined);
}

/** Whether a bare issue key may name an issue, and so is worth a read: its prefix is a project
 *  `projects` holds, or the page holds no project list. */
export function keyMayNameIssue(key: string, projects: ReadonlySet<string> | undefined): boolean {
  return projects === undefined || projects.has(issueProject(key));
}
