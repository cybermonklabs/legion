/** What the deliberate-delete report rows (`report-rows.ts`) read, as pure functions over what
 *  they read it from, so the unit rows of `e2e/__tests__/witness-report.test.ts` read them with no
 *  browser: the RUM events a page's SDK sent and the receiver kept, held to the actions a row
 *  wants (`actionFailures`), the text and the Yjs clients of a case no event may hold
 *  (`caseText`, `clientsOf`), each watched page's flush (`flushFailures`) over its batches
 *  (`pageBatches`), and the Yjs structs and deletes of a frame's update, read with Yjs's own
 *  decoder. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";

import { ISSUE_PATH } from "../../web/src/app-route-paths";
import { DELIBERATE_DELETE_MARK } from "../../web/src/lib/timing-contract";
import type { RumForward } from "../round-robin-proxy";
import type { WitnessCase } from "./cases";

/** A RUM event as a row reads it: the fields of the SDK's event schema an action holds. */
export interface RumRead {
  readonly type?: unknown;
  readonly date?: unknown;
  readonly action?: { readonly type?: unknown; readonly target?: { readonly name?: unknown } };
  readonly context?: unknown;
  readonly usr?: { readonly id?: unknown };
  readonly view?: { readonly name?: unknown };
}

/** The deliberate-delete actions of `events`: each action named with the mark the timing
 *  contract declares. */
export function deliberateDeletes(events: readonly RumRead[]): RumRead[] {
  return events.filter(
    (event) => event.type === "action" && event.action?.target?.name === DELIBERATE_DELETE_MARK
  );
}

/** What a row wants of the deliberate-delete actions it reads. */
export interface ActionsWanted {
  readonly count: number;
  /** The login the page's SDK names each with. */
  readonly login: string;
  /** Each one's context beside the `web_build` the web app adds to every event: the case, and
   *  for a fallback the two lengths. */
  readonly fields: Readonly<Record<string, string | number>>;
  /** The build each one's `web_build` names: the reporting page's, read from its process. */
  readonly build: string;
  /** Text no event may hold (`caseText`): one of four characters or more anywhere, a shorter one
   *  as a word of its own, with no letter or digit right before or after it. */
  readonly forbidden: readonly string[];
  /** The Yjs client of every item of the room (`clientsOf`): no event may hold one as a number of
   *  its own, so no item id either, as `client:clock` or as `{client, clock}`. */
  readonly clients: readonly number[];
}

/** `tree` and every node under it, in document order. */
export function nodesOf(tree: DocumentJSON): DocumentJSON[] {
  return [tree, ...(tree.content ?? []).flatMap(nodesOf)];
}

/** What of `witnessCase` no RUM event of its row may hold, whatever its length: every block id of
 *  `trees`, every word of its fixture and of what its steps add and delete, and the text each
 *  step's edit names, among it the character a step deletes and the text a step types. */
export function caseText(
  witnessCase: WitnessCase,
  trees: readonly (DocumentJSON | null | undefined)[]
): string[] {
  const ids = trees.flatMap((tree) =>
    tree === null || tree === undefined
      ? []
      : nodesOf(tree).flatMap((node) => {
          const id = node.attrs?.blockId;
          return typeof id === "string" ? [id] : [];
        })
  );
  const steps = [...(witnessCase.before ?? []), ...witnessCase.steps, ...(witnessCase.after ?? [])];
  const words = steps.flatMap(({ adds, deletes, edit }) => [
    ...adds,
    ...deletes.words,
    ...("text" in edit ? [edit.text] : []),
    ...("typed" in edit ? [edit.typed] : []),
  ]);
  return [...new Set([...ids, ...witnessCase.fixture.words, ...words])].filter(
    (text) => text !== ""
  );
}

/** The Yjs client of each struct and of each delete `updates` hold: every client whose items a
 *  frame of the room named. */
export function clientsOf(updates: readonly Uint8Array[]): number[] {
  const clients = new Set<number>();
  for (const update of updates) {
    const { ds, structs } = Y.decodeUpdate(update);
    for (const struct of structs) clients.add(struct.id.client);
    for (const client of ds.clients.keys()) clients.add(client);
  }
  return [...clients].sort((a, b) => a - b);
}

/** Whether `text` holds `word` with no letter or digit right before or after it. */
function holdsWord(text: string, word: string): boolean {
  const escaped = word.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`(?<![\\p{L}\\p{N}])${escaped}(?![\\p{L}\\p{N}])`, "u").test(text);
}

/** Why the deliberate-delete actions of `events` are not those `wanted` names: their count, and
 *  for each one its type, user, view, build, the context beside it, and any text of the document
 *  or Yjs client of the room it holds. */
export function actionFailures(events: readonly RumRead[], wanted: ActionsWanted): string[] {
  const actions = deliberateDeletes(events);
  // An object's fields in one order, so two contexts compare by their fields and values alone.
  const canonical = (value: object) =>
    JSON.stringify(
      Object.fromEntries(Object.entries(value).sort(([a], [b]) => a.localeCompare(b)))
    );
  const failures: string[] = [];
  if (actions.length !== wanted.count) {
    failures.push(
      `${actions.length} ${DELIBERATE_DELETE_MARK} action(s) where ${wanted.count} was wanted`
    );
  }
  for (const action of actions) {
    const at = `the action of ${String(action.date)}`;
    if (action.action?.type !== "custom") {
      failures.push(`${at} is a ${String(action.action?.type)} action, not a custom one`);
    }
    if (action.usr?.id !== wanted.login) {
      failures.push(`${at} names the user ${String(action.usr?.id)}, not ${wanted.login}`);
    }
    if (action.view?.name !== ISSUE_PATH) {
      failures.push(`${at} stands in the view ${String(action.view?.name)}, not ${ISSUE_PATH}`);
    }
    const { context } = action;
    if (typeof context !== "object" || context === null) {
      failures.push(`${at} holds no context`);
    } else {
      const { web_build: build, ...fields } = context as Record<string, unknown>;
      if (build !== wanted.build) {
        failures.push(`${at} names the build ${String(build)}, not ${wanted.build}`);
      }
      if (canonical(fields) !== canonical(wanted.fields)) {
        failures.push(
          `${at} holds the context ${canonical(fields)} beside web_build, not ${canonical(wanted.fields)}`
        );
      }
    }
    // The build is the one value of an event a short word of the document can stand in by
    // chance, as a run of its hash; it is held to the page's own above.
    let text = JSON.stringify(action);
    for (const build of [wanted.build, wanted.build.toLowerCase()]) {
      if (build !== "") text = text.replaceAll(build, "");
    }
    const held = wanted.forbidden.filter((value) =>
      value.length >= 4 ? text.includes(value) : holdsWord(text, value)
    );
    if (held.length > 0) failures.push(`${at} holds the document's ${held.join(", ")}`);
    const clients = wanted.clients.filter((client) => holdsWord(text, String(client)));
    if (clients.length > 0) {
      failures.push(`${at} holds the Yjs client ${clients.join(", ")} of the room's items`);
    }
  }
  return failures;
}

/** A batch a page's SDK posted to Dispatch's forward: when, and Dispatch's answer where the page
 *  saw one. */
export interface BatchRead {
  readonly at: number;
  readonly answer?: number;
}

/** What a row read of one watched page's flush. */
export interface FlushRead {
  readonly writer: string;
  /** Whether the page's SDK tracked it through its steps, and so held events to send. */
  readonly tracked: boolean;
  /** When the page took the other writer's step. */
  readonly delivered: number | undefined;
  /** When the run reloaded the page. */
  readonly reloads: readonly number[];
  readonly batches: readonly BatchRead[];
}

/** Why the page of `read` did not flush its RUM batch before the row read the receiver. The run
 *  must reload it after it took the other writer's step: the page's exit, at which its SDK sends
 *  what it holds. A page whose SDK tracked it must post a batch from that step to that reload. The
 *  reloaded page's SDK must post a batch Dispatch forwarded, so the forward delivered what a page
 *  sent once the page was past its flush, and a receiver empty of the action is no forward that
 *  delivered nothing. */
export function flushFailures(read: FlushRead): string[] {
  const { batches, delivered, reloads, tracked, writer } = read;
  if (delivered === undefined) return [`page ${writer} never took the other writer's step`];
  const reload = Math.min(...reloads.filter((at) => at > delivered));
  if (reload === Infinity) {
    return [`the run did not reload page ${writer} after it took the other writer's step`];
  }
  const failures: string[] = [];
  if (tracked && !batches.some(({ at }) => at > delivered && at <= reload)) {
    failures.push(
      `page ${writer}'s SDK posted no batch from the other writer's step to the page's reload`
    );
  }
  const forwarded = batches.some(
    ({ answer, at }) => at > reload && answer !== undefined && answer >= 200 && answer < 300
  );
  if (!forwarded) {
    failures.push(`page ${writer}'s SDK posted no batch Dispatch forwarded after its reload`);
  }
  return failures;
}

/** The batches of a page whose SDK tracks `session`: `watched`, which Playwright reported of the
 *  page's context, and each batch the proxy forwarded with an event of that session. Playwright
 *  can report no request of the batch the SDK sends as the page exits, though Dispatch forwards
 *  it, and that batch can be the page's only one from the step to the reload. */
export function pageBatches(
  watched: readonly BatchRead[],
  session: string | null,
  forwards: readonly RumForward[]
): readonly BatchRead[] {
  if (session === null) return watched;
  return [...watched, ...forwards.filter(({ sessions }) => sessions.includes(session))];
}

/** One Yjs id. */
export interface ItemId {
  readonly client: number;
  readonly clock: number;
}

/** The ids one struct of an update takes: `length` clocks from its id's. */
export interface StructRange extends ItemId {
  readonly length: number;
}

/** One element an update inserts: its Yjs id, its node name, and the block id the same update
 *  gives it, null where it gives none. */
export interface InsertedElement extends ItemId {
  readonly nodeName: string;
  readonly blockId: string | null;
}

/** Each element `update` inserts, with the `blockId` attribute the update writes on it: an
 *  element's attributes are structs whose parent is the element's id. */
export function insertedElements(update: Uint8Array): InsertedElement[] {
  const elements: Omit<InsertedElement, "blockId">[] = [];
  const blockIds = new Map<string, string>();
  for (const struct of Y.decodeUpdate(update).structs) {
    if (!(struct instanceof Y.Item)) continue;
    const { content, id, parent, parentSub } = struct;
    if (content instanceof Y.ContentType && content.type instanceof Y.XmlElement) {
      elements.push({ client: id.client, clock: id.clock, nodeName: content.type.nodeName });
    }
    const [value] = content.getContent();
    if (parentSub === "blockId" && parent instanceof Y.ID && typeof value === "string") {
      blockIds.set(`${parent.client}:${parent.clock}`, value);
    }
  }
  return elements.map((element) => ({
    ...element,
    blockId: blockIds.get(`${element.client}:${element.clock}`) ?? null,
  }));
}

/** Each run of text `update` inserts, with the Yjs id of its first character. */
export function insertedTexts(update: Uint8Array): (ItemId & { readonly text: string })[] {
  return Y.decodeUpdate(update).structs.flatMap((struct) =>
    struct instanceof Y.Item && struct.content instanceof Y.ContentString
      ? [{ client: struct.id.client, clock: struct.id.clock, text: struct.content.str }]
      : []
  );
}

/** The ids of each struct `update` inserts, deleted content's included, its gaps left out. */
export function structRanges(update: Uint8Array): StructRange[] {
  return Y.decodeUpdate(update)
    .structs.filter((struct) => !(struct instanceof Y.Skip))
    .map(({ id, length }) => ({ client: id.client, clock: id.clock, length }));
}

/** Whether one of `ranges` takes `id`. */
export function covers(ranges: readonly StructRange[], id: ItemId): boolean {
  return ranges.some(
    ({ client, clock, length }) =>
      client === id.client && clock <= id.clock && id.clock < clock + length
  );
}

/** Whether `update`'s delete set names `id`. */
export function deletesItem(update: Uint8Array, id: ItemId): boolean {
  const deleted = Y.decodeUpdate(update).ds.clients.get(id.client) ?? [];
  return deleted.some(({ clock, len }) => clock <= id.clock && id.clock < clock + len);
}
