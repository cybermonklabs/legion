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
 * project there is), a key of no project is asked nothing and stays the words written; where it
 * holds none yet, every key is asked, since only its read can say. The one rule for both readers
 * of a text: a rendered body's (`useTextReferences`) and its plain-text projection's
 * (`plain-text.tsx`, `markdown-engine.ts`'s `candidateTarget`).
 */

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

/** The keys of the projects the page holds, or undefined while it holds no list: observed, and
 *  never read for this. Every body observes the one list, so under a hold (`ReferenceReadsHeld`)
 *  the observer stays unsubscribed and reads the list the cache holds as it renders: a thousand
 *  bodies each subscribing to it would cost the page a scan of every observer the list already
 *  has, each time one more subscribes. */
export function useProjectKeys(): ReadonlySet<string> | undefined {
  return useQuery({
    ...projectsQuery(),
    enabled: false,
    select: projectKeys,
    subscribed: !useContext(ReferenceReadsHeld),
  }).data;
}

/** Whether a bare issue key may name an issue, and so is worth a read: its prefix is a project
 *  `projects` holds, or the page holds no project list. */
export function keyMayNameIssue(key: string, projects: ReadonlySet<string> | undefined): boolean {
  return projects === undefined || projects.has(issueProject(key));
}
