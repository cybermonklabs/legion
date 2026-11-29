import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";

import { isViewer } from "./event-refresh";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent } from "./types";

/**
 * The page's own writes as the live feed's events name them (the issue page's R3 and R6 of its
 * change writes, their Design's "The page's own events" and "Versions of the room"), kept for each
 * query client and issue:
 *
 * - each change write of Graph - the `PATCH` of a move, the `PATCH` that places a new row and the
 *   `DELETE` - by its key, which the write sends as `Dispatch-Write-Key` and Dispatch writes on
 *   each event the write causes (`write_key`), with whether the Decisions read holds or ties the
 *   change's node. Graph's node writes record each before it goes (`recordOwnWrite`), and Graph's
 *   new rows let the records of an issue go with Graph's outline of it (`letOwnWritesGo`): a key
 *   let go names no write of the page's, and its events read as another's. No window of time is
 *   kept.
 * - each document the page holds open in its room, while it does (`holdOpenInRoom`): the one a
 *   row's editor edits a block of (`useOpenInRoom`, `IssuePresetPanels.tsx`), and the tree
 *   document while a new row waits for its place (`new-rows.ts`' `listen`). The reader's own words
 *   reach the page through that room.
 *
 * The event feed asks which of an event's reads to leave out (`dropOwnReads`). An event is the
 * page's own only where its actor is the signed-in reader with no `act`: an agent that writes with
 * the person's own token carries `act`, and another login that sends a key it saw writes its
 * events under its own actor. With nothing recorded for the event's issue, every event reads what
 * it reads. Nothing here reads a feature of the page: the records are written from there.
 */

/** One change write of the page's own: whether the Decisions read holds or ties its node. */
interface OwnWrite {
  readonly decisions: boolean;
}

/** What the page holds of one issue. */
interface IssueRecords {
  /** Each change write of the page's own, by its key. */
  readonly writes: Map<string, OwnWrite>;
  /** Each document open in the room, by its id, with how many holders hold it open. */
  readonly open: Map<string, number>;
}

/** The family of the issue page's tree reads (`queries.ts`' `issueTreeKey`): Graph's outline,
 *  Conversation's, and each view, each under `["issue-tree", key, ...]`. */
const TREE_FAMILY = "issue-tree";

/** The family of an issue's Decisions read (`["decisions", key]`). */
const DECISIONS_FAMILY = "decisions";

const records = new WeakMap<QueryClient, Map<string, IssueRecords>>();

/** `issue`'s records under `client`, made on their first use. */
function recordsOf(client: QueryClient, issue: string): IssueRecords {
  let issues = records.get(client);
  if (issues === undefined) {
    issues = new Map();
    records.set(client, issues);
  }
  let held = issues.get(issue);
  if (held === undefined) {
    held = { open: new Map(), writes: new Map() };
    issues.set(issue, held);
  }
  return held;
}

/** Records the change write of `issue` under `key` as the page's own, before it goes: whether the
 *  Decisions read holds or ties the change's node (`decisions`). */
export function recordOwnWrite(
  client: QueryClient,
  issue: string,
  key: string,
  decisions: boolean
): void {
  recordsOf(client, issue).writes.set(key, { decisions });
}

/** Lets go every change write of `issue` the page recorded: an event of one of their keys reads
 *  as another's from now on. */
export function letOwnWritesGo(client: QueryClient, issue: string): void {
  const held = records.get(client)?.get(issue);
  if (held === undefined) return;
  held.writes.clear();
  if (held.open.size === 0) records.get(client)?.delete(issue);
}

/** Records the document `artifact` of `issue` as open in the page's room, until the answer is
 *  called; another holder of the same document keeps it open until it lets it go too. */
export function holdOpenInRoom(client: QueryClient, issue: string, artifact: string): () => void {
  const held = recordsOf(client, issue);
  held.open.set(artifact, (held.open.get(artifact) ?? 0) + 1);
  let holding = true;
  return () => {
    if (!holding) return;
    holding = false;
    const left = (held.open.get(artifact) ?? 1) - 1;
    if (left > 0) held.open.set(artifact, left);
    else held.open.delete(artifact);
    if (held.writes.size === 0 && held.open.size === 0) records.get(client)?.delete(issue);
  };
}

/** Holds the document `artifact` of `issue` open in the page's room while the caller is drawn
 *  with it (`holdOpenInRoom`); nothing where `artifact` is undefined. */
export function useOpenInRoom(issue: string, artifact: string | undefined): void {
  const client = useQueryClient();
  useEffect(
    () => (artifact === undefined ? undefined : holdOpenInRoom(client, issue, artifact)),
    [artifact, client, issue]
  );
}

/**
 * Takes out of `targets`, the reads `event` asks for (`event-refresh.ts`' `eventRefreshTargets`),
 * those the page's own write makes needless, in place, as `client`'s records say, where the
 * event's actor is the signed-in reader, `viewer`, with no `act`:
 *
 * - an event that carries the key of a change write of the page's own: every read of its issue's
 *   tree - Graph's outline, Conversation's, each view, and the matches of each target of every
 *   tree for them - and its Decisions read, unless the record says that read holds or ties the
 *   change's node. Another issue's tree, and every other read, stay.
 * - an `artifact.version` that carries no key, of a document the page holds open in its room:
 *   the two outline reads of its issue, Graph's and Conversation's, and the matches of each
 *   target of every tree for them. Each view, the Decisions read and every other read stay.
 *
 * Any other event - one of another key, by another actor or with an `act`, or of an issue the page
 * recorded nothing of - keeps every read it asks for.
 */
export function dropOwnReads(
  client: QueryClient,
  event: DispatchEvent,
  viewer: string | undefined,
  targets: RefreshTarget[]
): void {
  const { actor, issue_key: issue } = event;
  const held = issue === null ? undefined : records.get(client)?.get(issue);
  // The page's own only where the signed-in reader wrote as themself: a person, with no agent
  // acting through their token (`act`).
  const reader =
    actor.kind === "user" &&
    isViewer(actor.id, viewer) &&
    (actor.act === undefined || actor.act === null);
  if (issue === null || held === undefined || !reader) return;
  const key = event.write_key;
  if (key !== undefined) {
    const own = held.writes.get(key);
    if (own === undefined) return;
    dropTreeReads(targets, issue, false);
    if (!own.decisions) dropDecisionsRead(targets, issue);
    return;
  }
  if (event.type === "artifact.version" && held.open.has(event.payload.artifact_id)) {
    dropTreeReads(targets, issue, true);
  }
}

/**
 * Takes out of `targets` each read of `issue`'s tree, but each view where `views` says so: a
 * target of the issue's tree is taken out whole where the views go too, and else reaches the
 * views alone; a target of every tree (`["issue-tree"]`) reaches no read of the issue's tree it
 * takes out. A target of another issue's tree stays as it is. A view's key is
 * `["issue-tree", key, view]`, a version after it or none, where Graph's outline names no more
 * and Conversation's ends with its kinds.
 */
function dropTreeReads(targets: RefreshTarget[], issue: string, views: boolean): void {
  for (let at = targets.length - 1; at >= 0; at -= 1) {
    const target = targets[at];
    if (target === undefined || target.queryKey[0] !== TREE_FAMILY) continue;
    const tree = target.queryKey[1];
    if (tree === issue && !views) {
      targets.splice(at, 1);
    } else if (tree === undefined || tree === issue) {
      const { when } = target;
      targets[at] = {
        ...target,
        when: (data, query, client) =>
          (query.queryKey[1] !== issue || (views && typeof query.queryKey[2] === "string")) &&
          (when === undefined || when(data, query, client)),
      };
    }
  }
}

/** Takes `issue`'s Decisions read out of `targets`. */
function dropDecisionsRead(targets: RefreshTarget[], issue: string): void {
  for (let at = targets.length - 1; at >= 0; at -= 1) {
    const key = targets[at]?.queryKey;
    if (key?.[0] === DECISIONS_FAMILY && key[1] === issue) targets.splice(at, 1);
  }
}
