import type { IssueRows } from "../../../shared/issue-rows";
import { readTreeTexts } from "./answers";
import { type DispatchGet, type GitHubGraphql, type GitHubRest, readTree } from "./collect";
import type { IssueRecord } from "./dispatch";
import type { PullRecord } from "./github";
import { type Deploy, productionPrograms, readDeploys } from "./installs";
import { milestonesOf, type NoteSource, readNotes } from "./notes";
import { readPlanTasks } from "./plan";
import { issueRows, type RowsInput, type TranscriptSpan } from "./rows";
import { type Visibility, visibleInputs } from "./visible";

/** Every record the rows are built from, in a form that JSON keeps. */
export type SavedRecords = Omit<RowsInput, "issues" | "pulls" | "sessionLink" | "sessionSpans"> & {
  issues: [string, IssueRecord][];
  pulls: [string, PullRecord][];
  sessionSpans?: [string, TranscriptSpan[]][];
};

/**
 * The rows of a tree's records as `visibility` lets a reader see them. An agent row opens the
 * session in Activity's timeline of the tree, at the issue the session wrote on most, from a
 * window of whole hours; the address names the session's host when the records do.
 */
export function shownRows(records: SavedRecords, visibility: Visibility): IssueRows {
  const { sessionSpans, ...rest } = records;
  const input = visibleInputs(
    {
      ...rest,
      issues: new Map(records.issues),
      pulls: new Map(records.pulls),
      ...(sessionSpans && { sessionSpans: new Map(sessionSpans) }),
    },
    visibility
  );
  return issueRows({
    ...input,
    sessionLink: ({ id, host, issue, from, to }) =>
      `/timeline?${new URLSearchParams({ root: records.root, from, to, issue, ...(host ? { host } : {}), session: id })}`,
  });
}

export type RecordsReader = {
  dispatch: DispatchGet;
  github: GitHubGraphql;
  rest: GitHubRest;
  cacheDir: string;
  origin?: string;
  /** Takes every pull request record in the cache as read, and asks GitHub only for the rest. */
  savedPulls?: boolean;
  /** The Dispatch file of the root's milestones, `ISSUE-1:file-name-{key}`; null reads none. */
  milestones: NoteSource | null;
  onProgress: (words: string) => void;
  /** Once it aborts, no new read starts and a failed read throws its reason. */
  signal?: AbortSignal;
  now?: () => number;
};

/**
 * Reads an issue's tree from Dispatch and GitHub: its issues, their pull requests and comments,
 * the root's plan, milestones and production deploys. What it could not read is in `unknowns`.
 */
export async function readRecords(root: string, reader: RecordsReader): Promise<SavedRecords> {
  const { dispatch, origin, onProgress, signal } = reader;
  const records = await readTree(root, {
    dispatch,
    github: reader.github,
    rest: reader.rest,
    cacheDir: reader.cacheDir,
    origin,
    savedPulls: reader.savedPulls ?? false,
    onProgress,
    signal,
  });
  const repository = records.issues.get(root)?.repository ?? null;
  const { texts, unread } = await readTreeTexts(records, dispatch, origin, signal, onProgress);
  signal?.throwIfAborted();
  const plan = await readPlanTasks(dispatch, root, repository);
  onProgress(`Read ${plan.tasks.length} plan tasks from ${plan.versions} versions of the plan`);
  signal?.throwIfAborted();
  const notes = await readNotes(root, dispatch, reader.milestones, origin);
  let deploys: Deploy[] | null = null;
  const deployUnknowns: { what: string; reason: string }[] = [];
  if (repository)
    try {
      signal?.throwIfAborted();
      deploys = await readDeploys(dispatch, repository, productionPrograms);
    } catch (error) {
      if (signal?.aborted) throw error;
      deployUnknowns.push({
        what: "Production deploys",
        reason: error instanceof Error ? (error.message.split("\n")[0] ?? "") : String(error),
      });
    }
  return {
    root,
    now: (reader.now ?? Date.now)(),
    issues: [...records.issues],
    pulls: [...records.pulls],
    texts: texts.length > 0 || unread.size === 0 ? texts : null,
    tasks: plan.tasks,
    milestones: notes.milestones ? milestonesOf(notes.milestones, origin) : null,
    deploys,
    unknowns: [
      ...records.unknowns,
      ...[...unread].map(([issue, reason]) => ({ what: `The comments of ${issue}`, reason })),
      ...(plan.unknown ? [plan.unknown] : []),
      ...(reader.milestones ? notes.unknowns : []),
      ...deployUnknowns,
    ],
  };
}
