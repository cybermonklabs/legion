import type { SessionGivenCopy } from "@legion/contracts/envoy-native";
import {
  entriesOf,
  finishGiven,
  nextGiven,
  openGiven,
  takeGivenWord,
} from "./given-again";
import type { HostWord } from "./host";
import { messageItem, readSessionCopy } from "./read-session-copy";
import type { Entry } from "./row";
import { later, type Session, type SessionItem, type Turn, update } from "./session-state";

/** @internal All that the host has or can get, ordinary mail and mail given again. */
export const allEntries = ({
  again,
  row,
}: Session): { readonly entries: readonly Entry<unknown>[] } => ({
  entries: [...row.entries, ...entriesOf(again)],
});

/** @internal A copy that this host cannot be shown is finished without it. */
function itemOf({ state }: Turn, mail: SessionGivenCopy): SessionItem | undefined {
  if (mail.kind === "project_removed") return undefined;
  const reading = readSessionCopy(state.name, mail, state.capabilities);
  if (reading.kind !== "message") return undefined;
  return { ...messageItem(state.name, reading), givenAgain: true, givenAt: mail.given_at };
}

/** @internal Gives the next message that was given again, where the ordinary mail has none to give and a call of the host is free. */
export function giveAgain(turn: Turn): void {
  for (;;) {
    const { again, row } = turn.state;
    const { next, at } = nextGiven(again, turn.now);
    later(turn, at);
    if (next === undefined) return;
    const item = itemOf(turn, next.item);
    if (item === undefined) {
      update(turn, { again: finishGiven(again, next.key) });
      turn.due.push(turn.now);
      continue;
    }
    const call = row.calls + 1;
    update(turn, {
      row: { ...row, calls: call },
      again: openGiven(again, next, call, turn.now),
    });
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
