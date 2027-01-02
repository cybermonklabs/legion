import type { AskListV2, AskThread, AskV2, OpenAskOwner } from "@legion/contracts/dispatch-api-v2";
import type { AsOfRead } from "./dispatch-http";

export type AskListPage = AskListV2 & { readonly next?: string | null };

export interface AskRead extends AskThread {
  readonly ask: Omit<AskV2, "thread">;
}

export function askReadOf({ thread, ...ask }: AskV2 & { readonly thread: AskThread }): AskRead {
  return { ask, ...thread };
}

export interface OpenAsk {
  readonly id: AskV2["id"];
  readonly ref: AskV2["ref"];
  readonly question?: AskV2["question"];
  readonly kind: AskV2["kind"];
  readonly urgency?: AskV2["urgency"];
  readonly created_at: AskV2["created_at"];
  readonly age_seconds: number;
  readonly priority: AskV2["priority"];
  readonly resolved_priority: AskV2["resolved_priority"];
  readonly priority_from: AskV2["priority_from"];
  readonly owner: OpenAskOwner;
  readonly last_reply: AskV2["last_reply"];
  readonly waiting_on?: AskV2["waiting_on"];
  readonly waiting_on_person?: AskV2["waiting_on_person"];
}

export interface OpenAsks {
  readonly as_of: string;
  readonly count: number;
  readonly asks: readonly OpenAsk[];
}

function placeOf({ id, ref, issue, document }: AskV2): Pick<OpenAsk, "owner" | "ref"> {
  if (issue !== null) return { owner: { issue }, ref: `/issues/${issue.key}/asks/${id}` };
  if (document === null) return { owner: {}, ref };
  const { project, slug } = document;
  return { owner: { document }, ref: `/projects/${project}/documents/${slug}?ask=${id}` };
}

const rank = ({ resolved_priority: priority }: AskV2): number => priority ?? Number.MAX_VALUE;

export function openAsksOf(rows: readonly AskV2[], asOf: string): OpenAsks {
  const readAt = Date.parse(asOf);
  const asks = [...rows]
    .sort((left, right) => rank(left) - rank(right))
    .map((row) => ({
      id: row.id,
      ...placeOf(row),
      question: row.question,
      kind: row.kind,
      urgency: row.urgency,
      created_at: row.created_at,
      age_seconds: Math.max(0, Math.floor((readAt - Date.parse(row.created_at)) / 1000)),
      priority: row.priority,
      resolved_priority: row.resolved_priority,
      priority_from: row.priority_from,
      last_reply: row.last_reply,
      waiting_on: row.waiting_on,
      waiting_on_person: row.waiting_on_person,
    }));
  return { as_of: asOf, count: asks.length, asks };
}

const PRINTED_OF_OPEN_ASK: readonly (keyof OpenAsk)[] = ["question", "waiting_on_person"];

export function openAsksRead(read: AsOfRead): AsOfRead {
  return {
    asOf: read.asOf,
    answeredAt: (cut) => read.answeredAt?.(cut),
    absent: (pointers) =>
      read.absent?.(
        pointers.filter((pointer) =>
          PRINTED_OF_OPEN_ASK.some((member) => pointer.endsWith(`/${member}`))
        )
      ),
  };
}
