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
  readonly id: string;
  readonly ref: string;
  readonly question?: string | undefined;
  readonly kind: string;
  readonly urgency?: string | undefined;
  readonly created_at: string;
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

const PRINTED_OF_OPEN_ASK = /\/(?:question|waiting_on_person)$/;

export function openAsksRead(read: AsOfRead): AsOfRead {
  return {
    asOf: read.asOf,
    answeredAt: (cut) => read.answeredAt?.(cut),
    absent: (pointers) =>
      read.absent?.(pointers.filter((pointer) => PRINTED_OF_OPEN_ASK.test(pointer))),
  };
}
