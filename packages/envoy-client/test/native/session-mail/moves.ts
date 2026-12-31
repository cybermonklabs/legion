import type { SessionListChange } from "@legion/contracts/envoy-native";
import type { ServiceState, SessionRecord } from "./types";

type Asked = Pick<SessionListChange, "start" | "add" | "remove" | "saved" | "path_change_saved">;

/** @internal What a stored start owes the session from the old path. */
export interface OldPath {
  /** @internal The host saves this word with the answer, and a start that has it is owed nothing more. */
  readonly word: string;
  /** @internal The topics that the answer has to account for: none of these has the call named itself. */
  readonly topics: readonly string[];
}

/** @internal Whether the list that comes next is the first one after the session's move. A list that names the move says no, and so
 * does the session's record once that list stands. Where the record is lost, the newest copy or the saved word can still tell,
 * but a word from another log does not count. */
export function isFirstAfterMove(
  { log, records, mailboxes, cameBy }: ServiceState,
  session: string,
  { place_set_for, first_list_open }: SessionRecord,
  { path_change_saved }: Pick<Asked, "path_change_saved">
): boolean {
  const came_by = cameBy.get(session);
  const lists = [log, records].map((store) => store.lists.get(session)?.list.came_by);
  if (came_by === undefined || lists.includes(came_by)) return false;
  if (place_set_for === came_by) return first_list_open === true;
  const newest = mailboxes.entries.get(session)?.at(-1);
  return newest?.came_by !== came_by && path_change_saved !== `${came_by}.${log.id}`;
}

export function oldPathOf(
  { log, cameBy, oldTopics, settings }: ServiceState,
  session: string,
  { start, add, remove, saved, path_change_saved }: Asked
): OldPath | undefined {
  const came_by = cameBy.get(session);
  if (!start || came_by === undefined || !settings.canReadMoves) return undefined;
  const isTold = path_change_saved?.startsWith(`${came_by}.`) === true;
  const named = [...add, ...remove, ...saved];
  const topics = isTold ? [] : (oldTopics.get(session) ?? []);
  return {
    word: `${came_by}.${log.id}`,
    topics: topics.filter((topic) => !named.includes(topic)),
  };
}
