import type { Result } from "../../../web/src/api/paths";
import {
  type Answer,
  type Ask,
  answers,
  type Endpoint,
  MAX_INTEGER_COLUMN,
  named,
  refusal,
  UnmodelledRequest,
} from "../endpoint";
import { heldIssue, issueEventsOf } from "../issue-state";

const MAX_EVENT_PAGE = 200;
const MAX_THREAD_PAGE = 100;
const MESSAGE_PEOPLE = ["in", "none"];
const THREAD_PAGE_VALUES: Readonly<Record<string, string>> = {
  limit: `one integer from 1 to ${MAX_THREAD_PAGE}`,
  order: "activity",
  person: `one value: ${MESSAGE_PEOPLE.join(" or ")}`,
};

function goInteger(value: string): number | undefined {
  return /^[+-]?[0-9]+$/u.test(value) ? Number(value) : undefined;
}

function goUuid(value: string): string | undefined {
  let text = value;
  if (text.length === 45 && text.slice(0, 9).toLowerCase() === "urn:uuid:") text = text.slice(9);
  else if (text.length === 38 && text.startsWith("{") && text.endsWith("}")) {
    text = text.slice(1, -1);
  } else if (/^[0-9a-f]{32}$/iu.test(text)) {
    text = [0, 8, 12, 16, 20].map((at, index, all) => text.slice(at, all[index + 1])).join("-");
  }
  return /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/iu.test(text)
    ? text.toLowerCase()
    : undefined;
}

function eventPosition(ask: Ask, name: string, last = MAX_INTEGER_COLUMN): number | Answer | null {
  const raw = ask.query.get(name);
  if (raw === null) return null;
  const invalid = (error: string) => refusal("POSITION_INVALID", error, 400);
  const value = goInteger(raw);
  if (value === undefined || value < 0) {
    return invalid(
      `${name} reads this log's seq, an integer of 0 or more; ${JSON.stringify(raw)} is none`
    );
  }
  if (value > MAX_INTEGER_COLUMN && last === MAX_INTEGER_COLUMN) {
    return invalid(
      `${name} reads this log's seq, an integer from 0 to ${MAX_INTEGER_COLUMN}; ${value} is none`
    );
  }
  return value > last
    ? invalid(
        `${name} is ${value}, above this log's last seq, ${last}: no seq above it has been written`
      )
    : value;
}

const issueEvents: Endpoint = {
  answer: (world, ask) => {
    const { key } = named(issueEvents, ask);
    heldIssue(world, key);
    const log = issueEventsOf(world, key ?? "");
    const after = eventPosition(ask, "after", log.at(-1)?.seq ?? 0);
    if (after !== null && typeof after !== "number") return after;
    const before = eventPosition(ask, "before");
    if (before !== null && typeof before !== "number") return before;
    const sort = ask.query.get("sort") ?? (after === null && before !== null ? "-seq" : "seq");
    if (sort !== "seq" && sort !== "-seq") {
      const takes = "one of seq, each ascending, or descending after a -";
      return refusal("INVALID_QUERY", `sort takes ${takes}`, 400);
    }
    const limit = goInteger(ask.query.get("limit") ?? String(MAX_EVENT_PAGE));
    if (limit === undefined || limit < 1 || limit > MAX_EVENT_PAGE) {
      const range = `one integer from 1 to ${MAX_EVENT_PAGE}`;
      return refusal("INVALID_LIMIT", `limit must be ${range}`, 400);
    }
    const kept = log.filter(
      ({ seq }) => seq > (after ?? -1) && seq < (before ?? Number.POSITIVE_INFINITY)
    );
    const ordered = sort === "-seq" ? kept.toReversed() : kept;
    return answers({
      items: ordered.slice(0, limit),
      limit,
      offset: 0,
      total: kept.length,
    } satisfies Result<"/api/v2/issues/{key}/events", "get">);
  },
  method: "GET",
  path: "/api/v2/issues/{key}/events",
  queries: ["after", "before", "limit", "sort"],
};

const issueMessages: Endpoint = {
  answer: (world, ask) => {
    heldIssue(world, named(issueMessages, ask).key);
    const invalid = (name: string) =>
      refusal("INVALID_QUERY", `${name} must be ${THREAD_PAGE_VALUES[name]}`, 400);
    for (const name of ["order", "limit", "person"]) {
      if (ask.query.getAll(name).length > 1) return invalid(name);
    }
    if (!ask.query.has("order")) {
      const given = ["limit", "person"].find((name) => ask.query.has(name));
      if (given === undefined) {
        return answers([] satisfies Result<"/api/v1/issues/{key}/messages", "get">);
      }
      return refusal(
        "INVALID_QUERY",
        `${given} must be absent without order=activity; with it, ${THREAD_PAGE_VALUES[given]}`,
        400
      );
    }
    if (ask.query.get("order") !== "activity") return invalid("order");
    const limit = ask.query.get("limit");
    const size = limit === null ? undefined : goInteger(limit);
    if (limit !== null && (size === undefined || size < 1 || size > MAX_THREAD_PAGE)) {
      return invalid("limit");
    }
    if (ask.query.has("person") && !MESSAGE_PEOPLE.includes(ask.query.get("person") ?? "")) {
      return invalid("person");
    }
    return answers({
      before: null,
      remaining: 0,
      threads: [],
    } satisfies Result<"/api/v1/issues/{key}/messages", "get">);
  },
  method: "GET",
  path: "/api/v1/issues/{key}/messages",
  queries: ["limit", "order", "person"],
};

const issueMessage: Endpoint = {
  answer: (world, ask) => {
    const { id = "", key } = named(issueMessage, ask);
    heldIssue(world, key);
    if (goUuid(id) !== undefined) return refusal("NOT_FOUND", "not found", 404);
    if (Buffer.byteLength(id) < 8) {
      return refusal(
        "MESSAGE_ID_INPUT",
        "message id must be a whole uuid or a unique prefix of 8 characters or more",
        400
      );
    }
    throw new UnmodelledRequest(
      "expected a message id in a uuid form, or one shorter than 8 bytes"
    );
  },
  method: "GET",
  path: "/api/v1/issues/{key}/messages/{id}",
};

const handoff: Endpoint = {
  answer: (_world, ask) => {
    const { id = "" } = named(handoff, ask);
    const canonical = goUuid(id);
    return canonical === undefined
      ? refusal("HANDOFF_ID_INPUT", "handoff id must be a full uuid", 400)
      : refusal("HANDOFF_NOT_FOUND", `handoff ${canonical} not found`, 404);
  },
  method: "GET",
  path: "/api/v1/handoffs/{id}",
};

export const issueThreadReads: readonly Endpoint[] = [
  issueEvents,
  issueMessages,
  issueMessage,
  handoff,
];
