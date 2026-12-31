import type { AskWithTrees } from "@legion/contracts";
import type { AskListV2, AskThread, AskV2, OpenAskOwner } from "@legion/contracts/dispatch-api-v2";
import { everyRow } from "@legion/contracts/whole-list";
import type { AsOfRead } from "./dispatch-http";

export type AskRow = AskV2 | AskWithTrees;

export interface AskReadV2 extends AskThread {
  readonly ask: AskV2;
}

export function askReadOf({ thread, ...ask }: AskV2 & { readonly thread: AskThread }): AskReadV2 {
  return { ask, ...thread };
}

export interface OpenAsk {
  readonly id: string;
  readonly ref: string;
  readonly kind: string;
  readonly question?: string | undefined;
  readonly age_seconds: number;
  readonly priority: number | null;
  readonly resolved_priority: number | null;
  readonly priority_from: string | null;
  readonly owner: OpenAskOwner;
  readonly last_reply: AskV2["last_reply"];
  readonly waiting_on?: string | undefined;
  readonly waiting_on_person?: string | undefined;
}

export interface OpenAsks {
  readonly as_of: string;
  readonly count: number;
  readonly asks: readonly OpenAsk[];
}

interface OpenAskRows {
  readonly rows: readonly AskV2[];
  readonly asOf: string;
  readonly personLeftOut: boolean;
}

function placeOf({ id, ref, issue, document }: AskV2): Pick<OpenAsk, "owner" | "ref"> {
  if (issue !== null) return { owner: { issue }, ref: `/issues/${issue.key}/asks/${id}` };
  if (document === null) return { owner: {}, ref };
  const { project, slug } = document;
  return { owner: { document }, ref: `/projects/${project}/documents/${slug}?ask=${id}` };
}

const rank = ({ resolved_priority: priority }: OpenAsk): number =>
  priority ?? Number.MAX_SAFE_INTEGER;

function openAsksOf({ rows, asOf, personLeftOut }: OpenAskRows): OpenAsks {
  const readAt = Date.parse(asOf);
  const asks = rows.map(
    (row): OpenAsk => ({
      id: row.id,
      ...placeOf(row),
      kind: row.kind,
      question: row.question,
      age_seconds: Math.max(0, Math.floor((readAt - Date.parse(row.created_at)) / 1000)),
      priority: row.priority,
      resolved_priority: row.resolved_priority,
      priority_from: row.priority_from,
      last_reply: row.last_reply,
      waiting_on: row.waiting_on,
      waiting_on_person: row.waiting_on_person ?? (personLeftOut ? undefined : ""),
    })
  );
  return {
    as_of: asOf,
    count: asks.length,
    asks: asks.sort((left, right) => rank(left) - rank(right)),
  };
}

interface OpenAsksPage {
  readonly sort: "created_at";
  readonly limit: number;
  readonly offset: number;
}

const PERSON = "/items/*/waiting_on_person";
const QUESTION = "/items/*/question";

export async function wholeOpenAsks(
  readPage: (page: OpenAsksPage, read: AsOfRead) => Promise<AskListV2>,
  keptChanging: string,
  read: AsOfRead
): Promise<OpenAsks> {
  let asOf = "";
  const leftOut = new Set<string>();
  const pageRead: AsOfRead = {
    asOf: read.asOf,
    absent: (pointers) => {
      for (const pointer of pointers) leftOut.add(pointer);
    },
  };
  const rows = await everyRow<AskV2>(
    async ({ limit, offset }) => {
      const answer = await readPage({ sort: "created_at", limit, offset }, pageRead);
      if (offset === 0) asOf = answer.as_of;
      return answer;
    },
    (row) => row.id,
    keptChanging
  );
  read.answeredAt?.(asOf);
  const named = [PERSON, QUESTION].filter((pointer) => leftOut.has(pointer));
  if (named.length > 0) read.absent?.(named);
  return openAsksOf({ rows, asOf, personLeftOut: leftOut.has(PERSON) });
}
