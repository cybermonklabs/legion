import type { InboxRow } from "@legion/contracts";
import type { SessionAskCount } from "@legion/contracts/dispatch-api-v2";

export type NeedsYouBySession = ReadonlyMap<string, number>;

export function tallyBySession(
  asks: readonly InboxRow[],
  keep: (ask: InboxRow) => boolean = () => true
): Map<string, number> {
  const counts = new Map<string, number>();
  for (const ask of asks) {
    if (ask.author.kind !== "session" || !keep(ask)) continue;
    counts.set(ask.author.id, (counts.get(ask.author.id) ?? 0) + 1);
  }
  return counts;
}

export interface SessionTallies {
  readonly issueKeys: ReadonlyMap<string, readonly string[]>;
  readonly waitingOnAgent: ReadonlyMap<string, number>;
  readonly waitingOnYou: NeedsYouBySession;
}

export function sessionTallies(sessions: readonly SessionAskCount[]): SessionTallies {
  return {
    issueKeys: new Map(sessions.map((entry) => [entry.session_id, entry.issue_keys ?? []])),
    waitingOnAgent: new Map(sessions.map((entry) => [entry.session_id, entry.waiting_on_agent])),
    waitingOnYou: new Map(sessions.map((entry) => [entry.session_id, entry.waiting_on_you])),
  };
}
