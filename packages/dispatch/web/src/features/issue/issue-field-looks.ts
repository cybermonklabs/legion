import type { IssueListPageV2 } from "@legion/contracts/dispatch-api-v2";
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { isPages } from "../../api/corrected-post";
import { heldIssueQuery, inboxQuery, projectDefaultAssigneesQuery } from "../../api/queries";
import type {
  InboxRow,
  Issue,
  IssueDetails,
  IssueSummary,
  IssueSummaryPage,
} from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import type { IssueField, IssueFieldPick } from "./issue-field-writes";

export const everyField: readonly IssueField[] = ["assignee", "due_date", "priority", "repo"];

const issueLists: readonly unknown[] = ["project", "advances", "board"];

export const inboxKey = inboxQuery().queryKey;

type IssueFields = Pick<
  Issue,
  | "assignee"
  | "due_date"
  | "priority"
  | "priority_from"
  | "repo"
  | "resolved_priority"
  | "resolved_repo"
>;

export interface Look {
  readonly fields: Partial<IssueFields>;
  readonly waiting?: ReadonlyMap<string, string | undefined>;
}

export interface Showing {
  readonly field: IssueField;
  readonly issueKey: string;
  readonly look: Look;
}

export function pickLook(pick: IssueFieldPick): Look {
  switch (pick.field) {
    case "assignee":
      return { fields: { assignee: pick.value } };
    case "due_date":
      return { fields: { due_date: pick.value } };
    case "priority":
      return { fields: { priority: pick.value } };
    case "repo":
      return {
        fields:
          pick.value === null ? { repo: null } : { repo: pick.value, resolved_repo: pick.value },
      };
  }
}

export function issueLook(field: IssueField, issue: Partial<IssueFields>): Look {
  switch (field) {
    case "assignee":
      return { fields: { assignee: issue.assignee } };
    case "due_date":
      return { fields: { due_date: issue.due_date } };
    case "priority":
      return {
        fields: {
          priority: issue.priority,
          priority_from: issue.priority_from,
          resolved_priority: issue.resolved_priority,
        },
      };
    case "repo":
      return { fields: { repo: issue.repo, resolved_repo: issue.resolved_repo } };
  }
}

function inboxRows(client: QueryClient): InboxRow[] {
  return client
    .getQueriesData<InboxRow[]>({ queryKey: inboxKey })
    .flatMap(([, rows]) => (Array.isArray(rows) ? rows : []));
}

function pickedFields({
  assignee,
  due_date,
  priority,
  priority_from,
  repo,
  resolved_priority,
  resolved_repo,
}: IssueFields): IssueFields {
  return { assignee, due_date, priority, priority_from, repo, resolved_priority, resolved_repo };
}

const answerNames: readonly string[] = [
  "key",
  "assignee",
  "priority",
  "repo",
  "priority_from",
  "resolved_priority",
  "resolved_repo",
];

type IssueAnswer = Pick<Issue, "key"> &
  Omit<IssueFields, "due_date"> &
  Partial<Pick<IssueFields, "due_date"> & Pick<Issue, "updated_at">>;

export function issueAnswer(answer: unknown): IssueAnswer | undefined {
  if (typeof answer !== "object" || answer === null) return undefined;
  const carried = answerNames.every((name) => Object.hasOwn(answer, name));
  if (!carried || typeof Reflect.get(answer, "key") !== "string") return undefined;
  return answer as IssueAnswer;
}

function waitingOf(rows: readonly InboxRow[]): ReadonlyMap<string, string | undefined> {
  return new Map(rows.map((each) => [each.id, each.waiting_on_person]));
}

function inboxLook(rows: readonly InboxRow[]): Look | undefined {
  const [row] = rows;
  if (row === undefined) return undefined;
  const { issue, priority, priority_from, resolved_priority } = row;
  const priorities = { priority, priority_from, resolved_priority };
  return {
    fields: issue === undefined ? priorities : { ...priorities, assignee: issue.assignee },
    waiting: waitingOf(rows),
  };
}

export function fieldLook(look: Look, field: IssueField): Look | undefined {
  if (!Object.hasOwn(look.fields, field)) return undefined;
  const cut = issueLook(field, look.fields);
  return field === "assignee" ? { ...cut, waiting: look.waiting } : cut;
}

function lookOf(
  field: IssueField,
  issue: IssueFields | undefined,
  rows: readonly InboxRow[]
): Look | undefined {
  if (issue === undefined) {
    const look = inboxLook(rows);
    return look === undefined ? undefined : fieldLook(look, field);
  }
  const look = issueLook(field, issue);
  if (field !== "assignee") return look;
  return { ...look, waiting: waitingOf(rows) };
}

function listRows(data: unknown): readonly IssueSummary[] {
  if (isPages<IssueSummaryPage | IssueListPageV2>(data)) {
    return data.pages.flatMap((page) => ("items" in page ? page.items : page.issues) ?? []);
  }
  return Array.isArray(data) ? (data as IssueSummary[]) : [];
}

function listedIssue(client: QueryClient, issueKey: string): IssueSummary | undefined {
  for (const query of client.getQueryCache().getAll()) {
    if (cacheOf(query.queryKey) !== "list") continue;
    const row = listRows(query.state.data).find((each) => each.key === issueKey);
    if (row !== undefined) return row;
  }
  return undefined;
}

export function cachedLook(
  client: QueryClient,
  { field, issueKey }: IssueFieldPick
): Look | undefined {
  // The shape the page holds, by the same rule the hover card uses: taking the narrow entry first
  // would save and restore an answer the issue has moved past, so a refused edit would put an older
  // field back on a page that holds a newer one.
  const issue =
    client.getQueryData<IssueDetails>(heldIssueQuery(client, issueKey).queryKey) ??
    listedIssue(client, issueKey);
  return lookOf(
    field,
    issue,
    inboxRows(client).filter((row) => row.issue_key === issueKey)
  );
}

/**
 * When an issue's answer was written, by the issue's own clock, for each issue an answer names.
 * Two reads of one issue can land in an order of their own, and the later request can carry the
 * older answer: a rollback that ranks them by request order would put back what the issue has
 * moved past.
 */
export function answeredMoments(queryKey: QueryKey, data: unknown): Map<string, string> {
  const moments = new Map<string, string>();
  const cache = cacheOf(queryKey);
  const [, detailOf] = queryKey;
  if (cache === "detail") {
    const answer = data as { updated_at?: unknown } | null;
    if (typeof detailOf === "string" && typeof answer?.updated_at === "string") {
      moments.set(detailOf, answer.updated_at);
    }
    return moments;
  }
  if (cache === "list") {
    for (const row of listRows(data)) {
      const at = (row as { updated_at?: unknown }).updated_at;
      if (typeof at === "string" && !moments.has(row.key)) moments.set(row.key, at);
    }
    return moments;
  }
  if (cache === "inbox" && Array.isArray(data)) {
    for (const row of data as InboxRow[]) {
      const key = row.issue_key;
      const at = (row.issue as { updated_at?: unknown } | null)?.updated_at;
      if (key !== null && typeof at === "string" && !moments.has(key)) moments.set(key, at);
    }
  }
  return moments;
}

export function answeredLooks(queryKey: QueryKey, data: unknown): Map<string, Look> {
  const looks = new Map<string, Look>();
  const cache = cacheOf(queryKey);
  const [, detailOf] = queryKey;
  if (cache === "detail") {
    if (typeof detailOf === "string" && typeof data === "object" && data !== null) {
      looks.set(detailOf, { fields: pickedFields(data as IssueDetails) });
    }
    return looks;
  }
  if (cache === "list") {
    for (const row of listRows(data)) {
      if (!looks.has(row.key)) looks.set(row.key, { fields: pickedFields(row) });
    }
    return looks;
  }
  if (cache !== "inbox" || !Array.isArray(data)) return looks;
  const rows = new Map<string, InboxRow[]>();
  for (const row of data as InboxRow[]) {
    if (row.issue_key === null) continue;
    const ofIssue = rows.get(row.issue_key);
    if (ofIssue === undefined) rows.set(row.issue_key, [row]);
    else ofIssue.push(row);
  }
  for (const [issueKey, ofIssue] of rows) {
    const look = inboxLook(ofIssue);
    if (look !== undefined) looks.set(issueKey, look);
  }
  return looks;
}

function withFields<T extends IssueFields>(issue: T, fields: Partial<IssueFields>): T {
  const names = Object.keys(fields) as (keyof IssueFields)[];
  return names.every((name) => issue[name] === fields[name]) ? issue : { ...issue, ...fields };
}

function showOnInboxRow(row: InboxRow, showing: Showing, fallback: string | undefined): InboxRow {
  if (row.issue_key !== showing.issueKey) return row;
  const { fields, waiting } = showing.look;
  if (showing.field === "priority") {
    const {
      priority,
      priority_from = row.priority_from,
      resolved_priority = row.resolved_priority,
    } = fields;
    if (priority === undefined) return row;
    return row.priority === priority &&
      row.priority_from === priority_from &&
      row.resolved_priority === resolved_priority
      ? row
      : { ...row, priority, priority_from, resolved_priority };
  }
  const { assignee } = fields;
  if (showing.field !== "assignee" || assignee === undefined || row.issue === undefined) return row;
  const moved =
    row.issue.assignee === assignee ? row : { ...row, issue: { ...row.issue, assignee } };
  if (row.asked_of !== null && row.asked_of !== undefined) return moved;
  const answered = waiting?.has(row.id) === true;
  const person = answered ? waiting?.get(row.id) : (assignee ?? fallback);
  if (!answered && person === undefined) return moved;
  return moved.waiting_on_person === person ? moved : { ...moved, waiting_on_person: person };
}

function mapRows<R>(rows: readonly R[], change: (row: R) => R): readonly R[] {
  let next: R[] | undefined;
  for (const [index, row] of rows.entries()) {
    const after = change(row);
    if (next === undefined && after !== row) next = rows.slice(0, index);
    next?.push(after);
  }
  return next ?? rows;
}

function defaultAssignee(client: QueryClient, issueKey: string): string | undefined {
  const project = issueProject(issueKey);
  return client
    .getQueryData(projectDefaultAssigneesQuery().queryKey)
    ?.find((entry) => entry.project === project)?.assignee;
}

export function cacheOf(queryKey: QueryKey): "detail" | "inbox" | "list" | undefined {
  const [head, second] = queryKey;
  // The new issue page holds its issue under the whole-issue key, so a field shown before its
  // write answers has to reach that read as well as the narrow one.
  if (head === "issue" && (queryKey.length === 2 || queryKey[2] === "full")) return "detail";
  if (head === "issues" && issueLists.includes(second)) return "list";
  return head === inboxKey[0] ? "inbox" : undefined;
}

export function shownOn(
  client: QueryClient,
  queryKey: QueryKey,
  data: unknown,
  showings: readonly Showing[]
): unknown {
  if (data === undefined || showings.length === 0) return data;
  const cache = cacheOf(queryKey);
  if (cache === "detail") {
    return showings.reduce(
      (issue, showing) =>
        showing.issueKey === queryKey[1] ? withFields(issue, showing.look.fields) : issue,
      data as IssueDetails
    );
  }
  if (cache === "list") {
    const shown = <R extends IssueSummary>(rows: readonly R[]) =>
      mapRows(rows, (row) =>
        showings.reduce(
          (issue, showing) =>
            showing.issueKey === issue.key ? withFields(issue, showing.look.fields) : issue,
          row
        )
      );
    if (isPages<IssueSummaryPage | IssueListPageV2>(data)) {
      const pages = mapRows(data.pages, (page) => {
        if ("items" in page) {
          const rows = page.items ?? [];
          const items = shown(rows);
          return items === rows ? page : { ...page, items: [...items] };
        }
        const rows = page.issues ?? [];
        const issues = shown(rows);
        return issues === rows ? page : { ...page, issues: [...issues] };
      });
      return pages === data.pages ? data : { ...data, pages };
    }
    if (Array.isArray(data)) return shown(data as IssueSummary[]);
    return data;
  }
  if (!Array.isArray(data)) return data;
  if (cache === "inbox") {
    const fallbacks = showings.map((showing) =>
      showing.field === "assignee" ? defaultAssignee(client, showing.issueKey) : undefined
    );
    return mapRows(data as InboxRow[], (row) =>
      showings.reduce(
        (shown, showing, index) => showOnInboxRow(shown, showing, fallbacks[index]),
        row
      )
    );
  }
  return data;
}
