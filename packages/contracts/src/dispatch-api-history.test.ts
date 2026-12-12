import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  ActorActSchema,
  ActorOriginSchema,
  ActorSchema,
  AnchorSchema,
  anchorFields,
  commentEventPayloadFields,
  commentFields,
  HISTORICAL_TREE_SHAPES,
  HISTORY_PROJECTION_ID_PATTERN,
  HistoricalIssueTreeAnswerSchema,
  HistoricalIssueTreeReadSchema,
  HistoricalTreeAnchorNodeSchema,
  HistoricalTreeAnchorSchema,
  HistoricalTreeAskOptionSchema,
  HistoricalTreeAskSchema,
  HistoricalTreeBlockAnchorSchema,
  HistoricalTreeBlockPinSchema,
  HistoricalTreeCheckSchema,
  HistoricalTreeDecisionKeepSchema,
  HistoricalTreeDecisionLinkSchema,
  HistoricalTreeDecisionSchema,
  HistoricalTreeDocumentAnchorSchema,
  HistoricalTreeDocumentSchema,
  HistoricalTreeDocumentsSchema,
  HistoricalTreeEndSchema,
  HistoricalTreeGraphNodeSchema,
  HistoricalTreeHistorySchema,
  HistoricalTreeIncompleteSchema,
  HistoricalTreeLinkParentSchema,
  HistoricalTreeNeedSchema,
  HistoricalTreeNodeAnchorSchema,
  HistoricalTreeNodeSchema,
  HistoricalTreeParentSchema,
  HistoricalTreePlanSchema,
  HistoricalTreeResultSchema,
  HistoricalTreeRetractionSchema,
  HistoricalTreeSegmentSchema,
  type HistoricalTreeShapeRule,
  HistoricalTreeTupleSchema,
  HistoricalTreeWaitingChangeSchema,
  parseAsOfAbsent,
} from "./dispatch-api";

/**
 * The issue tree's answer at a stored version, read the way a client must read it: its body and
 * its `Dispatch-As-Of-Absent` pointers together (`HistoricalIssueTreeAnswerSchema`). The answers
 * are the Go types' own encoding, which `TestHistoricalTreeFieldInventory` in
 * `packages/envoy/internal/dispatch/api` writes into `fixtures/historical-tree/` with `-update`;
 * each row changes one member of one of them.
 */

const FIXTURES = path.join(import.meta.dir, "../fixtures/historical-tree");

type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
type JsonObject = { [key: string]: Json };
type Answer = { body: JsonObject; absent: string[] };

/** Each fixture's text by its name, read from its file the first time a row asks for it. */
const fixtureTexts = new Map<string, string>();

/** A fixture answer as a reader holds it: the body, and the pointers its header names. Each call
 *  parses the fixture's text again, so each row changes a copy of its own. */
function answer(name: string): Answer {
  let text = fixtureTexts.get(name);
  if (text === undefined) {
    text = readFileSync(path.join(FIXTURES, `${name}.json`), "utf8");
    fixtureTexts.set(name, text);
  }
  const written: { header: string; body: JsonObject } = JSON.parse(text);
  return { body: written.body, absent: parseAsOfAbsent(written.header) };
}

function object(value: Json | undefined): JsonObject {
  if (value === null || value === undefined || typeof value !== "object" || Array.isArray(value)) {
    throw new Error(`${JSON.stringify(value)} is no object`);
  }
  return value;
}

/** The object at path below value, each step a member's name or an element's index. */
function at(value: Json, ...steps: readonly (string | number)[]): JsonObject {
  let held: Json | undefined = value;
  for (const step of steps) {
    held = typeof step === "number" && Array.isArray(held) ? held[step] : object(held)[step];
  }
  return object(held);
}

/** What the schema of the whole answer says is wrong with candidate, nothing where it reads. */
function problems(candidate: Answer): string[] {
  const parsed = HistoricalIssueTreeAnswerSchema.safeParse(candidate);
  return parsed.success ? [] : parsed.error.issues.map(({ message }) => message);
}

function without(absent: readonly string[], ...pointers: readonly string[]): string[] {
  return absent.filter((pointer) => !pointers.includes(pointer));
}

/** absent with neither pointer nor any pointer below it. */
function outside(absent: readonly string[], pointer: string): string[] {
  return absent.filter((held) => held !== pointer && !held.startsWith(`${pointer}/`));
}

/** The object that holds the member pointer names, below body, and the member's name. */
function holder(body: JsonObject, pointer: string): [JsonObject, string] {
  const tokens = pointer.slice(1).split("/");
  const steps = tokens.map((token) => (/^[0-9]+$/.test(token) ? Number(token) : token));
  const member = String(steps.pop());
  return [at(body, ...steps), member];
}

/** The value of the member pointer names, below body. */
function valueAt(body: JsonObject, pointer: string): Json {
  const [object, member] = holder(body, pointer);
  const value = object[member];
  if (value === undefined) throw new Error(`${pointer} names no member the body holds`);
  return value;
}

/** Leaves out of body the member pointer names, where body holds it. */
function leaveOut(body: JsonObject, pointer: string): void {
  const [object, member] = holder(body, pointer);
  delete object[member];
}

/** One member of a fixture answer, by its pointer, and the change a row makes to the answer
 *  first. */
type MemberRow = {
  readonly name: string;
  readonly pointer: string;
  readonly change?: (candidate: Answer) => void;
};

/** A member of a fixture answer where it does not apply, and a value the answer may not hold
 *  there: the one another member holds (`from`, its pointer), or a value of its own. */
type InapplicableRow = MemberRow & {
  readonly held: { readonly from: string } | { readonly value: Json };
};

/** The members a schema declares: an object's, every form's of a union. It reads the definition
 *  zod keeps on each schema (`def`). */
function keysOf(schema: unknown): Set<string> {
  const def = schema !== null && typeof schema === "object" && "def" in schema ? schema.def : null;
  if (def === null || typeof def !== "object" || !("type" in def)) {
    throw new Error(`${String(schema)} is no zod schema`);
  }
  if (def.type === "object" && "shape" in def && typeof def.shape === "object") {
    return new Set(Object.keys(def.shape ?? {}));
  }
  if (def.type === "union" && "options" in def && Array.isArray(def.options)) {
    return new Set(def.options.flatMap((option: unknown) => [...keysOf(option)]));
  }
  if (def.type === "readonly" && "innerType" in def) return keysOf(def.innerType);
  if (def.type === "lazy" && "getter" in def && typeof def.getter === "function") {
    return keysOf(def.getter());
  }
  throw new Error(`no object's schema: ${String(def.type)}`);
}

const SHAPE_SCHEMAS: Readonly<Record<string, unknown>> = {
  HistoricalIssueTreeRead: HistoricalIssueTreeReadSchema,
  HistoricalTreeHistory: HistoricalTreeHistorySchema,
  HistoricalTreeIncomplete: HistoricalTreeIncompleteSchema,
  HistoricalTreeDocuments: HistoricalTreeDocumentsSchema,
  HistoricalTreeTuple: HistoricalTreeTupleSchema,
  HistoricalTreeEnd: HistoricalTreeEndSchema,
  HistoricalTreeNode: HistoricalTreeNodeSchema,
  HistoricalTreeParent: HistoricalTreeParentSchema,
  HistoricalTreeDocument: HistoricalTreeDocumentSchema,
  HistoricalTreeAsk: HistoricalTreeAskSchema,
  AskOption: HistoricalTreeAskOptionSchema,
  HistoricalTreeDecision: HistoricalTreeDecisionSchema,
  DecisionLink: HistoricalTreeDecisionLinkSchema,
  GraphNode: HistoricalTreeGraphNodeSchema,
  NodeParent: HistoricalTreeLinkParentSchema,
  BlockPin: HistoricalTreeBlockPinSchema,
  DecisionKeep: HistoricalTreeDecisionKeepSchema,
  HistoricalTreeWaitingChange: HistoricalTreeWaitingChangeSchema,
  HistoricalTreeResult: HistoricalTreeResultSchema,
  CheckResultRetracted: HistoricalTreeRetractionSchema,
  HistoricalTreeCheck: HistoricalTreeCheckSchema,
  HistoricalTreePlan: HistoricalTreePlanSchema,
  HistoricalTreeNeed: HistoricalTreeNeedSchema,
  HistoricalTreeDocumentAnchor: HistoricalTreeDocumentAnchorSchema,
  HistoricalTreeNodeAnchor: HistoricalTreeNodeAnchorSchema,
  HistoricalTreeAnchorNode: HistoricalTreeAnchorNodeSchema,
  HistoricalTreeSegment: HistoricalTreeSegmentSchema,
  HistoricalTreeBlockAnchor: HistoricalTreeBlockAnchorSchema,
  Actor: ActorSchema,
  ActorOrigin: ActorOriginSchema,
  ActorAct: ActorActSchema,
};

const ANSWERS = ["a1-spec-v1", "a8-spec-v2-page-1", "a9-plan-v1-file", "a10-spec-v1-missing"];

describe("HistoricalTreeAbsentMembers", () => {
  test("each schema declares the members the inventory gives its object", () => {
    const shapes: Readonly<Record<string, HistoricalTreeShapeRule>> = HISTORICAL_TREE_SHAPES;
    const objects = Object.keys(shapes).filter((name) => "members" in (shapes[name] ?? {}));
    expect(objects.sort()).toEqual(Object.keys(SHAPE_SCHEMAS).sort());
    for (const [name, rule] of Object.entries(shapes)) {
      if (!("members" in rule)) continue;
      const carried = Object.entries(rule.members)
        .filter(([, held]) => held.class !== "excluded")
        .map(([member]) => member);
      const declared = [...keysOf(SHAPE_SCHEMAS[name])];
      expect({ name, declared: declared.sort() }).toEqual({ name, declared: carried.sort() });
    }
  });

  test("each answer the Go types write reads with its pointers", () => {
    for (const name of [...ANSWERS, "every-shape"]) {
      expect({ name, problems: problems(answer(name)) }).toEqual({ name, problems: [] });
    }
  });

  test("an unknown member left out needs its pointer, and its pointer needs it left out", () => {
    const spec = answer("a1-spec-v1");
    expect(problems({ ...spec, absent: without(spec.absent, "/nodes/1/rank") })).toContain(
      "/nodes/1/rank is left out and not named"
    );
    at(spec.body, "nodes", 1).rank = null;
    expect(problems(spec)).toContain("/nodes/1/rank names a member the answer holds");
    expect(problems({ ...spec, absent: without(spec.absent, "/nodes/1/rank") })).toEqual([]);
  });

  test("null, false, zero, an empty text and an empty list are values, never left out", () => {
    const spec = answer("a1-spec-v1");
    spec.body.tuples = [];
    at(spec.body, "nodes", 0).author = [];
    at(spec.body, "nodes", 0).attributes = {};
    at(spec.body, "nodes", 0).checks = 0;
    at(spec.body, "nodes", 3, "anchor").occurrence = 0;
    const known = without(
      spec.absent,
      "/tuples",
      "/nodes/0/author",
      "/nodes/0/attributes",
      "/nodes/0/checks",
      "/nodes/3/anchor/occurrence"
    );
    expect(problems({ ...spec, absent: known })).toEqual([]);
    const shapes = answer("every-shape");
    expect(at(shapes.body, "nodes", 0, "document").position).toBe(0);
    expect(at(shapes.body, "nodes", 1, "decision").waiting_review).toBe(false);
    expect(problems({ ...shapes, absent: without(shapes.absent, "/nodes/9/text") })).toContain(
      "/nodes/9/text is left out and not named"
    );
    at(shapes.body, "nodes", 9).text = "";
    at(shapes.body, "nodes", 0, "decision").waiting_review = false;
    const read = without(shapes.absent, "/nodes/9/text", "/nodes/0/decision/waiting_review");
    expect(problems({ ...shapes, absent: read })).toEqual([]);
  });

  test("a pointer names one member the answer leaves out, never an element or more", () => {
    const spec = answer("a1-spec-v1");
    const named = (pointer: string) => problems({ ...spec, absent: [...spec.absent, pointer] });
    expect(named("/nodes/0")).toContain(
      "/nodes/0 names an element of a list, not a member of an object"
    );
    expect(named("/nodes/*/rank")).toContain(
      "/nodes/*/rank stands for many members; the header names each by its concrete pointer"
    );
    expect(named("/history")).toContain("/history names a member the answer holds");
    expect(named("/nodes/0/id")).toContain("/nodes/0/id names a member the answer holds");
    expect(named("/cursor")).toContain("/cursor names a member the answer holds");
    expect(named("/nodes/0/read_only")).toContain(
      "/nodes/0/read_only names a member that is never unknown here"
    );
    expect(named("/remaining")).toContain("/remaining names a member that is never unknown here");
    expect(named("/view_of/spec")).toContain(
      "/view_of/spec names no member the answer may leave out"
    );
    expect(named("/nodes/99/rank")).toContain(
      "/nodes/99/rank names no member the answer may leave out"
    );
    expect(named("nodes/0/rank")).toContain("nodes/0/rank is no JSON pointer to a member");
    expect(named("/nodes/0/rank")).toContain("/nodes/0/rank is named twice");
  });

  test("a member that may not apply is left out with its pointer or without", () => {
    const spec = answer("a1-spec-v1");
    expect(problems({ ...spec, absent: [...spec.absent, "/nodes/0/text_tree"] })).toEqual([]);
    const shapes = answer("every-shape");
    delete at(shapes.body, "nodes", 5, "plan").size;
    delete at(shapes.body, "nodes", 3, "result").retracted;
    expect(problems(shapes)).toEqual([]);
    expect(problems({ ...shapes, absent: [...shapes.absent, "/nodes/5/plan/size"] })).toEqual([]);
  });

  test("a member its object may not carry is left out with its pointer or without", () => {
    const unanswered = (candidate: Answer) => {
      delete at(candidate.body, "nodes", 2, "ask").answer;
      candidate.absent = [...candidate.absent, "/nodes/2/ask/answer"];
    };
    const unsure = (candidate: Answer) => {
      delete at(candidate.body, "nodes", 3, "anchor").orphaned;
      candidate.absent = [...candidate.absent, "/nodes/3/anchor/orphaned"];
    };
    const rows: readonly MemberRow[] = [
      { name: "every-shape", pointer: "/nodes/9/title" },
      { name: "every-shape", pointer: "/nodes/7/anchor" },
      { name: "every-shape", pointer: "/nodes/2/block_anchor" },
      { name: "every-shape", pointer: "/nodes/8/edited_at" },
      { name: "every-shape", pointer: "/nodes/5/plan" },
      { name: "every-shape", pointer: "/nodes/2/decision", change: unanswered },
      { name: "a1-spec-v1", pointer: "/nodes/3/anchor/occurrence", change: unsure },
      { name: "a1-spec-v1", pointer: "/nodes/3/anchor/container_node_id", change: unsure },
    ];
    for (const { name, pointer, change } of rows) {
      const candidate = answer(name);
      change?.(candidate);
      leaveOut(candidate.body, pointer);
      const absent = outside(candidate.absent, pointer);
      const unnamed = problems({ ...candidate, absent });
      expect({ pointer, unnamed }).toEqual({ pointer, unnamed: [] });
      const named = problems({ ...candidate, absent: [...absent, pointer] });
      expect({ pointer, named }).toEqual({ pointer, named: [] });
    }
  });

  test("a member the object around it shows applies is written, or left out and named", () => {
    const pin = "/nodes/0/decision/links/0/to/pin";
    const askBlock = (candidate: Answer) => {
      at(candidate.body, "nodes", 4).supertag = "ask";
      delete at(candidate.body, "nodes", 4).check;
    };
    const planView = (candidate: Answer) => {
      candidate.body.view = "plan";
    };
    const removed = (candidate: Answer) => {
      at(candidate.body, "nodes", 0, "decision", "links", 0, "to", "pin").state = "removed";
      candidate.absent = without(candidate.absent, `${pin}/state`);
    };
    const rows: readonly MemberRow[] = [
      { name: "a1-spec-v1", pointer: "/nodes/0/checks" },
      { name: "a1-spec-v1", pointer: "/nodes/3/anchor/occurrence" },
      { name: "every-shape", pointer: "/nodes/0/decision" },
      { name: "every-shape", pointer: "/nodes/1/decision" },
      { name: "every-shape", pointer: "/nodes/2/ask" },
      { name: "every-shape", pointer: "/nodes/3/result" },
      { name: "every-shape", pointer: "/nodes/4/check" },
      { name: "every-shape", pointer: "/nodes/4/ask", change: askBlock },
      { name: "every-shape", pointer: "/nodes/5/plan/needs/1/half" },
      { name: "every-shape", pointer: "/nodes/6/plan/start" },
      { name: "every-shape", pointer: "/nodes/6/plan/done" },
      { name: "every-shape", pointer: "/nodes/7/anchor/container_node_id" },
      { name: "every-shape", pointer: "/nodes/0/decision/links/0/to/block_id" },
      { name: "every-shape", pointer: "/nodes/0/decision/links/0/to/document" },
      { name: "every-shape", pointer: "/nodes/0/decision/links/0/to/changed_version" },
      { name: "every-shape", pointer: "/nodes/5/plan", change: planView },
      { name: "every-shape", pointer: `${pin}/removed_version`, change: removed },
    ];
    for (const { name, pointer, change } of rows) {
      const candidate = answer(name);
      change?.(candidate);
      leaveOut(candidate.body, pointer);
      const absent = outside(candidate.absent, pointer);
      const unnamed = problems({ ...candidate, absent });
      expect({ pointer, unnamed }).toEqual({
        pointer,
        unnamed: [`${pointer} is left out and not named`],
      });
      const named = problems({ ...candidate, absent: [...absent, pointer] });
      expect({ pointer, named }).toEqual({ pointer, named: [] });
    }
  });

  test("a lens finding holds its block id without a document or changed version", () => {
    const candidate = answer("every-shape");
    const lens = "80720000-0000-4000-8000-000000000401";
    at(candidate.body, "nodes", 0, "decision", "links", 0)["to"] = {
      kind: "lens_block",
      id: `lens/${lens}#finding`,
      block_id: "finding",
      ref: `dispatch://lens/${lens}#b-finding`,
      parent: { kind: "lens", id: lens, ref: `dispatch://lens/${lens}` },
      parent_version: null,
    };
    candidate.absent = outside(candidate.absent, "/nodes/0/decision/links/0/to/pin");
    expect(problems(candidate)).toEqual([]);
  });

  test("a member where it does not apply is left out, named nowhere, and never held", () => {
    const pin = "/nodes/0/decision/links/0/to/pin";
    const changed = (candidate: Answer) => {
      at(candidate.body, "nodes", 0, "decision", "links", 0, "to", "pin").state = "changed";
      candidate.absent = without(candidate.absent, `${pin}/state`);
    };
    // The decision's link names its issue, a target that is no block, in place of the block.
    const issueTarget = (candidate: Answer) => {
      const to = at(candidate.body, "nodes", 0, "decision", "links", 0, "to");
      Object.assign(to, { kind: "issue", id: "HIST-1", ref: "dispatch://HIST-1" });
      for (const member of ["block_id", "document", "changed_version"]) delete to[member];
    };
    const shapes = "every-shape";
    const rows: readonly InapplicableRow[] = [
      { name: "a9-plan-v1-file", pointer: "/remaining", held: { value: 1 } },
      { name: shapes, pointer: "/nodes/0/view_of", held: { value: "HIST-1" } },
      { name: shapes, pointer: "/nodes/4/checks", held: { value: 2 } },
      { name: shapes, pointer: "/nodes/0/ask", held: { from: "/nodes/2/ask" } },
      { name: shapes, pointer: "/nodes/2/decision", held: { from: "/nodes/1/decision" } },
      { name: shapes, pointer: "/nodes/4/decision", held: { from: "/nodes/0/decision" } },
      { name: shapes, pointer: "/nodes/2/ask/answer_tree", held: { value: { type: "doc" } } },
      { name: shapes, pointer: "/nodes/0/plan", held: { from: "/nodes/5/plan" } },
      { name: shapes, pointer: "/nodes/5/plan/start", held: { from: "/nodes/6/plan/start" } },
      { name: shapes, pointer: "/nodes/6/plan/start/done", held: { from: "/nodes/6/plan/done" } },
      { name: shapes, pointer: "/nodes/5/plan/needs/0/half", held: { value: "done" } },
      {
        name: "a1-spec-v1",
        pointer: "/nodes/3/anchor/container_node_id",
        held: { value: "HIST-1/spec#r-one" },
      },
      { name: shapes, pointer: "/nodes/7/anchor/occurrence", held: { value: 0 } },
      { name: shapes, pointer: "/nodes/0/edited_at", held: { from: "/nodes/7/edited_at" } },
      { name: shapes, pointer: "/nodes/1/deleted_by", held: { from: "/nodes/8/deleted_by" } },
      { name: shapes, pointer: "/nodes/1/document", held: { from: "/nodes/0/document" } },
      { name: "a1-spec-v1", pointer: "/nodes/3/block_id", held: { from: "/nodes/0/block_id" } },
      { name: shapes, pointer: "/nodes/0/title", held: { from: "/nodes/9/title" } },
      { name: shapes, pointer: "/nodes/1/anchor", held: { from: "/nodes/8/anchor" } },
      { name: shapes, pointer: "/nodes/0/block_anchor", held: { from: "/nodes/1/block_anchor" } },
      { name: shapes, pointer: "/nodes/1/result", held: { from: "/nodes/3/result" } },
      { name: shapes, pointer: "/nodes/0/check", held: { from: "/nodes/4/check" } },
      {
        name: shapes,
        pointer: "/nodes/0/decision/links/0/to/deleted_at",
        held: { from: "/nodes/8/deleted_at" },
      },
      {
        name: shapes,
        pointer: "/nodes/0/decision/links/0/to/document",
        change: issueTarget,
        held: { value: "dispatch://HIST-1/spec" },
      },
      {
        name: shapes,
        pointer: "/nodes/0/decision/links/0/to/block_id",
        change: issueTarget,
        held: { value: "r-probe" },
      },
      { name: shapes, pointer: `${pin}/removed_version`, change: changed, held: { value: 2 } },
    ];
    for (const { name, pointer, change, held } of rows) {
      const candidate = answer(name);
      change?.(candidate);
      expect({ pointer, unnamed: problems(candidate) }).toEqual({ pointer, unnamed: [] });
      const named = problems({ ...candidate, absent: [...candidate.absent, pointer] });
      expect({ pointer, named }).toEqual({
        pointer,
        named: [`${pointer} names a member that is never unknown here`],
      });
      const [object, member] = holder(candidate.body, pointer);
      object[member] = "value" in held ? held.value : valueAt(candidate.body, held.from);
      expect({ pointer, held: problems(candidate) }).toEqual({
        pointer,
        held: expect.arrayContaining([`${pointer} is held where it does not apply`]),
      });
    }
  });

  test("beside a cursor an incomplete answer leaves remaining out, and names it", () => {
    const page = answer("a8-spec-v2-page-1");
    expect(problems({ ...page, absent: without(page.absent, "/remaining") })).toContain(
      "/remaining is left out and not named"
    );
    page.body.remaining = 1;
    expect(problems({ ...page, absent: without(page.absent, "/remaining") })).toContain(
      "remaining counts the nodes after a page beside a cursor, of a complete answer"
    );
    const shapes = answer("every-shape");
    delete shapes.body.remaining;
    expect(problems(shapes)).toContain(
      "beside a cursor, a complete answer counts the nodes after the page"
    );
  });

  test("comments_before is null only where the comments are complete", () => {
    const page = answer("a8-spec-v2-page-1");
    page.body.comments_before = null;
    expect(problems({ ...page, absent: without(page.absent, "/comments_before") })).toContain(
      "comments_before is null only where the comments are complete"
    );
    const spec = answer("a1-spec-v1");
    delete spec.body.comments_before;
    expect(problems({ ...spec, absent: [...spec.absent, "/comments_before"] })).toContain(
      "complete comments always say whether older comments remain"
    );
  });

  test("history is always there, and its values are closed", () => {
    const changed = (change: Readonly<JsonObject>) => {
      const page = answer("a8-spec-v2-page-1");
      Object.assign(at(page.body, "history"), change);
      return problems(page);
    };
    expect(changed({ content: "markdown" })).toEqual([]);
    const spec = answer("a1-spec-v1");
    delete spec.body.history;
    expect(problems(spec)).not.toEqual([]);
    expect(changed({ content: "unknown" })).not.toEqual([]);
    expect(changed({ membership: "complete" })).toContain(
      "incomplete is [] exactly where the membership is complete"
    );
    const incomplete = at(answer("a8-spec-v2-page-1").body, "history").incomplete;
    const reversed = Array.isArray(incomplete) ? [...incomplete].reverse() : [];
    expect(changed({ incomplete: reversed })).toContain(
      "incomplete holds each part and reason once, sorted by part and then by reason"
    );
    expect(changed({ boundary: "recording_event" })).toContain(
      "no_recording_event names a version no event recorded (boundary none)"
    );
    expect(changed({ content: "nodes" })).toContain(
      "a node-store version, and only one, is bounded by its commit position"
    );
    expect(changed({ reason: "none" })).not.toEqual([]);
  });

  test("every object of the answer is strict", () => {
    const steps: readonly (readonly (string | number)[])[] = [
      [],
      ["history"],
      ["nodes", 0],
      ["nodes", 0, "decision", "links", 0, "to"],
      ["nodes", 0, "decision", "links", 0, "to", "pin"],
      ["nodes", 6, "plan", "start"],
      ["nodes", 7, "anchor"],
      ["nodes", 8, "anchor", "segments", 0],
      ["nodes", 7, "author", 0, "origin"],
    ];
    for (const step of steps) {
      const shapes = answer("every-shape");
      at(shapes.body, ...step).unknown_member = true;
      expect({ step, read: problems(shapes).length === 0 }).toEqual({ step, read: false });
    }
  });

  test("an actor keeps every optional member it recorded, and gains none", () => {
    const shapes = answer("every-shape");
    const parsed = HistoricalIssueTreeAnswerSchema.parse(shapes);
    expect<unknown>(parsed.body.nodes[7]?.author).toEqual(at(shapes.body, "nodes", 7).author);
    expect<unknown>(parsed.body.nodes[8]?.author).toEqual(at(shapes.body, "nodes", 8).author);
    const origin = Object.keys(at(shapes.body, "nodes", 7, "author", 0, "origin"));
    expect(origin.sort()).toEqual([...keysOf(ActorOriginSchema)].sort());
  });

  test("a projection-only identity is a block holding no placement a write could name", () => {
    const spec = answer("a1-spec-v1");
    expect(HISTORY_PROJECTION_ID_PATTERN.test(String(at(spec.body, "nodes", 1).id))).toBe(true);
    expect(HISTORY_PROJECTION_ID_PATTERN.test(String(at(spec.body, "nodes", 0).id))).toBe(false);
    at(spec.body, "nodes", 1).placement_seq = 7;
    const placed = without(spec.absent, "/nodes/1/placement_seq");
    expect(problems({ ...spec, absent: placed })).toContain(
      "a projection-only block holds no placement revision a write could name"
    );
    const twice = answer("a1-spec-v1");
    const id = String(at(twice.body, "nodes", 1).id);
    at(twice.body, "nodes", 2).id = id;
    expect(problems(twice)).toContain(`two nodes share the id ${id}`);
  });

  test("a nested member goes from known to unknown to not applying as the contract says", () => {
    const shapes = answer("every-shape");
    at(shapes.body, "nodes", 0, "decision", "kept").kept_at = "2026-10-01T00:02:00Z";
    at(shapes.body, "nodes", 0, "decision").waiting_change = {
      comment_id: "80720000-0000-4000-8000-000000000306",
      created_at: "2026-10-01T00:02:30Z",
    };
    delete at(shapes.body, "nodes", 2, "ask").answer;
    const kept = without(shapes.absent, "/nodes/0/decision/kept/kept_at");
    const known = [...without(kept, "/nodes/0/decision/waiting_change"), "/nodes/2/ask/answer"];
    expect(problems({ ...shapes, absent: known })).toEqual([]);
    expect(problems(shapes)).toContain("/nodes/2/ask/answer is left out and not named");
    const declined = answer("every-shape");
    at(declined.body, "nodes", 2, "ask").answer_tree = { type: "doc" };
    expect(problems(declined)).toContain("answer_tree stands beside an answer's words alone");
    const issue = answer("every-shape");
    expect(problems({ ...issue, absent: without(issue.absent, "/nodes/6/view_of") })).toContain(
      "/nodes/6/view_of is left out and not named"
    );
    at(issue.body, "nodes", 0).converted = false;
    expect(problems(issue)).toContain("only an issue node carries converted");
  });
});

describe("HistoricalTreeDoesNotWidenDefaultAnchor", () => {
  const anchor = {
    artifact_id: "80720000-0000-4000-8000-000000000005",
    block_id: "r-mark",
    mark_id: "m-second",
    version: 1,
    quote: "echo",
    orphaned: false,
  };
  const historical = {
    occurrence: 1,
    container_node_id: "HIST-5/spec#r-mark",
    node: { kind: "block", id: "HIST-5/spec#r-mark", state: "live" },
    segments: [{ block: "HIST-5/spec#r-mark", from: 5, to: 9 }],
  };

  test("a comment's default anchor, in its read and its event, keeps its six members", () => {
    expect(Object.keys(anchorFields).sort()).toEqual(Object.keys(anchor).sort());
    for (const reader of [AnchorSchema, commentFields.anchor, commentEventPayloadFields.anchor]) {
      expect(reader.safeParse(anchor).success).toBe(true);
      for (const [member, value] of Object.entries(historical)) {
        const read = reader.safeParse({ ...anchor, [member]: value }).success;
        expect({ member, read }).toEqual({ member, read: false });
      }
    }
  });

  test("the tree's own anchor reads the default anchor and carries what it does not", () => {
    expect(HistoricalTreeAnchorSchema.safeParse(anchor).success).toBe(true);
    expect(HistoricalTreeAnchorSchema.safeParse({ ...anchor, occurrence: 1 }).success).toBe(true);
    const segmented = { ...anchor, segments: historical.segments };
    expect(HistoricalTreeAnchorSchema.safeParse(segmented).success).toBe(false);
    const shapes = answer("every-shape");
    const orphaned = at(shapes.body, "nodes", 7, "anchor");
    expect(AnchorSchema.safeParse(orphaned).success).toBe(false);
    const { container_node_id: _container, ...stored } = orphaned;
    expect(AnchorSchema.safeParse(stored).success).toBe(true);
    const onNode = at(shapes.body, "nodes", 8, "anchor");
    expect(AnchorSchema.safeParse(onNode).success).toBe(false);
    expect(HistoricalTreeAnchorSchema.safeParse(onNode).success).toBe(true);
  });
});
