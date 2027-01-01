import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import { isMailHeld } from "./follows";
import { leaveGiven } from "./given-again";
import {
  askForWords,
  hearWords,
  isBlocked,
  isRecordSaving,
  knows,
  type RemovalCopy,
  takeEarly,
  wordsToAsk,
} from "./lost-projects";
import { complete, isComplete, type Mailbox, reread } from "./mailbox";
import { allOf, inEach } from "./other-mailboxes";
import { decodeProjectRecord, type ProjectRecord } from "./project-record";
import { forgetFrom, leave } from "./row";
import { type Queued, type Session, type Turn, update } from "./session-state";

export const isOfLost = ({ follows }: Session, mail: SessionMailCopy): boolean =>
  "origin_project" in mail &&
  mail.kind !== "project_removed" &&
  isBlocked(follows.projects, mail.origin_project);

const isOwnWord =
  (name: string) =>
  (mail: SessionMailCopy): mail is RemovalCopy =>
    mail.kind === "project_removed" && mail.session === name;

/** @internal The word holds its number until the host has saved the record that names it, where it keeps one. */
export function hearRemovals(
  turn: Turn,
  copies: readonly SessionMailCopy[],
  isInTurn = !isMailHeld(turn.state.follows)
): void {
  const words = copies.filter(isOwnWord(turn.state.name));
  const { follows } = turn.state;
  update(turn, { follows: hearWords(follows, words, isInTurn) });
  if (!isInTurn) return;
  for (const { message_id: messageId, origin_project: project } of words)
    if (!knows(follows.projects, messageId))
      turn.acts.push({ kind: "project-removed", messageId, project });
  const { projects } = turn.state.follows;
  if (!projects.isKept || !isRecordSaving(turn.state.follows))
    completeWords(turn, projects.record.words ?? []);
}

/** @internal The own mailbox is read to its end for the first time since its last page that counted for nothing. */
export function hearEarly(turn: Turn): void {
  const { follows, mailbox } = turn.state;
  if (!mailbox.hasMore && !isMailHeld(follows)) update(turn, { follows: takeEarly(follows) });
}

export function recordSaved(turn: Turn, record: ProjectRecord | undefined): void {
  const known = record === undefined ? "lost" : decodeProjectRecord(record);
  if (known !== "lost") completeWords(turn, known.words ?? []);
}

function completeWords(turn: Turn, words: readonly { readonly id: string }[]): void {
  const { identities } = turn.state.mailbox;
  const open = words.filter(({ id }) => {
    const known = identities.get(id);
    return known !== undefined && known.completed === undefined;
  });
  for (const { id } of open)
    update(
      turn,
      inEach(turn.state, (one) => complete(one, id, false))
    );
}

export function signInForWords(turn: Turn): void {
  const { end, follows, up } = turn.state;
  if (!up || end !== undefined || follows.under.signingIn !== undefined) return;
  const ids = wordsToAsk(follows);
  if (ids.length === 0) return;
  update(turn, { follows: { ...follows, projects: askForWords(follows.projects, ids) } });
  turn.acts.push({ kind: "sign-in-again" });
}

/** @internal What an event has taken away leaves the row without an end, so no receipt passes it. Once a sign-in has settled the words,
 * a page from the confirmed place brings what the present rights name of it. */
export function followLosses(turn: Turn, { follows: before }: Session): void {
  const { follows } = turn.state;
  const gone = [...follows.projects.blocked].filter((one) => !isBlocked(before.projects, one));
  for (const project of gone)
    turn.acts.push({ kind: "tell", notice: { kind: "project-gone", project } });
  if (gone.length > 0) {
    const { row } = turn.state;
    const isLeft = (item: Queued): boolean => "mail" in item && isOfLost(turn.state, item.mail);
    const entries = row.entries.filter(({ item, place }) => place.kind === "open" || !isLeft(item));
    update(turn, { row: { ...row, entries } });
  }
  if (follows.projects.blocked.size > 0)
    update(turn, {
      again: leaveGiven(turn.state.again, turn.state.calls, (copy) => isOfLost(turn.state, copy)),
    });
  if (before.debts.fresh !== undefined && follows.debts.fresh === undefined) readShort(turn);
}

/** @internal The host puts off a copy of a lost project. Where new rights have begun since the host got it, no sign-in is to come that
 * reads again. */
export function putOffLost(turn: Turn, call: number, isOld: boolean): void {
  update(turn, { row: leave(turn.state.row, call) });
  if (isOld) readShort(turn);
}

function readShort(turn: Turn): void {
  if (!allOf(turn.state).some((one) => isShort(turn.state, one))) return;
  update(turn, {
    ...inEach(turn.state, reread),
    row: forgetFrom(turn.state.row, 0, (item) => "mail" in item),
  });
}

const isShort = ({ refusals, row }: Session, one: Mailbox): boolean =>
  one.reading === "stands" &&
  one.passed.some(
    ({ message_id: id }) =>
      id !== undefined &&
      !isComplete(one, id) &&
      !refusals.pending.has(id) &&
      !row.entries.some(({ key }) => key === id)
  );
