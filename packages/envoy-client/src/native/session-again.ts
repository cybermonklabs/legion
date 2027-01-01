import { entriesOf, finishGiven, nextGiven, openGiven, takeGivenWord } from "./given-again";
import type { HostWord } from "./host";
import { messageItem, readSessionCopy } from "./read-session-copy";
import type { Entry } from "./row";
import { awaitsText } from "./session-ci";
import { later, type Session, type Turn, update } from "./session-state";

/** @internal All that the host has or can get, ordinary mail and mail given again. */
export const allEntries = ({
  again,
  row,
}: Session): { readonly entries: readonly Entry<unknown>[] } => ({
  entries: [...row.entries, ...entriesOf(again)],
});

/** @internal Gives the next message that was given again, where the ordinary mail has none to give and a call of the host is free.
 * A copy that this host cannot be shown is finished without it. */
export function giveAgain(turn: Turn): void {
  for (;;) {
    (globalThis as { spin?: (n: string, d?: () => unknown) => void }).spin?.("giveAgain");
    const { again, capabilities, name, row } = turn.state;
    const { next, at } = nextGiven(again, turn.now);
    later(turn, at);
    if (next === undefined) return;
    const { ciWithoutText, item: mail, key } = next;
    const reading =
      mail.kind === "project_removed" ? undefined : readSessionCopy(name, mail, capabilities);
    if (reading?.kind !== "message") {
      update(turn, { again: finishGiven(again, key) });
      turn.due.push(turn.now);
      continue;
    }
    if (reading.reference !== undefined && ciWithoutText === undefined) {
      if (awaitsText(turn, key, mail, reading.reference)) return;
      continue;
    }
    const call = row.calls + 1;
    update(turn, {
      row: { ...row, calls: call },
      again: openGiven(again, next, call, turn.now),
    });
    const item = {
      ...messageItem(name, reading),
      ...(ciWithoutText === undefined ? {} : { ciWithoutText }),
      givenAgain: true,
      givenAt: mail.given_at,
    } as const;
    turn.acts.push({ kind: "give", call, item });
    return;
  }
}

/** @internal Whether this was the host's word on a message that was given again. */
export function wordAgain(turn: Turn, call: number, word: HostWord): boolean {
  const { again: before, calls } = turn.state;
  const again = takeGivenWord(before, { call, word }, turn.now, calls);
  if (again === undefined) return false;
  update(turn, { again });
  return true;
}
