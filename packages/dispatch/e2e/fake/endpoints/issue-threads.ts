import type { Result } from "../../../web/src/api/paths";
import {
  type Answer,
  type Ask,
  answers,
  asOfCut,
  type Endpoint,
  MAX_INTEGER_COLUMN,
  named,
  refusal,
} from "../endpoint";
import { heldIssue, issueEventsOf } from "../issue-state";

const MAX_EVENT_PAGE = 200;

function goTrimmed(value: string): string {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
}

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

function eventPosition(ask: Ask, name: string): number | Answer {
  const raw = ask.query.get(name) ?? "";
  if (goTrimmed(raw) === "") return 0;
  const value = goInteger(raw);
  return value !== undefined && value >= 0 && value <= MAX_INTEGER_COLUMN
    ? value
    : refusal("INVALID_QUERY", `${name} must be an integer from 0 to ${MAX_INTEGER_COLUMN}`, 400);
}

function eventIds(ask: Ask): readonly number[] | Answer {
  const raw = ask.query.get("ids") ?? "";
  if (goTrimmed(raw) === "") return [];
  const parts = raw.split(",");
  if (parts.length > MAX_EVENT_IDS) {
    return refusal("INVALID_QUERY", `ids must include at most ${MAX_EVENT_IDS} values`, 400);
  }
  const ids = parts.map((part) => goInteger(goTrimmed(part)));
  return ids.every((id) => id !== undefined && id >= 1)
    ? ids.filter((id) => id !== undefined)
    : refusal("INVALID_QUERY", "ids must be positive integers", 400);
}

const MAX_EVENT_IDS = 50;

const issueEvents: Endpoint = {
  answer: (world, ask) => {
    const { key } = named(issueEvents, ask);
    heldIssue(world, key);
    const hasBefore = ask.query.has("before");
    if (hasBefore && goTrimmed(ask.query.get("before") ?? "") === "") {
      return refusal(
        "INVALID_QUERY",
        `before must be an integer from 0 to ${MAX_INTEGER_COLUMN}`,
        400
      );
    }
    const after = eventPosition(ask, "after");
    if (typeof after !== "number") return after;
    const before = eventPosition(ask, "before");
    if (typeof before !== "number") return before;
    const ids = eventIds(ask);
    if ("status" in ids) return ids;
    const order = goTrimmed(ask.query.get("order") ?? "");
    if (!["", "asc", "desc"].includes(order)) {
      return refusal("INVALID_QUERY", "order must be asc or desc", 400);
    }
    const rawLimit = ask.query.get("limit") ?? "";
    const limit = goTrimmed(rawLimit) === "" ? MAX_EVENT_PAGE : goInteger(rawLimit);
    if (limit === undefined || limit < 1 || limit > MAX_EVENT_PAGE) {
      return refusal("INVALID_QUERY", `limit must be between 1 and ${MAX_EVENT_PAGE}`, 400);
    }
    if (ask.query.has("after") && (hasBefore || order === "desc")) {
      return refusal("INVALID_QUERY", "after cannot be combined with before or order=desc", 400);
    }
    const cut = asOfCut(ask);
    if (typeof cut === "object") return cut;
    if (ids.length > 0) {
      return answers(
        issueEventsOf(world, key ?? "").filter(
          ({ created_at, id }) =>
            ids.includes(id) && (cut === undefined || Date.parse(created_at) <= cut)
        ) satisfies Result<"/api/v1/issues/{key}/events", "get">
      );
    }
    const kept = issueEventsOf(world, key ?? "").filter(
      ({ created_at, seq }) =>
        seq > after &&
        (!hasBefore || seq < before) &&
        (cut === undefined || Date.parse(created_at) <= cut)
    );
    const ordered = order === "desc" || hasBefore ? kept.reverse() : kept;
    return answers(ordered.slice(0, limit) satisfies Result<"/api/v1/issues/{key}/events", "get">);
  },
  method: "GET",
  path: "/api/v1/issues/{key}/events",
  queries: ["after", "as_of", "before", "ids", "limit", "order"],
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

export const issueThreadReads: readonly Endpoint[] = [issueEvents, handoff];
