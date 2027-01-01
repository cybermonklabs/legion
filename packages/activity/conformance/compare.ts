/*
 * The comparison itself: it walks the API's answer, finds the page's number for each member, and
 * gives a verdict per member. Two instruments keep a member from hiding:
 *
 * - every leaf of the API's answer is a member the table compares, a key its row is joined by, or
 *   a member the table says the page cannot give, with the reason. A leaf that is none of the
 *   three fails the run, so a member added to the answer cannot pass unseen.
 * - every number the page shows is read by some rule, or skipped by name with its reason. So R6
 *   ("an agent gets each number the tool shows through an API") is checked in both directions.
 */

import type { Experiment } from "../server/surfaces/experiment/contract";
import { itemRules, type Keys, type Rule, rowKeys } from "./members";
import { pageKeys, pageSkips } from "./page-members";
import { type Json, leaves, pointerOf, readPointer, type Scalar } from "./pointer";
import { type Kind, type Reading, sameValue, showValue, timeKey } from "./values";

/** `unknown`: the answer holds no number here and says why, so there is nothing to compare. */
export type Verdict = "same" | "different" | "not compared" | "unknown";

export interface Compared {
  member: string;
  pointer: string;
  verdict: Verdict;
  kind?: Kind;
  page?: Scalar;
  api?: Scalar;
  detail?: string;
}

export interface Comparison {
  members: Compared[];
  /** Pointers of the API's answer read as the key of a row. */
  keys: string[];
  /** Leaves of the API's answer that no rule accounts for. */
  unexplained: string[];
  /** Numbers the page shows that no rule reads. */
  unread: string[];
}

const isObject = (value: Json): value is { [member: string]: Json } =>
  typeof value === "object" && value !== null && !Array.isArray(value);

/** A pointer with each row position written as `*`, so a rule can match it. */
function shapeOf(pointer: string): string {
  return pointer.replaceAll(/\/(?:0|[1-9][0-9]*)(?=\/|$)/g, "/*");
}

function patternOf(shape: string, capture: boolean): RegExp {
  const body = shape
    .replaceAll(/[.+?^$()|[\]\\]/g, "\\$&")
    .replaceAll("**", "\u0000")
    .replaceAll("*", "[^/]+")
    .replaceAll("\u0000", ".*")
    .replaceAll(/\{([a-z_]+)\}/g, capture ? "(?<$1>[^/]+)" : "[^/]+");
  return new RegExp(`^${body}$`);
}

const rulePatterns = itemRules.map((rule) => ({ rule, pattern: patternOf(rule.shape, true) }));

function ruleFor(shape: string): { rule: Rule; keys: Keys } | undefined {
  for (const { rule, pattern } of rulePatterns) {
    const match = pattern.exec(shape);
    if (match !== null) return { rule, keys: match.groups ?? {} };
  }
  return undefined;
}

/** The row keys that are times: each joins by its `timeKey`, so a text never joins an instant. */
const timeKeyFields: readonly string[] = ["at", "day"];

/**
 * The values a row is joined by. A time (`timeKeyFields`) is read as the instant it names, or as
 * its text marked as text where it is no RFC 3339 time, so a text written as an instant's key never
 * joins that instant. Every other key is its text.
 */
function keysOfRow(row: Json, fields: readonly string[], position: number): Keys {
  const keys: Record<string, string> = { row: String(position) };
  if (!isObject(row)) return keys;
  for (const field of fields) {
    const value = row[field];
    if (value === undefined || value === null) continue;
    keys[field] = timeKeyFields.includes(field) ? timeKey(String(value)) : String(value);
  }
  return keys;
}

interface Walk {
  page: Experiment;
  /** The whole answer, so a member can read the reason the answer sends beside it. */
  answer: Json;
  members: Compared[];
  keys: string[];
  unexplained: string[];
}

/** The kinds whose null means the answer holds no such figure, and so carries a reason (R8). */
const countedKinds: readonly Kind[] = ["number", "duration", "usd", "timestamp"];

/**
 * Reasons the design writes in another member of the same object: the call counts are null
 * together under `calls_unknown` (bound `together`), and `work_ms_reason` and `usd_reason` also give
 * the reason for a null `per_proof.proofs` (agent guide, "Unknown numbers").
 */
function sharedReasons(parentPointer: string, name: string): string[] {
  if (["model_calls", "unpriced", "uncosted"].includes(name)) return ["calls_unknown"];
  if (parentPointer === "/per_proof" && name === "proofs") return ["work_ms_reason", "usd_reason"];
  return [];
}

/**
 * The reason the answer sends beside the member at `pointer`: `<name>_unknown` or `<name>_reason`
 * in the same object, a reason the design shares between members of that object, that object's own
 * `reason` where the whole part is null, or, for a member of a map such as `parts`, its entry in the
 * list beside the map (`parts_unknown: [{ part, reason }]`). The API design binds every null to its
 * reason (R8), and these are the forms the item's answer writes it in ("The item's answer").
 */
function reasonBeside(answer: Json, pointer: string): string | null {
  const decodeToken = (token: string) => token.replaceAll("~1", "/").replaceAll("~0", "~");
  const cut = pointer.lastIndexOf("/");
  const parentPointer = pointer.slice(0, cut);
  const parent = readPointer(answer, parentPointer);
  if (!parent.found || !isObject(parent.value)) return null;
  const name = decodeToken(pointer.slice(cut + 1));
  for (const beside of [
    `${name}_unknown`,
    `${name}_reason`,
    ...sharedReasons(parentPointer, name),
    "reason",
  ]) {
    const held = parent.value[beside];
    if (typeof held === "string" && held !== "") return held;
  }
  const up = parentPointer.lastIndexOf("/");
  if (up === -1) return null;
  const owner = readPointer(answer, parentPointer.slice(0, up));
  if (!owner.found || !isObject(owner.value)) return null;
  const list = owner.value[`${decodeToken(parentPointer.slice(up + 1))}_unknown`];
  if (!Array.isArray(list)) return null;
  for (const entry of list)
    if (isObject(entry) && entry.part === name && typeof entry.reason === "string")
      return entry.reason === "" ? null : entry.reason;
  return null;
}

function record(
  walk: Walk,
  member: { member: string; pointer: string; kind: Kind },
  api: Scalar,
  reading: Reading
): void {
  if ("none" in reading) {
    walk.members.push({ ...member, verdict: "not compared", detail: reading.none, api });
    return;
  }
  if ("missing" in reading) {
    walk.members.push({
      ...member,
      verdict: "different",
      detail: `${reading.missing}; the API answers ${showValue(api)}`,
      api,
    });
    return;
  }
  // Two nulls are not a number the two servers agree on, so a null the answer explains is read as
  // unknown, never as equal; a null it does not explain is the defect R8 forbids. An identifier or
  // a reason is not a number: `label` is null on the top-level item, and a changed file with
  // nothing to say about it carries a null reason.
  if (api === null && countedKinds.includes(member.kind)) {
    const reason = reasonBeside(walk.answer, member.pointer);
    walk.members.push({
      ...member,
      verdict: reason === null ? "different" : "unknown",
      detail:
        reason === null
          ? `the API answers null and sends no reason beside it; the page shows ${showValue(reading.value)}`
          : `the API holds no number here (${reason}); the page shows ${showValue(reading.value)}`,
      page: reading.value,
      api,
    });
    return;
  }
  walk.members.push({
    ...member,
    verdict: sameValue(member.kind, reading.value, api) ? "same" : "different",
    page: reading.value,
    api,
  });
}

function visit(
  walk: Walk,
  node: Json,
  path: readonly (string | number)[],
  name: string,
  keys: Keys,
  skip: readonly string[] = []
): void {
  const pointer = pointerOf(path);
  const match = ruleFor(shapeOf(pointer));
  const found =
    match?.rule.leafOnly === true && (isObject(node) || Array.isArray(node)) ? undefined : match;
  if (found !== undefined) {
    const { rule } = found;
    if (rule.notCompared !== undefined) {
      walk.members.push({
        member: name,
        pointer,
        verdict: "not compared",
        detail: rule.notCompared,
      });
      return;
    }
    const kind = rule.kind ?? "identifier";
    const api = rule.api === undefined ? (node as Scalar) : rule.api(node);
    const reading: Reading =
      rule.page === undefined
        ? { none: "the member table names no page member" }
        : rule.page(walk.page, { ...keys, ...found.keys });
    record(walk, { member: name, pointer, kind }, api, reading);
    return;
  }
  if (Array.isArray(node)) {
    const fields = rowKeys[`${shapeOf(pointer)}/*`] ?? [];
    for (const [position, row] of node.entries()) {
      const rowValues = keysOfRow(row, fields, position);
      for (const field of fields) walk.keys.push(pointerOf([...path, position, field]));
      // A row is named by its keys as the answer writes them, not by the keys it joins by.
      const shown = isObject(row)
        ? fields.flatMap((field) => {
            const value = row[field];
            return value === undefined || value === null ? [] : [String(value)];
          })
        : [];
      const rowName =
        shown.length === fields.length && shown.length > 0 ? shown.join("/") : `#${position}`;
      visit(
        walk,
        row,
        [...path, position],
        `${name}[${rowName}]`,
        { ...keys, ...rowValues },
        fields
      );
    }
    return;
  }
  if (isObject(node)) {
    for (const [member, held] of Object.entries(node)) {
      if (skip.includes(member)) continue;
      visit(walk, held, [...path, member], name === "" ? member : `${name}.${member}`, keys);
    }
    return;
  }
  walk.unexplained.push(pointer);
}

const readShapes = [...itemRules.flatMap((rule) => rule.pageShape ?? []), ...pageKeys];
const readPatterns = readShapes.map((shape) => patternOf(shape, false));
const skipShapes = pageSkips.map(({ shape }) => shape);
const skipPatterns = skipShapes.map((shape) => patternOf(shape, false));

/**
 * The numbers the page shows that no rule reads. A page member that stands for a whole part of
 * the answer, such as a null split, is read when a rule reads anything inside it.
 */
function unreadPageMembers(page: Experiment): string[] {
  const shapes = new Set(leaves(page as unknown as Json).map(shapeOf));
  return [...shapes]
    .filter(
      (shape) =>
        !readPatterns.some((pattern) => pattern.test(shape)) &&
        ![...readShapes, ...skipShapes].some((read) => read.startsWith(`${shape}/`)) &&
        !skipPatterns.some((pattern) => pattern.test(shape))
    )
    .toSorted();
}

const held = (node: Json, name: string): Json =>
  isObject(node) && node[name] !== undefined ? (node[name] as Json) : null;

const rows = (node: Json): Json[] => (Array.isArray(node) ? node : []);

const text = (node: Json): string => (node === null ? "" : String(node));

const sessionKey = (host: string, id: string) => `${host}/${id}`;

/**
 * Rows the page shows that the API's answer does not hold. The walk over the API's answer cannot
 * see them: it reads what the API sends, and a row that the API leaves out has no leaf there.
 */
function pageRows(api: Json, page: Experiment): Compared[] {
  const out: Compared[] = [];
  const missing = (member: string, detail: string) =>
    out.push({ member, pointer: "", verdict: "different", detail });
  const apiRoles = rows(held(api, "roles"));
  const roleNames = apiRoles.map((role) => text(held(role, "role")));
  for (const role of page.roles) {
    const found = apiRoles[roleNames.indexOf(role.role)];
    if (found === undefined) {
      missing(`roles[${role.role}]`, "the page shows the role and the answer has no such role");
      continue;
    }
    for (const state of Object.keys(role.states ?? {}))
      if (held(held(found, "states"), state) === null)
        missing(
          `roles[${role.role}].states.${state}`,
          "the page shows the state and the answer does not"
        );
    const top = rows(held(found, "top")).map((session) =>
      sessionKey(text(held(session, "host")), text(held(session, "session_id")))
    );
    const shown = role.top.map((session) => sessionKey(session.host, session.sessionId));
    const order = shown.slice(0, Math.min(shown.length, top.length));
    if (order.join(" ") !== top.slice(0, order.length).join(" "))
      missing(
        `roles[${role.role}].top order`,
        `the page lists ${order.join(", ")}; the answer lists ${top.slice(0, order.length).join(", ")}`
      );
  }
  const listed = new Set([
    ...rows(held(api, "sessions")).map((session) =>
      sessionKey(text(held(session, "host")), text(held(session, "session_id")))
    ),
    ...apiRoles.flatMap((role) =>
      rows(held(role, "top")).map((session) =>
        sessionKey(text(held(session, "host")), text(held(session, "session_id")))
      )
    ),
  ]);
  for (const session of page.roles.flatMap((role) => role.top))
    if (!listed.has(sessionKey(session.host, session.sessionId)))
      missing(
        `sessions[${sessionKey(session.host, session.sessionId)}]`,
        "the page shows the session and the answer lists it in neither sessions nor the role's top"
      );

  const delivered = held(api, "delivered");
  const classes = rows(held(held(api, "total"), "tools")).map((tool) => text(held(tool, "class")));
  if (page.tools.state === "costed")
    for (const tool of page.tools.classes)
      if (!classes.includes(tool.class))
        missing(
          `total.tools[${tool.class}]`,
          "the page shows the tool class and the answer does not"
        );
  const otherClasses = rows(held(held(api, "others"), "tools")).map((tool) =>
    text(held(tool, "class"))
  );
  for (const tool of page.others?.tools ?? [])
    if (!otherClasses.includes(tool.class))
      missing(
        `others.tools[${tool.class}]`,
        "the page shows the tool class and the answer does not"
      );
  for (const [list, key] of [
    ["pulls", "sha"],
    ["commits", "sha"],
    ["days", "day"],
  ] as const) {
    const keys = rows(held(delivered, list)).map((row) => text(held(row, key)));
    const shown = page.delivered[list].map((row) => ("sha" in row ? row.sha : row.day));
    for (const value of shown)
      if (!keys.some((apiKey) => timeKey(apiKey) === timeKey(value)))
        missing(`delivered.${list}[${value}]`, `the page shows it and the answer's ${list} do not`);
  }
  for (const list of ["pulls", "commits"] as const)
    for (const change of page.delivered[list]) {
      const answered = rows(held(delivered, list)).find(
        (row) => text(held(row, "sha")) === change.sha
      );
      if (answered === undefined) continue;
      const files = rows(held(answered, "changed_paths")).map((file) => text(held(file, "path")));
      for (const file of change.changedPaths ?? [])
        if (!files.includes(file.path))
          missing(
            `delivered.${list}[${change.sha}].changed_paths[${file.path}]`,
            "the page lists the file and the answer's change does not"
          );
    }
  const measures = rows(held(held(api, "grades"), "measures")).map((measure) =>
    text(held(measure, "measure"))
  );
  for (const measure of page.graded.measures ?? [])
    if (!measures.includes(measure.measure))
      missing(
        `grades.measures[${measure.measure}]`,
        "the page shows the measure and the answer does not"
      );
  // The page's one run of the experiment's own record: each reading it shows is a reading of the
  // answer's record, by its time and step, and each value it shows is a value of that reading. The
  // walk over the answer compares the values the answer holds; a value it leaves out has no leaf.
  // A record holds one reading at a time and step, so a second one there fails. A reading's time
  // is its instant, or its text where it is not RFC 3339 (`timeKey`), so two unreadable times
  // differ and a text never joins an instant.
  const readingKey = (at: string, step: string | number) => `${timeKey(at)}/${step}`;
  const readings = new Map<string, Json>();
  for (const reading of rows(held(held(api, "record"), "readings"))) {
    const [at, step] = [text(held(reading, "at")), text(held(reading, "step"))];
    const key = readingKey(at, step);
    if (readings.has(key))
      missing(`record.readings[${at}/${step}]`, "the answer's record holds the reading twice");
    readings.set(key, reading);
  }
  for (const run of page.record.runs)
    for (const reading of run.readings) {
      const found = readings.get(readingKey(reading.at, reading.step));
      if (found === undefined) {
        missing(
          `record.readings[${reading.at}/${reading.step}]`,
          "the page shows the reading and the answer's record does not"
        );
        continue;
      }
      for (const metric of Object.keys(reading.values))
        if (held(held(found, "values"), metric) === null)
          missing(
            `record.readings[${reading.at}/${reading.step}].values.${metric}`,
            "the page shows the value and the answer's reading does not"
          );
    }
  // The page's run names the version of the record it shows: the answer's record source's version.
  const version = text(held(held(held(api, "sources"), "record"), "version"));
  for (const run of page.record.runs) {
    const shown = run.version ?? "";
    if (timeKey(shown) !== timeKey(version))
      missing(
        "record.runs.version",
        `the page's run is of version ${shown || "none"} and the answer's record source of ${version || "none"}`
      );
  }
  return out;
}

export function compare(api: Json, page: Experiment): Comparison {
  const walk: Walk = { page, answer: api, members: [], keys: [], unexplained: [] };
  visit(walk, api, [], "", {});
  return {
    members: [...walk.members, ...pageRows(api, page)],
    keys: walk.keys.toSorted(),
    unexplained: walk.unexplained.toSorted(),
    unread: unreadPageMembers(page),
  };
}
