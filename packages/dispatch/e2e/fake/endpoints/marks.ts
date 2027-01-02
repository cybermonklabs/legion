import type { MarkV2 } from "@legion/contracts/dispatch-api-v2";

import type { Result } from "../../../web/src/api/paths";
import {
  type Answer,
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  isJsonObject,
  jsonBody,
  MAX_INTEGER_COLUMN,
  onlyFields,
  refusal,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import { heldIssue } from "../issue-state";
import { documentMarksOf, type IssueMark, issueMarksOf } from "../mark-state";
import { issuesOf, type World } from "../world";
import { markThreadRead } from "./threads";

type Marks = Result<"/api/v2/me/marks", "get">;
type Kind = MarkV2["kind"];
type Json = Record<string, unknown>;
type PinnedItems = IssueMark["pinned_items"];

const DEFAULT_PAGE = 50;

function wholeQuery(ask: Ask, name: string, otherwise: number): number {
  const given = singleQuery(ask, name);
  if (given === undefined) return otherwise;
  if (!/^\d+$/u.test(given)) throw new UnmodelledQuery(`expected ${name} as a whole number`);
  return Number(given);
}

export function marksEndpoint(
  kinds: Partial<Record<Kind, (world: World, ask: Ask) => readonly MarkV2[]>>
): Endpoint {
  return getEndpoint(
    "/api/v2/me/marks",
    (world, ask): Marks => {
      const asked = singleQuery(ask, "kind") ?? "";
      const marks = Object.entries(kinds).find(([kind]) => kind === asked)?.[1];
      if (marks === undefined) {
        throw new UnmodelledQuery(`expected kind=${Object.keys(kinds).join(" or kind=")}`);
      }
      const held = marks(world, ask);
      const limit = wholeQuery(ask, "limit", DEFAULT_PAGE);
      const offset = wholeQuery(ask, "offset", 0);
      return { items: held.slice(offset, offset + limit), limit, offset, total: held.length };
    },
    ["has", "ids", "kind", "limit", "offset"]
  );
}

function onlyQueries(ask: Ask, kind: Kind, known: readonly string[]): void {
  const others = ["has", "ids"].filter((name) => ask.query.has(name) && !known.includes(name));
  if (others.length > 0) throw new UnmodelledQuery(`unmodelled for ${kind}: ${others.join(", ")}`);
}

function heldDocument(world: World, id: string): string {
  if (!issuesOf(world).some(({ spec }) => spec?.id === id)) {
    throw new UnmodelledRequest("document absent from the fixture");
  }
  return id;
}

export const myMarks: Endpoint = marksEndpoint({
  agent: (_world, ask) => {
    onlyQueries(ask, "agent", ["has"]);
    return [];
  },
  artifact: (world, ask) => {
    onlyQueries(ask, "artifact", ["ids"]);
    const ids = (singleQuery(ask, "ids") ?? "").split(",").filter((id) => id !== "");
    if (ids.length === 0) throw new UnmodelledQuery("expected ids for kind=artifact");
    return ids.map(
      (id): MarkV2 =>
        documentMarksOf(world).get(heldDocument(world, id)) ?? { id, kind: "artifact" }
    );
  },
  issue: (world, ask) => {
    onlyQueries(ask, "issue", []);
    return [...issueMarksOf(world).values()].sort(({ id: left }, { id: right }) =>
      left < right ? -1 : left > right ? 1 : 0
    );
  },
});

function optional<T>(input: Json, name: string, is: (value: unknown) => value is T): T | undefined {
  const value = input[name];
  if (value === undefined || value === null) return undefined;
  if (!is(value)) throw new UnmodelledRequest(`unmodelled ${name}: ${JSON.stringify(value)}`);
  return value;
}

const isBoolean = (value: unknown): value is boolean => typeof value === "boolean";
const isInteger = (value: unknown): value is number => Number.isSafeInteger(value);
const isPinnedItems = (value: unknown): value is PinnedItems =>
  Array.isArray(value) &&
  value.every(
    (item) =>
      isJsonObject(item) &&
      Object.keys(item).sort().join() === "id,kind" &&
      typeof item.id === "string" &&
      typeof item.kind === "string"
  );

function refuseDecimalTokens(ask: Ask): void {
  const outsideStrings = (ask.body?.toString("utf8") ?? "").replace(/"(?:[^"\\]|\\.)*"/gsu, '""');
  if (/[0-9][.eE]/u.test(outsideStrings)) {
    throw new UnmodelledRequest("unmodelled number: Dispatch reads only integer tokens here");
  }
}

type Write = () => number;

function issueWrite(world: World, id: string, item: Json): Answer | Write {
  onlyFields(item, ["actor", "last_read_seq", "pinned", "pinned_items", "seq"], "mark");
  if (item.actor !== undefined && item.actor !== null) {
    throw new UnmodelledRequest("unmodelled actor: the fake writes as the signed-in person");
  }
  const pinned = optional(item, "pinned", isBoolean);
  const lastReadSeq = optional(item, "last_read_seq", isInteger);
  const pinnedItems = optional(item, "pinned_items", isPinnedItems);
  const seq = optional(item, "seq", isInteger);
  if (lastReadSeq !== undefined && (lastReadSeq < 0 || lastReadSeq > MAX_INTEGER_COLUMN)) {
    return refusal("INVALID_STATE", `last_read_seq must be from 0 to ${MAX_INTEGER_COLUMN}`, 400);
  }
  const issue = heldIssue(world, id);
  const held: IssueMark = issueMarksOf(world).get(issue.key) ?? {
    id: issue.key,
    kind: "issue",
    last_read_seq: 0,
    pinned: false,
    pinned_items: [],
    seq: 0,
  };
  if (seq !== undefined && seq <= held.seq) {
    return answers(
      {
        code: "PRECONDITION_FAILED",
        error: "user state was updated by another write",
        state: held,
      },
      409
    );
  }
  return () => {
    issueMarksOf(world).set(issue.key, {
      ...held,
      last_read_seq: lastReadSeq ?? held.last_read_seq,
      pinned: pinned ?? held.pinned,
      pinned_items: pinnedItems ?? held.pinned_items,
      seq: seq ?? held.seq,
    });
    return 1;
  };
}

function documentWrite(world: World, id: string, item: Json): Answer | Write {
  onlyFields(item, ["read_version"], "mark");
  const version = optional(item, "read_version", isInteger);
  if (version === undefined || version < 0 || version > MAX_INTEGER_COLUMN) {
    return refusal(
      "INVALID_STATE",
      `read_version must be a whole number from 0 to ${MAX_INTEGER_COLUMN}`,
      400
    );
  }
  const document = heldDocument(world, id);
  return () => {
    documentMarksOf(world).set(document, {
      id: document,
      kind: "artifact",
      read_at: new Date().toISOString(),
      read_version: version,
    });
    return 1;
  };
}

function threadWrite(world: World, id: string, item: Json): Write {
  onlyFields(item, ["read_through"], "mark");
  return markThreadRead(world, id, item.read_through);
}

const WRITES = new Map<unknown, (world: World, id: string, item: Json) => Answer | Write>([
  ["artifact", documentWrite],
  ["issue", issueWrite],
  ["thread", threadWrite],
]);

export const markWrites: Endpoint = {
  answer: (world, ask) => {
    const input = jsonBody(ask);
    refuseDecimalTokens(ask);
    onlyFields(input, ["items"], "marks");
    const { items } = input;
    if (!Array.isArray(items) || items.length === 0) {
      throw new UnmodelledRequest("expected items, a list of marks");
    }
    const named = new Set<string>();
    const writes: Write[] = [];
    for (const item of items) {
      if (!isJsonObject(item)) throw new UnmodelledRequest("expected each item as a JSON object");
      const { id, kind, ...fields } = item;
      const write = WRITES.get(kind);
      if (write === undefined || typeof id !== "string" || id === "") {
        throw new UnmodelledRequest(
          `expected an id and a kind of ${[...WRITES.keys()].join(", ")}`
        );
      }
      if (named.has(`${kind}:${id}`)) {
        throw new UnmodelledRequest(`unmodelled list: it names the ${kind} mark on ${id} twice`);
      }
      named.add(`${kind}:${id}`);
      const planned = write(world, id, fields);
      if (typeof planned !== "function") return planned;
      writes.push(planned);
    }
    const updated = writes.reduce((count, write) => count + write(), 0);
    return answers({ updated } satisfies Result<"/api/v2/me/marks", "patch">);
  },
  method: "PATCH",
  path: "/api/v2/me/marks",
};
