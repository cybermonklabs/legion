import type { CheckInReminderView } from "@legion/contracts/dispatch-api-v2";

export interface TimedTurn {
  readonly id: string;
  readonly created_at: string;
}

export type CheckInLines = ReadonlyMap<string, readonly CheckInReminderView[]>;

export const NO_CHECK_IN_LINES: CheckInLines = new Map();

export function checkInLinesByTurn(
  turns: readonly TimedTurn[],
  reminders: readonly CheckInReminderView[]
): CheckInLines {
  const ordered = [...turns].sort(
    (one, other) => Date.parse(one.created_at) - Date.parse(other.created_at)
  );
  const first = ordered[0];
  if (first === undefined || reminders.length === 0) return NO_CHECK_IN_LINES;
  const lines = new Map<string, CheckInReminderView[]>();
  const byTime = [...reminders].sort(
    (one, other) => Date.parse(one.recorded_at) - Date.parse(other.recorded_at)
  );
  for (const reminder of byTime) {
    const at = Date.parse(reminder.recorded_at);
    let under = first;
    for (const turn of ordered) {
      if (Date.parse(turn.created_at) > at) break;
      under = turn;
    }
    const filed = lines.get(under.id);
    if (filed === undefined) lines.set(under.id, [reminder]);
    else filed.push(reminder);
  }
  return lines;
}
