/** What the deliberate-delete report rows (`report-rows.ts`) read, as pure functions over what
 *  they read it from, so the unit rows of `e2e/__tests__/witness-report.test.ts` read them with no
 *  browser: the RUM events a page's SDK sent and the receiver kept, held to the actions a row
 *  wants (`actionFailures`), and the Yjs structs and deletes of a frame's update, read with Yjs's
 *  own decoder. */

import { Y } from "@legion/proof-editor/sync-wire";

import { ISSUE_PATH } from "../../web/src/app-route-paths";
import { DELIBERATE_DELETE_MARK } from "../../web/src/lib/timing-contract";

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
  /** Each one's whole context: the case, a fallback's two lengths, and the page's build. */
  readonly context: Readonly<Record<string, string | number>>;
  /** Text no event may hold anywhere: the document's block ids and its words. */
  readonly forbidden: readonly string[];
}

/** Why the deliberate-delete actions of `events` are not those `wanted` names: their count, and
 *  for each one its type, user, view, context and any text of the document it holds. */
export function actionFailures(events: readonly RumRead[], wanted: ActionsWanted): string[] {
  const actions = deliberateDeletes(events);
  // An object's fields in one order, so two contexts compare by their fields and values alone.
  const canonical = (value: unknown) =>
    JSON.stringify(
      typeof value === "object" && value !== null
        ? Object.fromEntries(Object.entries(value).sort(([a], [b]) => a.localeCompare(b)))
        : value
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
    const context = canonical(action.context);
    if (context !== canonical(wanted.context)) {
      failures.push(`${at} holds the context ${context}, not ${canonical(wanted.context)}`);
    }
    const text = JSON.stringify(action);
    const held = wanted.forbidden.filter((value) => text.includes(value));
    if (held.length > 0) failures.push(`${at} holds the document's ${held.join(", ")}`);
  }
  return failures;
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
