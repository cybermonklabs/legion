/*
 * The rules of INFRA-2946 that the API design lists for the experiment routes: the list's shape,
 * the window, the refusal of a query key the route does not read, the paging codes, and the answer
 * against the schema that `/api/v2/openapi` publishes.
 *
 * Each check sends its own request, so a rule that the route breaks is named by itself, and every
 * check says what it read. A check that could not run at all reads UNKNOWN, never PASS.
 */

import { validate } from "./json-schema";
import type { Json } from "./pointer";

export type RuleResult = "pass" | "fail" | "unknown";

export interface RuleCheck {
  rule: string;
  route: string;
  result: RuleResult;
  detail: string;
}

export interface Answer {
  status: number;
  contentType: string;
  body: Json;
}

export type Read = (path: string, query: string) => Promise<Answer>;

const isObject = (value: Json): value is { [member: string]: Json } =>
  typeof value === "object" && value !== null && !Array.isArray(value);

/** The problem a refusal carries, or why the answer is no problem at all. */
function problem(answer: Answer): { code: string; members: { [member: string]: Json } } | string {
  if (!isObject(answer.body)) return "the answer is no object";
  const { code, type, title, detail, error } = answer.body;
  if (typeof code !== "string") return "the answer has no code";
  for (const [name, value] of [
    ["type", type],
    ["title", title],
    ["detail", detail],
    ["error", error],
  ] as const)
    if (typeof value !== "string" || value.length === 0)
      return `the problem has no ${name} (RFC 9457, INFRA-2946 R7)`;
  if (!answer.contentType.startsWith("application/problem+json"))
    return `the refusal is ${answer.contentType}, not application/problem+json`;
  return { code, members: answer.body };
}

async function refuses(
  read: Read,
  checks: RuleCheck[],
  rule: string,
  route: string,
  path: string,
  query: string,
  status: number,
  code: string
): Promise<Answer> {
  const answer = await read(path, query);
  const found = problem(answer);
  const where = `${route}?${query}`;
  if (typeof found === "string")
    checks.push({ rule, route, result: "fail", detail: `${where}: ${found}` });
  else if (answer.status !== status || found.code !== code)
    checks.push({
      rule,
      route,
      result: "fail",
      detail: `${where} answers ${answer.status} ${found.code}, not ${status} ${code}`,
    });
  else checks.push({ rule, route, result: "pass", detail: `${where} answers ${status} ${code}` });
  return answer;
}

/** One member of a JSON object, or null where the node is no object or has no such member. */
export function member(node: Json, name: string): Json {
  if (!isObject(node)) return null;
  const held = node[name];
  return held === undefined ? null : held;
}

/**
 * The GET operation of a route in the published document. The document names a route by its
 * template (`/api/v2/projects/{key}/activity/experiments/{label}`), so a concrete path matches
 * the template whose fixed segments it holds.
 */
export function publishedOperation(document: Json, path: string): Json {
  const paths = member(document, "paths");
  if (!isObject(paths)) return null;
  const wanted = decodeURIComponent(path).split("/");
  for (const [template, route] of Object.entries(paths)) {
    const segments = template.split("/");
    if (segments.length !== wanted.length) continue;
    if (
      segments.every(
        (segment, at) =>
          (segment.startsWith("{") && segment.endsWith("}")) || segment === wanted[at]
      )
    )
      return member(route, "get");
  }
  return null;
}

/** The 200 schema of a route in the published document, or why the document gives none. */
export function publishedSchema(
  document: Json,
  path: string
): { schema: Json } | { reason: string } {
  const route = publishedOperation(document, path);
  if (!isObject(route)) return { reason: `the document does not list GET ${path}` };
  const answer = member(member(route, "responses"), "200");
  if (!isObject(answer)) return { reason: `the document gives no 200 answer for GET ${path}` };
  const body = member(member(answer, "content"), "application/json");
  if (!isObject(body)) return { reason: `the document gives no JSON body for GET ${path}` };
  const schema = member(body, "schema");
  return schema === null ? { reason: `the document gives no schema for GET ${path}` } : { schema };
}

/** Whether an answer keeps the schema its own document publishes (INFRA-2946 R6). */
export function schemaCheck(document: Json, path: string, answer: Answer, what: string): RuleCheck {
  const rule = "the answer keeps the schema the /api/v2/openapi document publishes";
  const found = publishedSchema(document, path);
  if ("reason" in found) return { rule, route: path, result: "fail", detail: found.reason };
  const faults = validate(answer.body, found.schema, document);
  return {
    rule,
    route: path,
    result: faults.length === 0 ? "pass" : "fail",
    detail:
      faults.length === 0
        ? `${what} keeps the published schema`
        : faults
            .slice(0, 5)
            .map((fault) => `${fault.pointer}: ${fault.detail}`)
            .join("; "),
  };
}

/**
 * Why a list cannot count its total, as the API design's "The collection's answer" lists them.
 * `window_not_covered` is the prototype's alone: a server that reads no model of a window has no
 * window to miss, so a list that answers it is read as not compared, not as a difference.
 * `membership_not_proved` names membership records the store does not show complete, so a label
 * could be missing from the list.
 */
const listReasons = [
  "unverified_candidate",
  "membership_refused",
  "window_not_covered",
  "membership_not_proved",
];
const windowNotCovered = "window_not_covered";

const sevenDays = 7 * 24 * 3_600_000;

/** Each rule of INFRA-2946 that the design lists, on one route of the experiment read. */
export async function checkRules(
  read: Read,
  options: {
    /** Null for a top-level experiment, which the design serves under no collection. */
    collection: string | null;
    item: string;
    from: string;
    to: string;
    document: Json;
    itemAnswer: Answer;
  }
): Promise<RuleCheck[]> {
  const checks: RuleCheck[] = [];
  const { collection, item, from, to } = options;
  const window = `from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`;

  // The item route reads no limit or offset, so the list's own rules are asked of a list alone.
  const list = collection === null ? null : await read(collection, `${window}&limit=2`);
  const shape = "a list answers {items, total, limit, offset} (R1.4)";
  if (collection === null || list === null) {
    // The caller's report says this run reads an experiment that no project key lists.
  } else if (list.status !== 200 || !isObject(list.body))
    checks.push({
      rule: shape,
      route: collection,
      result: "unknown",
      detail: `the list answers ${list.status}, so the driver read no list`,
    });
  else {
    const { items, total, limit, offset } = list.body;
    // R8 over R1.4: the list sends a null `total` with `total_unknown` while it may be incomplete.
    const unknown = member(list.body, "total_unknown");
    const reason = member(unknown, "reason");
    const detail = member(unknown, "detail");
    const named = typeof reason === "string" ? reason : "";
    const counted =
      typeof total === "number"
        ? ""
        : named === ""
          ? "total is neither a number nor a null with total_unknown"
          : !listReasons.includes(named)
            ? `total_unknown.reason is ${JSON.stringify(named)}, which the design does not list`
            : typeof detail === "string" && detail !== ""
              ? ""
              : `total_unknown ${named} carries no detail, which the design requires of every reason`;
    const faults = [
      Array.isArray(items) ? "" : "items is no list",
      counted,
      limit === 2 ? "" : `limit is ${JSON.stringify(limit)}, not the 2 the request asked for`,
      offset === 0 ? "" : `offset is ${JSON.stringify(offset)}, not 0`,
      Array.isArray(items) && items.length <= 2 ? "" : "the page holds more items than its limit",
    ].filter((fault) => fault !== "");
    const counting =
      typeof total === "number" || named === ""
        ? ""
        : named === windowNotCovered
          ? `; the list reads a window its own read model does not cover (${String(detail)}), which no server without one answers, so the two lists are not compared here`
          : `; the list does not count its total (${named}), which the driver takes as not compared`;
    checks.push({
      rule: shape,
      route: collection,
      result: faults.length === 0 ? "pass" : "fail",
      detail:
        faults.length === 0
          ? `items, total, limit and offset, within the limit${counting}`
          : faults.join("; "),
    });
    checks.push(schemaCheck(options.document, collection, list, "the collection"));
  }

  const windowRule = "a window is from and to, half-open, 7 days at most (R1.5, decision 7)";
  const asked = collection === null ? [item] : [collection, item];
  for (const route of asked) {
    await refuses(
      read,
      checks,
      windowRule,
      route,
      route,
      `from=${encodeURIComponent(from)}`,
      400,
      "INVALID_QUERY"
    );
    await refuses(
      read,
      checks,
      windowRule,
      route,
      route,
      `from=${encodeURIComponent(to)}&to=${encodeURIComponent(from)}`,
      400,
      "INVALID_QUERY"
    );
    const far = new Date(Date.parse(from) + sevenDays + 1_000).toISOString();
    await refuses(
      read,
      checks,
      windowRule,
      route,
      route,
      `from=${encodeURIComponent(from)}&to=${encodeURIComponent(far)}`,
      400,
      "INVALID_QUERY"
    );
    const unknownKey = "a route refuses a query key it does not read, with key and declared (R4)";
    const refused = await refuses(
      read,
      checks,
      unknownKey,
      route,
      route,
      `${window}&session=s-1`,
      400,
      "QUERY_KEY_UNKNOWN"
    );
    const found = problem(refused);
    if (typeof found !== "string" && found.code === "QUERY_KEY_UNKNOWN") {
      const declared = found.members.declared;
      const names = Array.isArray(declared) ? declared : [];
      const faults = [
        found.members.key === "session" ? "" : `key is ${JSON.stringify(found.members.key)}`,
        Array.isArray(declared) ? "" : "declared is no list",
        names.includes("from") && names.includes("to") ? "" : "declared names neither from nor to",
        names.includes("session") ? "declared names the key it refuses" : "",
      ].filter((fault) => fault !== "");
      checks.push({
        rule: `${unknownKey}: the refusal names the key and the keys the route reads`,
        route,
        result: faults.length === 0 ? "pass" : "fail",
        detail: faults.length === 0 ? `declared: ${names.join(", ")}` : faults.join("; "),
      });
    }
  }

  const paging = "a page out of bounds answers INVALID_LIMIT or INVALID_OFFSET (R1.4)";
  if (collection !== null)
    for (const [query, code] of [
      ["limit=0", "INVALID_LIMIT"],
      ["limit=201", "INVALID_LIMIT"],
      ["limit=two", "INVALID_LIMIT"],
      ["offset=-1", "INVALID_OFFSET"],
    ] as const)
      await refuses(read, checks, paging, collection, collection, `${window}&${query}`, 400, code);

  checks.push(schemaCheck(options.document, item, options.itemAnswer, "the item"));
  return checks;
}
