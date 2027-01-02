import type { IssueNeedsMember, IssueWith } from "../dispatch-http";
import type { IssueNeedsAnswer } from "../dispatch-write-rows";

export function refuseUnsavedRepository(
  verb: "created" | "updated" | "already holds",
  issue: { readonly key: string; readonly repo?: string | null },
  repo: string | undefined
): void {
  if (repo === undefined || issue.repo !== undefined) return;
  const lost = repo === "" ? "the repository was not cleared" : `${repo} was not saved`;
  throw new Error(
    `Dispatch ${verb} ${issue.key} without its repository: this Dispatch server predates repository fields, so ${lost}; upgrade the server`
  );
}

export function refuseUnsavedDueDate(
  verb: "created" | "updated" | "already holds",
  issue: { readonly key: string; readonly due_date?: string | null },
  dueDate: string | null | undefined
): void {
  if (dueDate === undefined || issue.due_date !== undefined) return;
  const clears = dueDate === null || dueDate === "";
  if (clears && verb !== "updated") return;
  const lost = clears ? "the due date was not cleared" : `${dueDate} was not saved`;
  throw new Error(
    `Dispatch ${verb} ${issue.key} without its due date: this Dispatch server predates due dates, so ${lost}; upgrade the server`
  );
}

export const NO_STATE_WRITE =
  "this Dispatch has no PUT /api/v2/issues/{key}/state, the write that stores a reason with its close, so the close did not take effect and this call stored no reason. If no release is in progress, upgrade the server";

export function refuseServerWithoutAdvances(issue: IssueWith): void {
  if (issue.advances_revision !== undefined) return;
  throw new Error(
    `Dispatch read ${issue.key} without its advances: this Dispatch server predates priorities, so nothing was sent; upgrade the server`
  );
}

export function refuseServerWithoutDueDate(issue: IssueWith): void {
  if (issue.due_date !== undefined) return;
  throw new Error(
    `Dispatch read ${issue.key} without its due date: this Dispatch server predates due dates, so nothing was sent; upgrade the server`
  );
}

function unplaced(under: string | undefined, respondsTo: string | undefined): string | undefined {
  const [field, place] =
    under !== undefined
      ? ["under", `under ${under}`]
      : respondsTo !== undefined
        ? ["responds_to", `beside ${respondsTo}`]
        : [];
  return field === undefined
    ? undefined
    : `without its place ${place}: this Dispatch server predates ${field} and wrote it at the top of the issue; upgrade the server`;
}

export function refuseUnplacedComment(
  comment: {
    readonly id: string;
    readonly under?: string | null;
    readonly ask_id?: string | null;
    readonly reply_to?: string | null;
  },
  under: string | undefined,
  respondsTo: string | undefined
): void {
  const lost = unplaced(under, respondsTo);
  if (
    lost === undefined ||
    comment.under != null ||
    comment.ask_id != null ||
    comment.reply_to != null
  )
    return;
  throw new Error(`Dispatch posted comment ${comment.id} ${lost}`);
}

export function unmarkedNoteLines(
  comment: { readonly note?: boolean | undefined },
  note: boolean
): string[] {
  if (!note || comment.note === true) return [];
  return [
    "This Dispatch server predates note, so the comment has no mark: unless it names a person, it stands under Agents in the issue's Conversation, not under All. To reach a person, name them with dispatch comment --mention-person <login>.",
  ];
}

export function refuseUnplacedAsk(
  ask: { readonly id: string; readonly under?: string | null },
  under: string | undefined,
  respondsTo: string | undefined
): void {
  const lost = unplaced(under, respondsTo);
  if (lost === undefined || ask.under != null) return;
  throw new Error(`Dispatch opened ask ${ask.id} ${lost}`);
}

export function needsChangeFrom(
  command: string,
  issue: { readonly key: string } & IssueNeedsAnswer,
  member: IssueNeedsMember
): NonNullable<IssueNeedsAnswer["needs_change"]> {
  if (issue.needs_change !== undefined) return issue.needs_change;
  throw new Error(
    `Dispatch answered ${issue.key} without needs_change: this Dispatch server is older than dispatch ${command} and did not take ${member}, so the links of ${issue.key} did not change; upgrade the server`
  );
}
