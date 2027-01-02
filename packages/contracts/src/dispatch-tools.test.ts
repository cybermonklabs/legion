import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { namesMissing } from "@legion/test-fixtures/names-whole";
import { z } from "zod";
import { goValueLists } from "../scripts/gen-go-value-lists";
import { ISSUE_TITLE_MAX } from "./dispatch-api";
import {
  DISPATCH_HANDOFF_BODY_MAX,
  type DispatchToolSpec,
  dispatchToolSchema,
  dispatchToolSpecs,
  ISSUE_STATUS_OPTIONS,
  ISSUE_UPDATE_PATCH_FIELDS,
  PROJECT_KEY_RULE,
  pathKeepsBytesOf,
  SEARCH_QUERY_MAX,
  uploadExtensionOf,
  uploadTypeFrom,
} from "./dispatch-tools";
import { VerifiedCloseRequestSchema } from "./dispatch-verified-close";
import { type SchemaApi, type SchemaNode, zodSchemaApi } from "./tool-schema";

const schemaApi = zodSchemaApi(z);

interface Recorder extends SchemaNode<Recorder> {
  readonly calls: readonly string[];
}

function recordingSchemaApi(): {
  readonly api: SchemaApi<Recorder>;
  readonly fields: Array<readonly [string, Recorder]>;
} {
  const fields: Array<readonly [string, Recorder]> = [];
  const node = (calls: readonly string[]): Recorder => ({
    calls,
    optional: () => node([...calls, "optional"]),
    nullable: () => node([...calls, "nullable"]),
    describe: () => node([...calls, "describe"]),
  });
  const leaf = () => node([]);
  const object = (shape: Record<string, Recorder>) => {
    fields.push(...Object.entries(shape));
    return leaf();
  };
  return {
    api: {
      string: leaf,
      number: leaf,
      boolean: leaf,
      enum: leaf,
      literal: leaf,
      array: leaf,
      unknown: leaf,
      object,
      refineObject: (shape) => object(shape),
    },
    fields,
  };
}

function specFor(name: string) {
  const spec = dispatchToolSpecs.find((candidate) => candidate.name === name);
  if (!spec) throw new Error(`missing ${name}`);
  return spec;
}

function argumentDescription(name: string, field: string): string {
  const fields = specFor(name).arguments(schemaApi) as unknown as Record<
    string,
    { description?: string; unwrap?: () => { description?: string } }
  >;
  const argument = fields[field];
  return argument?.description ?? argument?.unwrap?.().description ?? "";
}

function goListValues(packageDirectory: string, name: string): string[] {
  const directory = join(import.meta.dir, "../../envoy/internal", packageDirectory);
  for (const file of readdirSync(directory)) {
    if (!file.endsWith(".go") || file.endsWith("_test.go")) continue;
    const source = readFileSync(join(directory, file), "utf8");
    const entries = source.match(new RegExp(`^var ${name} = \\[\\]string\\{([^}]*)\\}$`, "m"))?.[1];
    if (entries === undefined) continue;
    return entries
      .split(",")
      .map((entry) => entry.trim())
      .filter((entry) => entry !== "")
      .map((entry) => {
        const text = entry.startsWith('"')
          ? entry
          : source.match(new RegExp(`^const ${entry} = (".*")$`, "m"))?.[1];
        if (text === undefined) throw new Error(`${file} declares no string constant ${entry}`);
        return JSON.parse(text);
      });
  }
  throw new Error(`no file of ${directory} declares the list ${name}`);
}

const validCalls = {
  dispatch_issue: { project: "DSP", title: "Native workspace" },
  dispatch_issue_update: { issue: "DSP-1", status: "in_progress" },
  dispatch_issue_blocker_add: specFor("dispatch_issue_blocker_add").example,
  dispatch_issue_blocker_remove: specFor("dispatch_issue_blocker_remove").example,
  dispatch_milestone: specFor("dispatch_milestone").example,
  dispatch_claim: { issue: "DSP-1" },
  dispatch_ask: specFor("dispatch_ask").example,
  dispatch_edit_ask: { ...specFor("dispatch_edit_ask").example, multiple: false, urgency: "high" },
  dispatch_resolve_ask: {
    ask: "ask-1",
    kind: "retracted",
    reason: "A newer question supersedes this one.",
  },
  dispatch_answer: specFor("dispatch_answer").example,
  dispatch_resolve_comment: { comment: "dispatch://DSP-1/comment/comment-1" },
  dispatch_reopen_comment: { comment: "dispatch://DSP-1/comment/comment-1" },
  dispatch_follow: { ask: "ask-1" },
  dispatch_unfollow: { comment: "comment-1" },
  dispatch_followers: { comment: "comment-1" },
  dispatch_comment: { issue: "DSP-1", body: "Looks good." },
  dispatch_suggest: {
    issue: "DSP-1",
    artifact: "spec",
    quote: "old wording",
    replace_with: "new wording",
  },
  dispatch_accept_suggestion: { comment: "dispatch://DSP-1/comment/comment-1" },
  dispatch_reject_suggestion: { comment: "comment-1" },
  dispatch_edit_comment: {
    comment: "dispatch://DSP-1/comment/comment-1",
    body: "Corrected: the retry window is 72 hours.",
  },
  dispatch_delete_comment: { comment: "dispatch://DSP-1/comment/comment-1" },
  dispatch_message: { issue: "DSP-1", body: "Implementation started." },
  dispatch_edit_message: {
    message: "dispatch://DSP-1/message/message-1",
    body: "Corrected: the export runs at 02:00 UTC.",
  },
  dispatch_delete_message: { message: "dispatch://DSP-1/message/message-1" },
  dispatch_send_to_agent: specFor("dispatch_send_to_agent").example,
  dispatch_doc_edit: {
    issue: "DSP-1",
    artifact: "spec",
    ops: [{ op: "replace", find: "old", with: "new" }],
  },
  dispatch_doc_read: { issue: "DSP-1" },
  dispatch_spec_form: { issue: "DSP-1" },
  dispatch_request_approval: {
    issue: "DSP-1",
    summary: "A live sync replaces the nightly export.",
  },
  dispatch_plan_approve: { issue: "DSP-1", version: 2 },
  dispatch_parent_approve: {
    issue: "DSP-1",
    spec_version: 2,
    divides: { read: "dispatch://DSP-2/spec#b-read" },
  },
  dispatch_review: { issue: "DSP-1", version: 2, verdict: "approved" },
  dispatch_result: {
    issue: "DSP-1",
    check: "k1",
    verdict: "pass",
    commit: "1111111111111111111111111111111111111111",
  },
  dispatch_deploy: { repo: "acme/widgets", program: "renderer", commit: "a".repeat(40) },
  dispatch_deploys: { repo: "acme/widgets", program: "renderer" },
  dispatch_merge_bot_shadow: specFor("dispatch_merge_bot_shadow").example,
  dispatch_merge_bot_staging: specFor("dispatch_merge_bot_staging").example,
  dispatch_merge_bot_stop: specFor("dispatch_merge_bot_stop").example,
  dispatch_merge_bot_resume: specFor("dispatch_merge_bot_resume").example,
  dispatch_merge_bot_stops: specFor("dispatch_merge_bot_stops").example,
  dispatch_results: { issue: "DSP-1" },
  dispatch_artifact: { issue: "DSP-1", name: "design.pdf", path: "design.pdf" },
  dispatch_artifact_delete: { project: "CORE", artifact: "runbook-md" },
  dispatch_artifact_restore: { issue: "DSP-1", artifact: "design.md" },
  dispatch_artifact_rename: { project: "CORE", artifact: "runbook.md", name: "Release runbook.md" },
  dispatch_read: { issue: "DSP-1" },
  dispatch_search: { query: "astrolabe" },
  dispatch_related: { project: "CORE", title: "Retry failed webhook deliveries" },
  dispatch_config: { action: "get", setting: "legion-daemon", project: "CORE" },
  dispatch_next_issue: { project: "CORE" },
  dispatch_delivery_rank: { project: "CORE", body: { returned: [], starting: [] } },
  dispatch_issues: { project: "ACME" },
  dispatch_project: { key: "CORE", name: "Core" },
  dispatch_projects: {},
  dispatch_priorities: { project: ["DSP"] },
  dispatch_architecture_sync: { project: "CORE" },
  dispatch_architecture_source: specFor("dispatch_architecture_source").example,
  dispatch_spec_source: specFor("dispatch_spec_source").example,
  dispatch_open_asks: {},
  dispatch_answers: {},
  dispatch_whoami: {},
  dispatch_limits: {},
  dispatch_api: specFor("dispatch_api").example,
  dispatch_handoff_write: specFor("dispatch_handoff_write").example,
  dispatch_handoff_read: { issue: "DSP-1", phase: "implement", version: 2 },
  dispatch_steps: { issue: "DSP-1" },
  dispatch_plans: { project: "INFRA" },
  dispatch_inbox: {},
} as const;

function schemaFor(name: keyof typeof validCalls) {
  return dispatchToolSchema(specFor(name), schemaApi);
}

function expectNotAProjectKey(schema: z.ZodType, inputs: readonly Record<string, unknown>[]): void {
  for (const input of inputs) {
    const refused = schema.safeParse(input);
    expect(refused.success, JSON.stringify(input)).toBe(false);
    expect(
      refused.error?.issues.map((issue) => issue.message),
      JSON.stringify(input)
    ).toEqual([`project is not a project key: ${PROJECT_KEY_RULE}`]);
  }
}

const REQUEST_UUID = "3f9d1c52-8a4e-4b7a-9f0e-2d6c1b5a7e93";

const ISSUE_UPDATE_DONE_RULE =
  "status done requires a nonblank reason. An ordinary close posts it as a comment before closing; a fold records it on the event; an ended close sends it as the reason of Dispatch's close request.";
const reasonOnlyWithDone = (status: string): string =>
  `reason goes only with status done: it is the note posted on the issue as it closes, and ${status} closes nothing. Drop reason, or set status done to close the issue.`;

const COMMENT_OWNER_RULE =
  "Use issue or a supported ref, unless session names the direct-post session or reply_to alone names a comment. For a document not attached to an issue, use project and artifact.";
const COMMENT_SESSION_RULE =
  "Use session alone for a direct post. Omit issue, project, artifact, quote, ref, reply_to_ask, turn, under, after and responds_to.";
const READ_COMMENT_RULE =
  "Use comment without issue, project, artifact, ref or message to read a conversation.";

const GO_KEEPS_PATH = /^(?:[\w.~$&+,/:;=@!'()*[\]-]|%[0-9a-f]{2})*$/i;

function servedPath(path: string): string[] | undefined {
  const route = path.split("?", 1)[0] ?? "";
  if (/%(?![0-9a-f]{2})/i.test(route)) return undefined;
  const decoded = (text: string) =>
    text.replace(/%([0-9a-f]{2})/gi, (_, octet) => String.fromCharCode(Number.parseInt(octet, 16)));
  const kept = GO_KEEPS_PATH.test(route);
  const segments: string[] = [];
  for (const segment of (kept ? route : decoded(route)).split("/")) {
    if (segment === "..") segments.pop();
    else if (segment !== "" && segment !== ".") segments.push(kept ? decoded(segment) : segment);
  }
  return segments;
}

function servedAsSessionMove(path: string): boolean {
  return servedPath(path)?.slice(0, 3).join("/") === "api/v2/session-moves";
}

function servedInternally(path: string): boolean {
  return servedPath(path)?.slice(0, 2).join("/") === "api/internal";
}

describe("zodSchemaApi", () => {
  test("rejects fractional values when integers are required", () => {
    expect(schemaApi.number({ int: true }).safeParse(1.5).success).toBe(false);
  });

  test("names how far an over-limit string is over its cap", () => {
    const result = schemaFor("dispatch_issue_update").safeParse({
      issue: "DSP-1",
      title: "x".repeat(ISSUE_TITLE_MAX + 50),
    });
    expect(result.success).toBe(false);
    expect(result.error?.issues.map((issue) => issue.message)).toEqual([
      `is 50 characters over the ${ISSUE_TITLE_MAX}-character limit (${ISSUE_TITLE_MAX + 50}/${ISSUE_TITLE_MAX})`,
    ]);
  });

  test("rejects arrays beyond their maximum length", () => {
    expect(
      schemaApi
        .array(schemaApi.string(), { max: 8 })
        .safeParse(Array.from({ length: 9 }, () => "item")).success
    ).toBe(false);
  });

  test("refuses every value outside a literal set", () => {
    const field = schemaApi.literal([false, "optional", "required"] as const);

    expect([false, "optional", "required"].map((value) => field.safeParse(value).success)).toEqual([
      true,
      true,
      true,
    ]);
    expect(field.safeParse("none").success).toBe(false);
  });

  test("takes every value of a literal set on a host whose own literal holds one value", () => {
    const oneValueLiteral = {
      ...z,
      literal: (value: unknown) => z.unknown().refine((input) => input === value),
    };

    const field = zodSchemaApi(oneValueLiteral).literal([false, "optional", "required"] as const);

    expect(field.safeParse("optional").success).toBe(true);
    expect(field.safeParse(false).success).toBe(true);
  });
});

describe("dispatchToolSpecs", () => {
  test("each tool states its own positive whole order, and the catalogue runs by order, then name", () => {
    const names = dispatchToolSpecs.map((spec) => spec.name);
    expect(new Set(names).size).toBe(names.length);
    const orders = dispatchToolSpecs.map((spec) => spec.order);
    expect(new Set(orders).size).toBe(orders.length);
    for (const spec of dispatchToolSpecs) {
      expect(Number.isInteger(spec.order) && spec.order > 0, spec.name).toBe(true);
    }
    const byOrderThenName = [...dispatchToolSpecs].sort(
      (left, right) =>
        left.order - right.order || (left.name < right.name ? -1 : left.name > right.name ? 1 : 0)
    );
    expect(names).toEqual(byOrderThenName.map((spec) => spec.name));
  });

  test("each list that the generated Go tools take from Go holds this package's values, in its order", () => {
    expect(goValueLists.size).toBeGreaterThan(0);
    for (const [values, list] of goValueLists) {
      const { directory, name } = list.declaration ?? {
        directory: `dispatch/${list.package}`,
        name: list.name,
      };
      expect(goListValues(directory, name), `${list.package}.${list.name}`).toEqual([...values]);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("builds every dispatch tool on real Zod and accepts its valid invocation", () => {
    for (const [name, args] of Object.entries(validCalls) as Array<
      [keyof typeof validCalls, (typeof validCalls)[keyof typeof validCalls]]
    >) {
      expect(schemaFor(name).safeParse(args).success, name).toBe(true);
    }
  });

  test("config validates new-issue values and has no per-project rank order", () => {
    const schema = schemaFor("dispatch_config");
    for (const call of [
      { action: "get", setting: "delivery-rank-order", project: "CORE" },
      { action: "set", setting: "delivery-rank-order", value: "priority_first", project: "CORE" },
      { action: "unset", setting: "delivery-rank-order", project: "CORE" },
    ]) {
      expect(
        schema.safeParse(call).error?.issues.map((issue) => issue.message),
        JSON.stringify(call)
      ).toEqual(["Unknown setting delivery-rank-order."]);
    }
    for (const value of ['{"label":"new","session":"sess-1"}', '{"label":"","session":""}']) {
      expect(schema.safeParse({ action: "set", setting: "new-issue", value }).success).toBe(true);
    }
    for (const value of [
      "{}",
      '{"label":"new"}',
      '{"label":1,"session":""}',
      "[]",
      "null",
      "bad",
      '{"label":"new","session":"sess-1","actor":0}',
      '{"label":"new","session":"sess-1","Actor":{"kind":"session","id":"S2"}}',
      '{"label":"new","session":"sess-1","ACTOR":{"kind":"session","id":"S2"}}',
      '{"label":"new","session":"sess-1","Label":"other"}',
      '{"label":"new","session":"sess-1","__proto__":{"actor":"S2"}}',
      '{"label":"new","session":"sess-1","constructor":"x"}',
      '{"label":"new","session":"sess-1","write_recipients":[]}',
    ]) {
      expect(schema.safeParse({ action: "set", setting: "new-issue", value }).success).toBe(false);
    }
    expect(schema.safeParse({ action: "unset", setting: "new-issue" }).success).toBe(true);
  });

  test("config validates project scope at the command boundary", () => {
    const schema = schemaFor("dispatch_config");
    expect(schema.safeParse({ action: "get", setting: "legion-daemon" }).success).toBe(false);
    expect(
      schema.safeParse({ action: "get", setting: "legion-daemon", project: "bad" }).success
    ).toBe(false);
    expect(schema.safeParse({ action: "get", setting: "new-issue", project: "CORE" }).success).toBe(
      false
    );
    expect(
      schema.safeParse({ action: "get", setting: "legion-daemon", project: "CORE" }).success
    ).toBe(true);
    expect(schema.safeParse({ action: "list", project: "bad" }).success).toBe(false);
  });

  test("reads as a native array: Array.isArray, JSON.stringify, concat and its length", () => {
    const specs = [...dispatchToolSpecs];
    expect(Array.isArray(dispatchToolSpecs)).toBe(true);
    expect(Object.prototype.toString.call(dispatchToolSpecs)).toBe("[object Array]");
    expect(JSON.stringify(dispatchToolSpecs)).toBe(JSON.stringify(specs));
    expect(JSON.parse(JSON.stringify(dispatchToolSpecs))).toHaveLength(specs.length);
    const head: unknown[] = ["head"];
    expect(head.concat(dispatchToolSpecs)).toEqual(["head", ...specs]);
    expect(Object.getOwnPropertyDescriptor(dispatchToolSpecs, "length")).toEqual({
      value: specs.length,
      writable: true,
      enumerable: false,
      configurable: false,
    });
  });

  test("dispatch_related takes a project key and refuses anything else by name", () => {
    const schema = schemaFor("dispatch_related");

    expect(schema.safeParse({ project: "CORE", text: "a draft spec" }).success).toBe(true);
    expect(schema.safeParse({ title: "no project" }).success).toBe(false);
    expectNotAProjectKey(schema, [
      { project: "core", title: "Retry deliveries" },
      { project: "", title: "Retry deliveries" },
    ]);
  });

  test("dispatch_delivery_rank checks the route's JSON body shape without checking rank semantics", () => {
    const schema = schemaFor("dispatch_delivery_rank");
    const body = { returned: [], starting: [] };
    expect(schema.safeParse({ project: "CORE", body }).success).toBe(true);
    expect(
      schema.safeParse({
        project: "CORE",
        body: { ...body, holding: ["CORE-1"], waiting: ["CORE-2"] },
      }).success
    ).toBe(true);
    expect(
      schema.safeParse({
        project: "CORE",
        body: { returned: ["not a key", "not a key"], starting: [], waiting: ["elsewhere"] },
      }).success
    ).toBe(true);
    expect(schema.safeParse({ body: { issues: ["CORE-1", "OPS-2"] } }).success).toBe(true);
    expect(schema.safeParse({ body: { issues: [] } }).success).toBe(true);
    expect(schema.safeParse({ body: { issues: ["not a key", "not a key"] } }).success).toBe(true);
    for (const badBody of [
      null,
      [],
      "{}",
      {},
      { returned: [] },
      { starting: [] },
      { returned: "CORE-1", starting: [] },
      { returned: [1], starting: [] },
      { ...body, holding: null },
      { ...body, waiting: [false] },
      { ...body, issues: ["CORE-1"] },
      { ...body, misspelled: [] },
    ]) {
      expect(schema.safeParse({ project: "CORE", body: badBody }).success).toBe(false);
    }
    expect(schema.safeParse({ project: "CORE" }).success).toBe(false);
    expect(schema.safeParse({ body }).success).toBe(false);
    expect(schema.safeParse({ project: "CORE", body, issue: "CORE-1" }).success).toBe(false);
    for (const badBody of [
      {},
      { returned: [], starting: [] },
      { issues: ["CORE-1"], returned: [] },
      { issues: ["CORE-1"], starting: [] },
      { issues: ["CORE-1"], holding: [] },
      { issues: ["CORE-1"], waiting: [] },
      { issues: "CORE-1" },
      { issues: [1] },
      { issues: ["CORE-1", false] },
      { issues: ["CORE-1"], misspelled: [] },
    ]) {
      expect(schema.safeParse({ body: badBody }).success, JSON.stringify(badBody)).toBe(false);
    }
    expect(schema.safeParse({}).success).toBe(false);
    expectNotAProjectKey(schema, [
      { project: "", body },
      { project: "core", body },
    ]);
  });

  test("project-update is not offered as a tool", () => {
    expect(dispatchToolSpecs.map((spec): string => spec.name)).not.toContain(
      "dispatch_project_update"
    );
  });

  test("dispatch_search accepts a query at the limit and refuses one character over by name", () => {
    const schema = schemaFor("dispatch_search");

    expect(schema.safeParse({ query: "x".repeat(SEARCH_QUERY_MAX) }).success).toBe(true);
    const over = schema.safeParse({ query: "x".repeat(SEARCH_QUERY_MAX + 1) });
    expect(over.error?.issues.map((issue) => issue.message)).toEqual([
      `is 1 characters over the ${SEARCH_QUERY_MAX}-character limit (${SEARCH_QUERY_MAX + 1}/${SEARCH_QUERY_MAX}); search with a short phrase of a few words, not a passage`,
    ]);
  });

  test("dispatch_search takes a project key or none, and refuses anything else by name", () => {
    const schema = schemaFor("dispatch_search");

    for (const project of [undefined, "", "AB", "K8S", "LEGION", "LEGSMOKE", "ABCDEFGHIJ"]) {
      expect(schema.safeParse({ query: "ok", project }).success).toBe(true);
    }
    expectNotAProjectKey(
      schema,
      [
        "A",
        "ABCDEFGHIJK",
        "1ABC",
        "legion",
        " LEGION",
        "LEGION\n",
        "LEGION\nX",
        "LEGION-1",
        "中".repeat(100),
      ].map((project) => ({ query: "ok", project }))
    );
  });

  test("dispatch_architecture_sync takes one owner/name repository or none, refusing anything else by name", () => {
    const schema = schemaFor("dispatch_architecture_sync");

    for (const repo of [
      undefined,
      "acme/infra",
      "sjawhar/legion",
      "Owner-1/repo.name_2",
      "mona-cat_octo/arch",
      "a/..b",
    ]) {
      expect(schema.safeParse({ project: "CORE", repo }).success, String(repo)).toBe(true);
    }
    for (const repo of [
      "",
      "acme",
      "acme/",
      "/infra",
      "acme/infra/extra",
      "acme/.",
      "acme/..",
      " acme/infra",
      "acme/in fra",
      "acme/infra\n",
    ]) {
      const refused = schema.safeParse({ project: "CORE", repo });
      expect(
        refused.error?.issues.map((issue) => issue.message),
        JSON.stringify(repo)
      ).toEqual(["repo is not a repository: give it as owner/name, such as acme/infra."]);
    }
  });

  test.each(["dispatch_architecture_source", "dispatch_spec_source"] as const)(
    "%s lists sources but refuses writes and write-only fields",
    (name) => {
      const schema = schemaFor(name);
      expect(schema.safeParse({ action: "list", project: "CORE" }).success).toBe(true);
      for (const call of [
        { action: "add", project: "CORE", repo: "acme/infra", branch: "main" },
        { action: "remove", project: "CORE", repo: "acme/infra" },
        { action: "list", project: "CORE", repo: "acme/infra" },
        { action: "list", project: "CORE", branch: "main" },
      ]) {
        expect(schema.safeParse(call).success, JSON.stringify(call)).toBe(false);
      }
    }
  );

  test("dispatch_issue_update takes advances_revision beside advances, never alone", () => {
    const update = schemaFor("dispatch_issue_update");

    for (const advances of [["ship-the-daemon", "cut-the-latency"], []]) {
      const args = { issue: "DSP-1", advances, advances_revision: 7 };
      expect(update.safeParse(args).success, JSON.stringify(args)).toBe(true);
    }
    expect(update.safeParse({ issue: "DSP-1", advances: [], advances_revision: "7" }).success).toBe(
      false
    );
    const alone = update.safeParse({ issue: "DSP-1", advances_revision: 7 });
    expect(alone.success).toBe(false);
    const createFields = specFor("dispatch_issue").arguments(schemaApi) as Record<string, unknown>;
    expect(Object.keys(createFields)).toContain("advances");
    expect(Object.keys(createFields)).not.toContain("advances_revision");
  });

  test("dispatch_message needs an issue unless in_reply_to answers a direct message", () => {
    const schema = schemaFor("dispatch_message");

    expect(
      schema.safeParse({ in_reply_to: "message-1", body: "Answering your message." }).success
    ).toBe(true);
    expect(schema.safeParse({ body: "Implementation started." }).success).toBe(false);
    expect(schema.safeParse({ issue: "DSP-1", body: "Implementation started." }).success).toBe(
      true
    );
  });

  test("dispatch_result records a result or retracts one, and never both at once", () => {
    const schema = schemaFor("dispatch_result");
    const record = validCalls.dispatch_result;
    const refusal = (args: Record<string, unknown>) =>
      schema.safeParse(args).error?.issues.map((issue) => issue.message);

    expect(schema.safeParse(record).success).toBe(true);
    expect(schema.safeParse({ ...record, role: "tester" }).success).toBe(true);
    expect(
      schema.safeParse({ retract: "res-2", reason: "The run read a stale build." }).success
    ).toBe(true);
    expect(refusal({ retract: "res-2" })).toEqual([
      "retract needs reason, the words that say why the result is wrong.",
    ]);
    expect(refusal({ retract: "res-2", reason: "Stale build.", ...record })).toEqual([
      "retract takes reason alone, and this call also carries issue, check, verdict, commit. Retract the result, then record a new one with a call of its own.",
    ]);
    expect(refusal({ retract: "res-2", reason: "Stale build.", role: "tester" })).toEqual([
      "retract takes reason alone, and this call also carries role. Retract the result, then record a new one with a call of its own.",
    ]);
    expect(refusal({ retract: "res-2", reason: "\u0085" })).toEqual([
      "retract needs reason, the words that say why the result is wrong.",
    ]);
    expect(schema.safeParse({ retract: "res-2", reason: "\uFEFF" }).success).toBe(true);
    expect(refusal({ ...record, reason: "Stale build." })).toEqual([
      "Use --reason with --retract or --carried-from. Otherwise omit --reason.",
    ]);
    const { check: _check, commit: _commit, ...partial } = record;
    expect(refusal(partial)).toEqual([
      "recording a result needs check, commit. Pass retract with the id of a result recorded before, and reason with why that result is wrong, to retract it.",
    ]);
  });

  test("dispatch_result carry takes screenshots but refuses run counters", () => {
    const schema = schemaFor("dispatch_result");
    const carry = {
      issue: "DSP-1",
      check: "k1",
      commit: "1".repeat(40),
      carried_from: "2".repeat(40),
      reason: "Only an unrelated guide changed.",
      screenshots: ["dispatch://DSP-1/artifact/proof"],
    };
    expect(schema.safeParse(carry).success).toBe(true);
    expect(schema.safeParse({ ...carry, verdict: "pass" }).success).toBe(false);
    for (const counter of ["failed", "skipped", "excluded"]) {
      expect(
        schema.safeParse({ ...carry, [counter]: 0 }).error?.issues.map((issue) => issue.message)
      ).toEqual([`--carried-from cannot be used with --${counter}.`]);
    }
  });

  test("dispatch_result with project is a CI job's result of a check of the spec files, and takes check, verdict, commit and observed alone", () => {
    const schema = schemaFor("dispatch_result");
    const refusal = (args: Record<string, unknown>) =>
      schema.safeParse(args).error?.issues.map((issue) => issue.message);
    const rule =
      "With project, the call records a CI job's result of a check of the spec files. It takes project, check, verdict, commit and observed, and no other argument.";
    const job = {
      project: "ACME",
      check: "p-1",
      verdict: "could_not_run",
      commit: "1111111111111111111111111111111111111111",
      observed: "panic: test timed out after 10m0s",
    };

    expect(schema.safeParse(job).success).toBe(true);
    const { observed: _observed, ...bare } = job;
    expect(schema.safeParse({ ...bare, verdict: "pass" }).success).toBe(true);
    for (const [field, value] of [
      ["issue", "DSP-1"],
      ["role", "implementer"],
      ["surface", "api"],
      ["run", "go test ./..."],
      ["negative_control", "The test without its check."],
      ["failed", 0],
      ["skipped", 0],
      ["excluded", 0],
      ["screenshots", []],
      ["retract", "res-2"],
      ["reason", "The run read a stale build."],
    ] as const) {
      expect(refusal({ ...job, [field]: value }), field).toEqual([
        `${rule} This call also carries ${field}.`,
      ]);
    }
    const { commit: _commit, verdict: _verdict, ...partial } = job;
    expect(refusal(partial)).toEqual([`a CI job's result needs verdict, commit. ${rule}`]);
    expect(refusal({ ...validCalls.dispatch_result, verdict: "could_not_run" })).toEqual([
      "verdict could_not_run goes with project alone: a role's result of a check of a Verification document is pass or fail.",
    ]);
  });

  test("dispatch_deploy takes the commit of a SHA-256 repository, 64 hex digits, as it takes 40, and refuses any other length", () => {
    const schema = schemaFor("dispatch_deploy");
    const deploy = validCalls.dispatch_deploy;
    expect(schema.safeParse({ ...deploy, commit: "c7".repeat(32) }).success).toBe(true);
    expect(schema.safeParse({ ...deploy, commit: "a".repeat(40) }).success).toBe(true);
    for (const commit of ["a".repeat(39), "a".repeat(63), "a".repeat(65), "C7".repeat(32)]) {
      expect(
        schema.safeParse({ ...deploy, commit }).error?.issues.map((issue) => issue.message),
        commit
      ).toEqual(["commit must be 40 lowercase hex characters, or 64 for a SHA-256 repository"]);
    }
  });

  test("dispatch_merge_bot_stop and dispatch_merge_bot_resume take a GitHub repository and a reason of 1 to 500 characters, and dispatch_merge_bot_stops an optional repository, a limit of 0 to 200 and a page", () => {
    const repoRule = "repo must be owner/name, a GitHub repository's name";
    const reasonRule = "reason must say why, in 1 to 500 characters";
    for (const name of ["dispatch_merge_bot_stop", "dispatch_merge_bot_resume"] as const) {
      const schema = schemaFor(name);
      const refusal = (args: Record<string, unknown>) =>
        schema.safeParse(args).error?.issues.map((issue) => issue.message);
      for (const reason of ["main is red", "x".repeat(500), "🛑".repeat(500)]) {
        expect(schema.safeParse({ repo: "Acme/Widgets.git", reason }).success, name).toBe(true);
      }
      for (const reason of ["", " \t\n", "x".repeat(501), "🛑".repeat(501)]) {
        expect(refusal({ repo: "acme/widgets", reason }), `${name} ${reason}`).toEqual([
          reasonRule,
        ]);
      }
      expect(refusal({ repo: "acme/widgets" }), name).toEqual([
        "Invalid input: expected string, received undefined",
      ]);
      for (const repo of ["acme", "acme/widgets/x", "-acme/widgets", "acme/..", "acme/.git"]) {
        expect(refusal({ repo, reason: "main is red" }), `${name} ${repo}`).toEqual([repoRule]);
      }
      expect(
        refusal({ repo: "acme/widgets", reason: "main is red", day: "2026-12-07" }),
        name
      ).toHaveLength(1);
    }

    const stops = schemaFor("dispatch_merge_bot_stops");
    for (const args of [
      {},
      { repo: "acme/widgets", limit: 0, page: "next-page", json: true },
      { limit: 200 },
    ]) {
      expect(stops.safeParse(args).success, JSON.stringify(args)).toBe(true);
    }
    expect(stops.safeParse({ repo: "acme" }).error?.issues.map((issue) => issue.message)).toEqual([
      repoRule,
    ]);
    for (const args of [
      { limit: -1 },
      { limit: 201 },
      { limit: 2.5 },
      { page: "" },
      { page_token: "next-page" },
    ]) {
      expect(stops.safeParse(args).success, JSON.stringify(args)).toBe(false);
    }
  });

  test("dispatch_results requires one owner and a commit for project results", () => {
    const schema = schemaFor("dispatch_results");
    const refusal = (args: Record<string, unknown>) =>
      schema.safeParse(args).error?.issues.map((issue) => issue.message);
    const project = {
      project: "ACME",
      commit: "1111111111111111111111111111111111111111",
      check: "p-1",
      json: true,
    };

    expect(schema.safeParse(project).success).toBe(true);
    expect(schema.safeParse({ project: "ACME", commit: project.commit }).success).toBe(true);
    expect(schema.safeParse({ issue: "DSP-1", at: project.commit, brief: true }).success).toBe(
      true
    );
    expect(schema.safeParse({ issue: "DSP-1", json: true }).success).toBe(true);
    expect(schema.safeParse({ issue: "DSP-1", at: project.commit, json: true }).success).toBe(true);
    for (const args of [{}, { ...project, issue: "DSP-1" }, { project: "ACME" }]) {
      expect(refusal(args)).toHaveLength(1);
    }
    expect(
      refusal({ ...project, at: project.commit, brief: true, as_of: "2026-11-10T12:00:00Z" })
    ).toEqual([
      "With project, the read takes commit, check and json alone, and this call also carries at, brief, as_of.",
    ]);
    expect(refusal({ issue: "DSP-1", commit: project.commit, check: "p-1" })).toEqual([
      "With issue, the read takes at, brief, as_of and json alone, and this call also carries commit, check.",
    ]);
    expect(schema.safeParse({ issue: "DSP-1", commit: project.commit, json: true }).success).toBe(
      false
    );
    expect(schema.safeParse({ issue: "DSP-1", check: "p-1", json: true }).success).toBe(false);
    const issueWithProjectFields = {
      issue: "DSP-1",
      commit: project.commit,
      check: "p-1",
    };
    const problems = refusal({ ...issueWithProjectFields, json: true });
    expect(problems).toEqual(refusal(issueWithProjectFields));
    for (const field of ["at", "brief", "as_of", "json", "commit", "check"]) {
      expect(problems?.[0], field).toMatch(new RegExp(`\\b${field}\\b`, "u"));
    }
  });

  test("dispatch_comment takes session alone as its owner, with reply_to, a delivery mode and a mention", () => {
    const schema = schemaFor("dispatch_comment");
    const post = { session: "ses-b", body: "Is the dashboard still down?" };

    expect(schema.safeParse(post).success).toBe(true);
    expect(schema.safeParse({ ...post, delivery: "btw" }).success).toBe(true);
    expect(schema.safeParse({ ...post, reply_to: "comment-1" }).success).toBe(true);
    expect(schema.safeParse({ ...post, mentions: ["session:ses-c"] }).success).toBe(true);
    expect(schema.safeParse({ ...post, mentions: ["role:architect"] }).success).toBe(true);
    expect(schema.safeParse({ ...post, session: "" }).success).toBe(false);
    expect(schema.safeParse({ ...post, delivery: "shout" }).success).toBe(false);
    for (const beside of [
      { issue: "DSP-1" },
      { project: "CORE" },
      { artifact: "spec" },
      { quote: "the dashboard" },
      { ref: "dispatch://DSP-1" },
      { reply_to_ask: "ask-1" },
      { turn: "agent" },
      { under: "dispatch://DSP-1" },
      { after: "dispatch://DSP-1" },
      { responds_to: "dispatch://DSP-1/comment/6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c" },
    ]) {
      const refused = schema.safeParse({ ...post, ...beside });
      expect(refused.success, JSON.stringify(beside)).toBe(false);
      expect(
        refused.error?.issues.map((issue) => issue.message),
        JSON.stringify(beside)
      ).toEqual([COMMENT_SESSION_RULE]);
    }
  });

  test("dispatch_comment takes the delivery mode its mentions are sent in", () => {
    const schema = schemaFor("dispatch_comment");
    const comment = { issue: "DSP-1", body: "Over to you.", mentions: ["role:architect"] };

    for (const delivery of ["btw", "aside", "steer"]) {
      expect(schema.safeParse({ ...comment, delivery }).success, delivery).toBe(true);
    }
    expect(schema.safeParse({ ...comment, delivery: "shout" }).success).toBe(false);
  });

  test("dispatch_comment takes a bare reply_to as its owner", () => {
    const schema = schemaFor("dispatch_comment");
    const reply = { reply_to: "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c", body: "On it." };

    expect(schema.safeParse(reply).success).toBe(true);
    expect(schema.safeParse({ ...reply, issue: "DSP-1" }).success).toBe(true);
    for (const call of [
      { ...reply, artifact: "spec" },
      { ...reply, quote: "the dashboard" },
      { ...reply, project: "CORE" },
      { reply_to_ask: "ask-1", body: "On it." },
    ]) {
      const refused = schema.safeParse(call);
      expect(refused.success, JSON.stringify(call)).toBe(false);
      expect(
        refused.error?.issues.map((issue) => issue.message),
        JSON.stringify(call)
      ).toEqual([COMMENT_OWNER_RULE]);
    }
  });

  test("dispatch_read reads a comment's conversation by comment id alone", () => {
    const schema = schemaFor("dispatch_read");
    const comment = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";

    expect(schema.safeParse({ comment }).success).toBe(true);
    for (const beside of [
      { issue: "DSP-1" },
      { project: "CORE", artifact: "runbook" },
      { ref: "dispatch://DSP-1" },
    ]) {
      const refused = schema.safeParse({ comment, ...beside });
      expect(refused.success, JSON.stringify(beside)).toBe(false);
      expect(
        refused.error?.issues.map((issue) => issue.message),
        JSON.stringify(beside)
      ).toEqual([READ_COMMENT_RULE]);
    }
    expect(schema.safeParse({ comment, history: true }).success).toBe(false);
    expect(schema.safeParse({ comment, message: comment }).success).toBe(false);
  });

  test("dispatch_read reads a direct-message conversation by message id alone", () => {
    const schema = schemaFor("dispatch_read");
    const message = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";

    expect(schema.safeParse({ message }).success).toBe(true);
    for (const owner of [{ issue: "DSP-1" }, { project: "CORE", artifact: "runbook" }]) {
      expect(schema.safeParse({ message, ...owner }).success, JSON.stringify(owner)).toBe(false);
    }
    expect(schema.safeParse({}).success).toBe(false);
  });

  test("dispatch_read takes history with a ref alone", () => {
    const schema = schemaFor("dispatch_read");
    const message = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";

    expect(
      schema.safeParse({ ref: "dispatch://DSP-1/comment/comment-1", history: true }).success
    ).toBe(true);
    expect(schema.safeParse({ ref: "dispatch://DSP-1/comment/comment-1" }).success).toBe(true);
    expect(schema.safeParse({ issue: "DSP-1", history: true }).success).toBe(false);
    expect(schema.safeParse({ message, history: true }).success).toBe(false);
    expect(schema.safeParse({ issue: "DSP-1", history: false }).success).toBe(true);
  });

  test("dispatch_read takes references with an issue alone, and offset only beside references", () => {
    const schema = schemaFor("dispatch_read");

    for (const accepted of [
      { issue: "DSP-1", references: "in" },
      { issue: "DSP-1", references: "out", offset: 0 },
      { issue: "DSP-1", references: "in", offset: 250 },
    ]) {
      expect(schema.safeParse(accepted).success, JSON.stringify(accepted)).toBe(true);
    }
    for (const refused of [
      { references: "in" },
      { ref: "dispatch://DSP-1", references: "in" },
      { project: "CORE", references: "out" },
      { issue: "DSP-1", references: "sideways" },
      { issue: "DSP-1", references: "in", offset: -1 },
      { issue: "DSP-1", references: "in", offset: 1.5 },
      { issue: "DSP-1", offset: 5 },
      { issue: "DSP-1", references: "in", as_of: "2026-12-01T00:00:00Z" },
      { issue: "DSP-1", references: "in", artifact: "spec" },
      { issue: "DSP-1", references: "in", events: 5 },
      { issue: "DSP-1", references: "in", all_events: true },
      { issue: "DSP-1", references: "in", view: "plan" },
    ]) {
      expect(schema.safeParse(refused).success, JSON.stringify(refused)).toBe(false);
    }
  });

  test("dispatch_api reserves a session move with an exact POST alone, and sends no other session-move request", () => {
    const schema = schemaFor("dispatch_api");
    const path = "/api/v2/session-moves";
    expect(schema.safeParse({ path, method: "POST", body: "{}" }).success).toBe(true);
    for (const method of [undefined, "PATCH", "PUT", "DELETE"]) {
      expect(schema.safeParse({ path, method }).success).toBe(false);
    }
    for (const other of [
      `${path}/`,
      `${path}?actor=other`,
      "/api/v2/session-moves/consume",
      "/api/v2/session-moves%2Fconsume",
      "/api/v2/%73ession-moves",
      "/api/v2/%73ession-moves/assign?actor=other",
      "/api/v2//session-moves",
      "/api/v2//session-moves/consume",
      "/api/v2/%2Fsession-moves",
      "/api/v2/|/..%2Fsession-moves",
      "/api/v2/session-moves/%ff",
      "/api/v2/session-moves/consume%",
      "/api/v2/other/../session-moves",
    ]) {
      expect(schema.safeParse({ path: other, method: "POST" }).success, other).toBe(false);
    }
    const printable = Array.from({ length: 94 }, (_, index) => String.fromCharCode(33 + index));
    const sent: string[] = [];
    for (const spelling of [
      path,
      `${path}/consume`,
      "/api/v2//%73ession-moves/%61ssign",
      "/api/v2/x/..%2Fsession-moves",
      "/api/v2/x%2F..%2Fsession-moves%2Fconsume",
    ]) {
      for (let place = "/api/v2".length; place <= spelling.length; place++) {
        for (const character of printable) {
          const other = spelling.slice(0, place) + character + spelling.slice(place);
          if (
            servedAsSessionMove(other) &&
            schema.safeParse({ path: other, method: "POST" }).success
          )
            sent.push(other);
        }
      }
    }
    expect(sent).toEqual([]);
  });

  test("dispatch_api reserves a session move with a PUT at the session's own internal address, and sends no other internal request", () => {
    const schema = schemaFor("dispatch_api");
    const path = "/api/internal/session-moves/01a2bc51-bd73-7543-b1ba-33a9a14a88c2";
    const sends = (call: { path: string; method?: string; body?: string }) =>
      schema.safeParse(call).success;
    expect(sends({ path, method: "PUT", body: "{}" })).toBe(true);
    for (const method of [undefined, "POST", "PATCH", "DELETE"]) {
      expect(sends({ path, ...(method === undefined ? {} : { method }) }), method).toBe(false);
    }
    for (const other of [
      "/api/internal",
      "/api/internal/openapi",
      "/api/internal/search-coverage",
      "/api/internal/session-moves",
      "/api/internal/session-moves/",
      `${path}/`,
      `${path}/assign`,
      `${path}?actor=other`,
      "/api/internal/session-moves/.",
      "/api/internal/session-moves/..",
      "/api/internal/session-moves/%2e%2e",
      "/api/internal/session-moves/a%2F..%2F..%2Fopenapi",
    ]) {
      for (const method of [undefined, "POST", "PUT", "PATCH", "DELETE"]) {
        expect(
          sends({ path: other, ...(method === undefined ? {} : { method }) }),
          `${method} ${other}`
        ).toBe(false);
      }
    }
    const printable = Array.from({ length: 94 }, (_, index) => String.fromCharCode(33 + index));
    const sent: string[] = [];
    for (let place = "/api".length; place <= path.length; place++) {
      for (const character of printable) {
        const other = path.slice(0, place) + character + path.slice(place);
        if (!sends({ path: other, method: "PUT" }) || !servedInternally(other)) continue;
        if (!/^\/api\/internal\/session-moves\/[\w-]+$/.test(other)) sent.push(other);
      }
    }
    expect(sent).toEqual([]);
  });

  test("dispatch_api takes a route under /api/v1 or /api/v2, a write method with a body, and refuses the rest by name", () => {
    const schema = schemaFor("dispatch_api");
    const refusals = (args: Record<string, unknown>) =>
      schema.safeParse(args).error?.issues.map((issue) => issue.message);

    for (const version of ["/api/v1", "/api/v2"]) {
      expect(schema.safeParse({ path: version }).success, version).toBe(true);
      expect(schema.safeParse({ path: `${version}/issues?project=ACME` }).success, version).toBe(
        true
      );
      for (const method of ["POST", "PUT", "PATCH", "DELETE"]) {
        const call = { path: `${version}/issues/ACME-1/comments`, method };
        const named = `${method} ${version}`;
        expect(schema.safeParse(call).success, named).toBe(true);
        expect(schema.safeParse({ ...call, body: '{"body":"Looks good."}' }).success, named).toBe(
          true
        );
      }
    }
    expect(schema.safeParse({ path: "/api/v2/issues?q=/session-moves" }).success).toBe(true);
    expect(schema.safeParse({ path: "/api/v1/whoami", method: "GET" }).success).toBe(false);
    expect(refusals({ path: "/api/v1/whoami", body: "{}" })).toEqual([
      "body goes only with method: a call that names no method is a GET, which sends no body.",
    ]);
    for (const character of ['"', "<", ">", "^", "`", "{", "|", "}"]) {
      const path = `/api/v1/issues/a${character}b`;
      expect(refusals({ path }), character).toEqual([
        `path ${JSON.stringify(path)} holds before its query a character a URL parser rewrites in a path (", <, >, ^, \`, {, | or }): percent-encode it.`,
      ]);
      expect(schema.safeParse({ path: `/api/v1/issues?q=a${character}b` }).success, character).toBe(
        true
      );
    }
    for (const path of [
      "https://dispatch.internal.example/api/v1/whoami",
      "//dispatch.internal.example/api/v1/whoami",
      "\\\\dispatch.internal.example/api/v1/whoami",
      "/healthz",
      "/api/v1x",
      "/api/v2x",
      "/api/v3/me",
      "/api",
      "/api/v1/../healthz",
      "/api/v2/%2e%2e/healthz",
      "/api/v1/%2e%2e/healthz",
    ]) {
      const [refusal, ...more] = refusals({ path }) ?? [];
      expect({ path, more }).toEqual({ path, more: [] });
      expect(refusal, path).toStartWith(`path ${JSON.stringify(path)} `);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_handoff_write takes one JSON object body of any length, and a phase slug", () => {
    const schema = schemaFor("dispatch_handoff_write");
    const refusals = (args: Record<string, unknown>) =>
      schema.safeParse(args).error?.issues.map((issue) => issue.message);
    const call = { issue: "DSP-1", phase: "implement" };

    const filler = "é".repeat((DISPATCH_HANDOFF_BODY_MAX - '{"a":""}'.length) / 2);
    expect(schema.safeParse({ ...call, body: `{"a":"${filler}"}` }).success).toBe(true);
    expect(schema.safeParse({ ...call, body: `{"a":"${filler}x"}` }).success).toBe(true);
    for (const body of ["[1]", '"text"', "null", "{not json", "{} {}"]) {
      expect(refusals({ ...call, body }), body).toEqual([
        'body is not one JSON object: a handoff body is a JSON object such as {"head":"<the commit your phase ended at>","note":"<one paragraph for the next role>"}',
      ]);
    }
    for (const phase of ["Implement", "1plan", "", "a".repeat(33), "plan/x"]) {
      expect(refusals({ ...call, phase, body: "{}" }), phase).toEqual([
        "phase is not a handoff phase: a lowercase letter, then up to 31 lowercase letters, digits or hyphens, such as implement",
      ]);
    }
    expect(schema.safeParse({ ...call, body: "{}", session_id: "other" }).success).toBe(false);
    const body = argumentDescription("dispatch_handoff_write", "body");
    expect(body).toContain(`${DISPATCH_HANDOFF_BODY_MAX} bytes`);
    expect(body).toContain("One JSON object");
  });

  test("dispatch_issue_update requires a field besides issue", () => {
    const schema = schemaFor("dispatch_issue_update");

    const bare = schema.safeParse({ issue: "DSP-1" });
    expect(bare.success).toBe(false);

    for (const args of [
      { issue: "DSP-1", title: "Renamed" },
      { issue: "DSP-1", labels: [] },
      { issue: "DSP-1", labels_add: ["accessibility"] },
      { issue: "DSP-1", priority: 0 },
      { issue: "DSP-1", priority: null },
      { issue: "DSP-1", assignee: "alice@example.com" },
      { issue: "DSP-1", assignee: null },
      { issue: "DSP-1", external_links: ["https://github.com/owner/repo/pull/7"] },
      { issue: "DSP-1", remove_external_link: "https://ci.example/run/1" },
      { issue: "DSP-1", route: "" },
      { issue: "DSP-1", parent: "DSP-2" },
      { issue: "DSP-1", parent: null },
      { issue: "DSP-1", parent: "" },
      { issue: "DSP-1", advances: ["ship-the-daemon"] },
      { issue: "DSP-1", advances: [] },
      { issue: "DSP-1", components: { mode: "inherit" } },
      { issue: "DSP-1", components: { mode: "explicit", ids: ["web", "dispatch-server"] } },
      { issue: "DSP-1", components: { mode: "none", reason: "hiring" } },
      { issue: "DSP-1", repo: "acme/widgets" },
      { issue: "DSP-1", repo: "" },
      { issue: "DSP-1", due_date: "2026-12-03" },
      { issue: "DSP-1", due_date: null },
      { issue: "DSP-1", before: "DSP-2" },
      { issue: "DSP-1", after: "DSP-2" },
      { issue: "DSP-1", before: "DSP-2", after: "DSP-3" },
      { issue: "DSP-1", before: "" },
    ]) {
      expect(schema.safeParse(args).success, JSON.stringify(args)).toBe(true);
    }
    for (const components of [
      { mode: "explicit", ids: [] },
      { mode: "attach" },
      { mode: "none", reason: "" },
      "web",
    ]) {
      expect(
        schema.safeParse({ issue: "DSP-1", components }).success,
        JSON.stringify(components)
      ).toBe(false);
    }
    expect(schema.safeParse({ issue: "DSP-1", repo: 42 }).success).toBe(false);
    expect(schema.safeParse({ issue: "DSP-1", before: 42 }).success).toBe(false);
  });

  test("dispatch_issue_update takes one non-empty remove_external_link without additions or a close", () => {
    const schema = schemaFor("dispatch_issue_update");
    const removal = { issue: "DSP-1", remove_external_link: "https://ci.example/run/1" };
    for (const fields of [{}, { title: "Renamed" }, { status: "todo" }, { expected_sequence: 7 }]) {
      expect(schema.safeParse({ ...removal, ...fields }).success, JSON.stringify(fields)).toBe(
        true
      );
    }
    for (const remove_external_link of ["", null, 7, ["https://ci.example/run/1"]]) {
      expect(
        schema.safeParse({ ...removal, remove_external_link }).success,
        JSON.stringify(remove_external_link)
      ).toBe(false);
    }
    for (const fields of [
      { external_links: [] },
      { external_links: ["https://ci.example/run/2"] },
      { reason: "Closing." },
      { status: "done" },
      { status: "done", reason: "Closing." },
    ]) {
      expect(schema.safeParse({ ...removal, ...fields }).success, JSON.stringify(fields)).toBe(
        false
      );
    }
    for (const option of ISSUE_STATUS_OPTIONS) {
      expect(
        schema.safeParse({ ...removal, status: "in_progress", [option]: true }).success,
        option
      ).toBe(false);
      expect(schema.safeParse({ ...removal, [option]: false }).success, `${option} false`).toBe(
        true
      );
    }
  });

  test("owner-plus-rule refusals name only the broken part", () => {
    const refusal = (tool: keyof typeof validCalls, args: Record<string, unknown>) => {
      const result = schemaFor(tool).safeParse(args);
      expect(result.success, `${tool} ${JSON.stringify(args)}`).toBe(false);
      const errors = result.error?.issues ?? [];
      expect(errors).toHaveLength(1);
      return errors[0]?.message ?? "";
    };
    const comment = { body: "y" };
    const turn = refusal("dispatch_comment", { issue: "DSP-1", ...comment, turn: "agent" });
    const commentOwner = refusal("dispatch_comment", comment);
    expect(refusal("dispatch_comment", { ...comment, turn: "agent" })).toBe(
      `${commentOwner} ${turn}`
    );

    const edit = { artifact: "spec.md", ops: [{ op: "delete", find: "x" }] };
    const precondition = refusal("dispatch_doc_edit", {
      issue: "DSP-1",
      ...edit,
      precondition: {},
    });
    const editOwner = refusal("dispatch_doc_edit", edit);
    expect(precondition).not.toBe(editOwner);
    expect(refusal("dispatch_doc_edit", { ...edit, precondition: {} })).toBe(
      `${editOwner} ${precondition}`
    );

    const artifact = { name: "n", content: "c" };
    const owner = refusal("dispatch_artifact", artifact);
    for (const args of [
      { ...artifact, path: "p" },
      { ...artifact, name: "rows.jsonl" },
    ]) {
      const other = refusal("dispatch_artifact", { issue: "DSP-1", ...args });
      expect(other).not.toBe(owner);
      expect(refusal("dispatch_artifact", args)).toBe(`${owner} ${other}`);
    }

    expect(refusal("dispatch_read", { issue: "DSP-1", message: "m" })).toBe(
      "Use message without issue, project, artifact, ref or comment to read a conversation."
    );
    expect(refusal("dispatch_read", { issue: "DSP-1", comment: "c" })).toBe(READ_COMMENT_RULE);
    expect(refusal("dispatch_read", {})).toBe(
      "Use issue, project or ref. A project alone lists its documents. To select one, add artifact."
    );
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_comment refuses a repeated mention target in Dispatch's words", () => {
    const repeat = "mentions must not repeat a target";
    const form = "mention target must be role:<name>, session:<id>, or person:<login>";
    const schema = schemaFor("dispatch_comment");
    for (const [mentions, refusal] of [
      [["role:architect", "role:architect"], repeat],
      [["session:s1", "role:architect", "session:s1"], repeat],
      [["person:bob@example.com", "role:architect", "person:bob@example.com"], repeat],
      [["role:architect", "role:architect", "user:alice"], repeat],
      [["role:architect", "user:alice", "role:architect"], form],
    ] as const) {
      const result = schema.safeParse({ issue: "DSP-1", body: "Over to you.", mentions });
      expect(result.success, JSON.stringify(mentions)).toBe(false);
      expect(
        result.error?.issues.map((issue) => issue.message),
        JSON.stringify(mentions)
      ).toEqual([refusal]);
    }
    expect(
      schema.safeParse({
        issue: "DSP-1",
        body: "Over to you.",
        mentions: ["role:architect", "session:architect"],
      }).success
    ).toBe(true);
    const comment: DispatchToolSpec = specFor("dispatch_comment");
    expect(comment.validation?.message).toContain(`and ${repeat}.`);
  });

  test("dispatch_comment accepts person targets with canonical logins", () => {
    const schema = schemaFor("dispatch_comment");
    const mentions = [
      "role:architect",
      "person:bob@example.com",
      "session:ses_01-AB",
      "person:bo.b_2%+'-@eng.example.com",
    ];
    expect(schema.safeParse({ issue: "DSP-1", body: "Over to you.", mentions })).toMatchObject({
      success: true,
      data: { mentions },
    });
  });

  test.each([
    "person:Bob@example.com",
    "person:bob@Example.com",
    "person:bob@example",
    "person:@example.com",
    "person:bob@example..com",
    "person:bob@example.com\n",
    "person:bob@example.com/path",
  ])("dispatch_comment refuses a malformed login: %j", (target) => {
    const result = schemaFor("dispatch_comment").safeParse({
      issue: "DSP-1",
      body: "Over to you.",
      mentions: [target],
    });
    expect(result.error?.issues.map((issue) => issue.message)).toEqual([
      "mention target must be role:<name>, session:<id>, or person:<login>",
    ]);
  });

  test("dispatch_comment applies its delivery cap only to roles and sessions", () => {
    const schema = schemaFor("dispatch_comment");
    const comment = { issue: "DSP-1", body: "Over to you." };
    const people = Array.from({ length: 11 }, (_, index) => `person:member${index}@example.com`);
    const agents = Array.from({ length: 9 }, (_, index) => `session:s${index}`);
    const mentions = [...agents, ...people, "role:architect"];
    expect(schema.safeParse({ ...comment, mentions: people }).success).toBe(true);
    expect(schema.safeParse({ ...comment, mentions }).success).toBe(true);
    expect(
      schema
        .safeParse({ ...comment, mentions: [...mentions, "role:controller"] })
        .error?.issues.map((issue) => issue.message)
    ).toEqual(["mentions allow at most 10 targets"]);
  });

  test("dispatch_issue_update closes only with a reason, and takes a reason only to close", () => {
    const schema = schemaFor("dispatch_issue_update");

    for (const [args, refusal] of [
      [{ issue: "DSP-1", status: "done" }, ISSUE_UPDATE_DONE_RULE],
      [{ issue: "DSP-1", status: "done", reason: "" }, ISSUE_UPDATE_DONE_RULE],
      [{ issue: "DSP-1", status: "done", reason: "  \n" }, ISSUE_UPDATE_DONE_RULE],
      [{ issue: "DSP-1", status: "done", reason: "\u0085" }, ISSUE_UPDATE_DONE_RULE],
      [{ issue: "DSP-1", status: "done", title: "Renamed" }, ISSUE_UPDATE_DONE_RULE],
      [
        { issue: "DSP-1", status: "in_progress", reason: "Starting." },
        reasonOnlyWithDone("status in_progress"),
      ],
      [
        { issue: "DSP-1", title: "Renamed", reason: "Renaming." },
        reasonOnlyWithDone("an update without status done"),
      ],
      [{ issue: "DSP-1", reason: "Why." }, reasonOnlyWithDone("an update without status done")],
    ] as const) {
      const result = schema.safeParse(args);
      expect(result.success, JSON.stringify(args)).toBe(false);
      expect(
        result.error?.issues.map((issue) => issue.message),
        JSON.stringify(args)
      ).toEqual([refusal]);
    }
    expect(schema.safeParse({ issue: "DSP-1", status: "done", reason: "\uFEFF" }).success).toBe(
      true
    );
    expect(
      schema.safeParse({ issue: "DSP-1", status: "done", reason: "x".repeat(32001) }).success
    ).toBe(true);
  });

  test("dispatch_issue_update ends work only with a reason that shows a character, and only alone", () => {
    const schema = schemaFor("dispatch_issue_update");
    const ended = {
      issue: "DSP-1",
      status: "done",
      ended: true,
      reason: "The work was superseded.",
      expected_sequence: 4,
    };
    expect(schema.safeParse(ended).success).toBe(true);
    for (const reason of [
      "\u200b",
      "\u00ad\u2060",
      "\u0007\u001b",
      "\u200b \u00ad",
      "\u3164",
      "\u2800",
    ]) {
      const refused = schema.safeParse({ ...ended, reason });
      expect(refused.success, JSON.stringify(reason)).toBe(false);
      expect(
        refused.error?.issues.map((issue) => issue.message),
        JSON.stringify(reason)
      ).toEqual([expect.stringContaining("an ended close's reason needs a visible character")]);
    }
    expect(schema.safeParse({ ...ended, include_children: false }).success).toBe(true);
    for (const reason of ["\u200b", "\u3164", "\u2800", "\u0007", " "]) {
      expect(
        VerifiedCloseRequestSchema.safeParse({
          request_id: REQUEST_UUID,
          expected_revision: 4,
          reason,
        }).success,
        JSON.stringify(reason)
      ).toBe(false);
    }
    expect(
      VerifiedCloseRequestSchema.safeParse({
        request_id: REQUEST_UUID,
        expected_revision: 4,
        reason: "The work was superseded.",
      }).success
    ).toBe(true);
    const withOption = schema.safeParse({ ...ended, include_children: true });
    expect(withOption.success).toBe(false);
    expect(withOption.error?.issues.map((issue) => issue.message)).toEqual([
      expect.stringContaining("ended goes with status done, reason and expected_sequence alone"),
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_issue_update takes labels_add, which adds labels, and never with labels", () => {
    const schema = schemaFor("dispatch_issue_update");
    const both = schema.safeParse({ issue: "DSP-1", labels: ["board"], labels_add: ["api"] });
    expect(both.success).toBe(false);
    expect(both.error?.issues.map((issue) => issue.message)).toEqual([
      "labels_add goes without labels. Use labels_add to keep existing labels or labels to replace the full set.",
    ]);
    expect(schema.safeParse({ issue: "DSP-1", labels_add: ["api"], priority: 2 }).success).toBe(
      true
    );
    expect(schema.safeParse({ issue: "DSP-1", labels_add: ["x".repeat(41)] }).success).toBe(false);
    const update: DispatchToolSpec = specFor("dispatch_issue_update");
    expect(update.validation?.message).toContain("labels_add goes without labels.");
    expect(argumentDescription("dispatch_issue_update", "labels")).toContain(
      "Use labels or labels_add, not both."
    );
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_issue_update refuses an option beside each field the status change does not take", () => {
    const update = specFor("dispatch_issue_update").arguments(schemaApi) as Record<string, unknown>;
    const taken: readonly string[] = [
      "issue",
      "status",
      "reason",
      ...ISSUE_STATUS_OPTIONS,
      "expected_sequence",
    ];
    expect(new Set<string>(ISSUE_UPDATE_PATCH_FIELDS)).toEqual(
      new Set(Object.keys(update).filter((field) => !taken.includes(field)))
    );
    const beside = schemaFor("dispatch_issue_update").safeParse({
      issue: "DSP-1",
      status: "in_progress",
      unlink_children: true,
      labels_add: ["api"],
    });
    expect(beside.success).toBe(false);
    expect(beside.error?.issues.map((issue) => issue.message)).toEqual([
      expect.stringContaining("This call also names labels_add."),
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_issue_update takes include_children with status done, and keeps the options' other refusals", () => {
    const schema = schemaFor("dispatch_issue_update");

    expect(
      schema.safeParse({
        issue: "DSP-1",
        status: "done",
        reason: "Shipped with its tree.",
        include_children: true,
      }).success
    ).toBe(true);
    for (const [args, refusal] of [
      [
        { issue: "DSP-1", status: "backlog", include_children: true, unlink_children: true },
        "include_children does not go with unlink_children. The open children move with the issue or leave it, so name one of the two.",
      ],
      [
        { issue: "DSP-1", include_children: true },
        "status is required with include_children. Add status, or drop include_children.",
      ],
      [
        { issue: "DSP-1", status: "backlog", include_children: true, title: "Renamed" },
        "With include_children, give status alone, with reason when the status is done or expected_sequence when it is not. This call also names title. Send those fields in a call of their own.",
      ],
    ] as const) {
      const result = schema.safeParse(args);
      expect(result.success, JSON.stringify(args)).toBe(false);
      expect(
        result.error?.issues.map((issue) => issue.message),
        JSON.stringify(args)
      ).toEqual([refusal]);
    }
    const update: DispatchToolSpec = specFor("dispatch_issue_update");
    expect(update.validation?.message).toEndWith("Omit all other update fields.");
  });

  test("dispatch_issue_update states the closed-issue rule and takes no include_parent", () => {
    expect([...ISSUE_STATUS_OPTIONS]).toEqual(["include_children", "unlink_children"]);
    const update: DispatchToolSpec = specFor("dispatch_issue_update");
    const fields = Object.keys(update.arguments(schemaApi));
    expect(fields).not.toContain("include_parent");
    expect(
      schemaFor("dispatch_issue_update").safeParse({
        issue: "DSP-1",
        status: "in_progress",
        include_parent: true,
      }).success
    ).toBe(false);
    const texts = [
      update.description,
      update.validation?.message ?? "",
      ...fields.map((field) => argumentDescription("dispatch_issue_update", field)),
    ];
    for (const text of texts) {
      expect(text).not.toContain("include_parent");
      expect(text).not.toContain("is in work");
    }
    expect(update.description).toContain("a closed issue cannot have open descendants");
    expect(update.validation?.message).toContain(
      "Use include_children or unlink_children with status"
    );
  });

  test("the MCP input schema carries priority's description on the property, not a branch", () => {
    const json = z.toJSONSchema(schemaFor("dispatch_issue_update"), { io: "input" }) as {
      properties: Record<string, { description?: string }>;
    };

    const description = json.properties.priority?.description;
    expect(typeof description).toBe("string");
    expect(namesMissing(description ?? "", ["P0", "P3", "null"])).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("every nullable field describes last, the one order the OMP facade keeps", () => {
    const { api, fields } = recordingSchemaApi();
    for (const spec of dispatchToolSpecs) dispatchToolSchema(spec, api);

    const nullable = fields.filter(([, node]) => node.calls.includes("nullable"));
    expect(nullable.map(([name]) => name)).toContain("priority");
    for (const [name, node] of nullable) {
      expect(node.calls.at(-1), name).toBe("describe");
    }
  });

  test("requires an ask edit to include a patch field", () => {
    const schema = schemaFor("dispatch_edit_ask");

    expect(schema.safeParse({ ask: "ask-1" }).success).toBe(false);
    expect(
      schema.safeParse({
        ask: "ask-1",
        question:
          "The revised plan changes the release, but it has not been reviewed. How should we proceed?",
      }).success
    ).toBe(true);
  });

  test("accepts a comment turn only alongside reply_to_ask", () => {
    const schema = schemaFor("dispatch_comment");
    const reply = { issue: "DSP-1", body: "Dispatched two auditors, back with results." };

    expect(schema.safeParse({ ...reply, reply_to_ask: "ask-1", turn: "agent" })).toMatchObject({
      data: { turn: "agent" },
      success: true,
    });
    expect(schema.safeParse({ ...reply, reply_to_ask: "ask-1", turn: "human" }).success).toBe(true);
    expect(schema.safeParse({ ...reply, turn: "agent" }).success).toBe(false);
    expect(schema.safeParse({ ...reply, reply_to: "comment-1", turn: "agent" }).success).toBe(
      false
    );
    expect(schema.safeParse({ ...reply, reply_to_ask: "ask-1", turn: "nobody" }).success).toBe(
      false
    );
  });

  test("dispatch_ask and dispatch_comment keep under, and refuse it beside another place", () => {
    const under = "dispatch://DSP-1/ask/6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";
    const ask = schemaFor("dispatch_ask");
    const question = { question: "Ship it?" };
    expect(ask.safeParse({ ...question, issue: "DSP-1", under })).toMatchObject({
      success: true,
      data: { under },
    });
    for (const beside of [
      { project: "CORE", artifact: "runbook" },
      { issue: "DSP-1", artifact: "spec" },
      { issue: "DSP-1", anchor: { artifact: "spec", quote: "the dashboard" } },
    ]) {
      const refused = ask.safeParse({ ...question, ...beside, under });
      expect(refused.error?.message, JSON.stringify(beside)).toContain(
        "under places the ask in its issue's conversation tree"
      );
    }

    const comment = schemaFor("dispatch_comment");
    const body = { body: "Placed under the ask." };
    expect(comment.safeParse({ ...body, issue: "DSP-1", under })).toMatchObject({
      success: true,
      data: { under },
    });
    expect(comment.safeParse({ ...body, ref: "dispatch://DSP-1", under }).success).toBe(true);
    for (const beside of [
      { project: "CORE", artifact: "runbook" },
      { issue: "DSP-1", artifact: "spec" },
      { issue: "DSP-1", artifact: "spec", quote: "the dashboard" },
      { issue: "DSP-1", reply_to: "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c" },
      { issue: "DSP-1", reply_to_ask: "ask-1" },
    ]) {
      const refused = comment.safeParse({ ...body, ...beside, under });
      expect(refused.error?.message, JSON.stringify(beside)).toContain(
        "under places the comment in its issue's conversation tree"
      );
    }
  });

  test("dispatch_comment takes turn with an under that names an ask, and no mentions or delivery under a message", () => {
    const comment = schemaFor("dispatch_comment");
    const id = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";
    const body = { body: "Placed.", issue: "DSP-1" };
    expect(
      comment.safeParse({ ...body, under: `dispatch://DSP-1/ask/${id}`, turn: "agent" }).success
    ).toBe(true);
    expect(
      comment.safeParse({ ...body, responds_to: `dispatch://DSP-1/comment/${id}`, turn: "agent" })
        .error?.message
    ).toContain("With responds_to, add under with the address of the ask");
    for (const under of ["dispatch://DSP-1", `dispatch://DSP-1/comment/${id}`]) {
      expect(comment.safeParse({ ...body, under, turn: "agent" }).error?.message, under).toContain(
        "turn requires reply_to_ask or an under that names an ask"
      );
    }
    for (const sent of [{ mentions: ["session:abc"] }, { delivery: "btw" }]) {
      expect(
        comment.safeParse({ ...body, under: `dispatch://DSP-1/message/${id}`, ...sent }).error
          ?.message,
        JSON.stringify(sent)
      ).toContain("a reply to a message takes no mentions");
      expect(
        comment.safeParse({ ...body, under: `dispatch://DSP-1/comment/${id}`, ...sent }).success,
        JSON.stringify(sent)
      ).toBe(true);
    }
  });

  test("rejects a document edit op carrying an unknown key rather than stripping it", () => {
    const schema = schemaFor("dispatch_doc_edit");
    const target = { issue: "DSP-1", artifact: "spec" };

    expect(
      schema.safeParse({
        ...target,
        ops: [{ op: "replace", find: "old wording", replace: "new wording" }],
      }).success
    ).toBe(false);
    expect(
      schema.safeParse({
        ...target,
        ops: [{ op: "replace", find: "old wording", with: "new wording" }],
      })
    ).toMatchObject({ success: true, data: { ops: [{ with: "new wording" }] } });
  });

  test("accepts exactly one document edit precondition scope", () => {
    const schema = schemaFor("dispatch_doc_edit");
    const input = {
      issue: "DSP-1",
      artifact: "spec",
      ops: [{ op: "replace", find: "draft", with: "final" }],
    };
    expect(
      schema.safeParse({
        ...input,
        precondition: { document: "sha256:document-token" },
      })
    ).toMatchObject({
      success: true,
      data: { precondition: { document: "sha256:document-token" } },
    });
    expect(
      schema.safeParse({
        ...input,
        precondition: { blocks: [{ id: "block-1", token: "sha256:block-token" }] },
      })
    ).toMatchObject({
      success: true,
      data: { precondition: { blocks: [{ id: "block-1", token: "sha256:block-token" }] } },
    });
    expect(schema.safeParse({ ...input, precondition: {} }).success).toBe(false);
    expect(
      schema.safeParse({
        ...input,
        precondition: {
          document: "sha256:document-token",
          blocks: [{ id: "block-1", token: "sha256:block-token" }],
        },
      }).success
    ).toBe(false);
  });

  test("takes at most one artifact upload source", () => {
    const schema = schemaFor("dispatch_artifact");
    const shared = { issue: "DSP-1", name: "spec.md" };

    expect(schema.safeParse({ ...shared, path: "spec.md" }).success).toBe(true);
    expect(schema.safeParse({ ...shared, content: "# Spec\n" }).success).toBe(true);
    expect(schema.safeParse(shared).success).toBe(true);
    expect(schema.safeParse({ issue: "DSP-1", name: "Launch notes" }).success).toBe(true);
    expect(schema.safeParse({ ...shared, path: "spec.md", content: "# Spec\n" }).success).toBe(
      false
    );
    expect(schema.safeParse({ issue: "DSP-1", name: "rows.jsonl" }).success).toBe(false);
    expect(
      schema.safeParse({ issue: "DSP-1", name: "rows.jsonl", path: "rows.jsonl" }).success
    ).toBe(true);
  });

  test("says which artifact names --path keeps the bytes of", () => {
    for (const name of [
      "rows.jsonl",
      "notes.TXT",
      "plan v1.2",
      "Design notes",
      "notes v2. draft",
    ]) {
      expect(pathKeepsBytesOf(name)).toBe(true);
    }
    for (const name of ["spec.md", "Plan.MD", "notes.markdown", "plan v1.2.md", " notes.md "]) {
      expect(pathKeepsBytesOf(name)).toBe(false);
    }
  });

  test("reads an upload's type from its name, past trailing extensions of the digits 0 to 9 alone", () => {
    const rows: Array<[string, "markdown" | "name" | "path"]> = [
      ["Plan v1.2", "path"],
      ["Notes 2026.11", "path"],
      ["rows.jsonl.1", "name"],
      ["cases.txt", "name"],
      ["v1.2.md", "markdown"],
      ["x.MARKDOWN", "markdown"],
      ["Design notes", "path"],
    ];
    expect(rows.map(([name]) => [name, uploadTypeFrom(name)])).toEqual(rows);
  });

  test("reads the extension that decides an upload's type, once, from the name's end", () => {
    const rows: Array<[string, string | undefined]> = [
      ["notes.md/", undefined],
      ["Notes.MD/", undefined],
      ["a/b.markdown/", undefined],
      ["notes.md//", undefined],
      ["notes.txt.1", "txt"],
      ["data.json.1", "json"],
      ["x.md.1", "md"],
      ["Plan v1.2", undefined],
      ["x.MARKDOWN", "MARKDOWN"],
      ["x.tar.gz", "gz"],
      ["rows.jsonl_", "jsonl_"],
      ["отчёт.данные", "данные"],
      ["Dr. Smith's notes", undefined],
      ["notes v2. draft", undefined],
      ["x.", undefined],
      ["x.t\u0000xt", undefined],
      [`x.${"a".repeat(32)}`, "a".repeat(32)],
      [`x.${"a".repeat(33)}`, undefined],
      ["cases.txt\u0085", "txt"],
      ["notes.md\uFEFF", undefined],
    ];
    expect(rows.map(([name]) => [name, uploadExtensionOf(name)])).toEqual(rows);
  });

  test("accepts exactly one issue or project owner", () => {
    const cases = [
      [
        "dispatch_ask",
        {
          project: "CORE",
          artifact: "runbook-md",
          question: "The runbook is ready for readers. How should we publish it?",
        },
      ],
      ["dispatch_comment", { project: "CORE", artifact: "runbook-md", body: "Looks good." }],
      [
        "dispatch_suggest",
        {
          project: "CORE",
          artifact: "runbook-md",
          quote: "draft",
          replace_with: "final",
        },
      ],
      [
        "dispatch_doc_edit",
        {
          project: "CORE",
          artifact: "runbook-md",
          ops: [{ op: "replace", find: "draft", with: "final" }],
        },
      ],
      ["dispatch_doc_read", { project: "CORE", artifact: "runbook-md" }],
      ["dispatch_artifact", { project: "CORE", name: "runbook.md", content: "# Runbook" }],
      ["dispatch_read", { project: "CORE", artifact: "runbook-md" }],
    ] as const;

    for (const [name, args] of cases) {
      const schema = schemaFor(name);
      expect(schema.safeParse(args).success, `${name} project owner`).toBe(true);
      expect(schema.safeParse({ ...args, issue: "CORE-1" }).success, `${name} both owners`).toBe(
        false
      );
    }
  });

  test("requires artifact with project on document tools but not dispatch_artifact or dispatch_read", () => {
    const cases = [
      [
        "dispatch_ask",
        { project: "CORE", question: "The runbook is ready. How should we publish it?" },
      ],
      ["dispatch_comment", { project: "CORE", body: "Looks good." }],
      ["dispatch_suggest", { project: "CORE", quote: "draft", replace_with: "final" }],
      [
        "dispatch_doc_edit",
        { project: "CORE", ops: [{ op: "replace", find: "draft", with: "final" }] },
      ],
      ["dispatch_doc_read", { project: "CORE" }],
    ] as const;

    for (const [name, args] of cases) {
      expect(schemaFor(name).safeParse(args).success, name).toBe(false);
    }
    expect(
      schemaFor("dispatch_artifact").safeParse({
        project: "CORE",
        name: "runbook.md",
        content: "# Runbook",
      }).success
    ).toBe(true);
    expect(schemaFor("dispatch_read").safeParse({ project: "CORE" }).success).toBe(true);
  });

  test("accepts a project-document ref in place of issue/project on every ref-aware tool", () => {
    expect(
      schemaFor("dispatch_doc_read").safeParse({
        ref: "dispatch://CORE/artifact/runbook-md",
      }).success
    ).toBe(true);
    expect(
      schemaFor("dispatch_read").safeParse({
        ref: "dispatch://CORE/artifact/runbook-md",
      }).success
    ).toBe(true);
    expect(
      schemaFor("dispatch_ask").safeParse({
        ref: "dispatch://CORE/artifact/runbook-md",
        question: "The runbook is ready for readers. How should we publish it?",
      }).success
    ).toBe(true);
    expect(
      schemaFor("dispatch_comment").safeParse({
        ref: "dispatch://CORE/artifact/runbook-md",
        body: "Looks good.",
      }).success
    ).toBe(true);
    expect(
      schemaFor("dispatch_suggest").safeParse({
        ref: "dispatch://CORE/artifact/runbook-md",
        quote: "draft",
        replace_with: "final",
      }).success
    ).toBe(true);
    expect(
      schemaFor("dispatch_doc_edit").safeParse({
        ref: "dispatch://CORE/artifact/runbook-md",
        ops: [{ op: "replace", find: "draft", with: "final" }],
      }).success
    ).toBe(true);
  });

  test("rejects dispatch_suggest without a document, and dispatch_doc_edit only on a project", () => {
    expect(
      schemaFor("dispatch_suggest").safeParse({
        issue: "CORE-1",
        quote: "draft",
        replace_with: "final",
      }).success
    ).toBe(false);
    expect(
      schemaFor("dispatch_doc_edit").safeParse({
        issue: "CORE-1",
        ops: [{ op: "replace", find: "draft", with: "final" }],
      }).success
    ).toBe(true);
    expect(
      schemaFor("dispatch_doc_edit").safeParse({
        project: "CORE",
        ops: [{ op: "replace", find: "draft", with: "final" }],
      }).success
    ).toBe(false);
  });

  test("dispatch_artifact_rename names one owner, the document and its new name", () => {
    const schema = schemaFor("dispatch_artifact_rename");

    for (const args of [
      { issue: "DSP-1", artifact: "plan.md", name: "Rollout plan.md" },
      { project: "CORE", artifact: "runbook-md", name: "Release runbook.md" },
    ]) {
      expect(schema.safeParse(args).success, JSON.stringify(args)).toBe(true);
    }
    for (const args of [
      { issue: "DSP-1", name: "Rollout plan.md" },
      { issue: "DSP-1", artifact: "plan.md" },
      { issue: "DSP-1", artifact: "plan.md", name: "" },
      { artifact: "plan.md", name: "Rollout plan.md" },
      { issue: "DSP-1", project: "CORE", artifact: "plan.md", name: "Rollout plan.md" },
      { issue: "DSP-1", artifact: "plan.md", name: "Rollout plan.md", ref: "dispatch://DSP-1" },
    ]) {
      expect(schema.safeParse(args).success, JSON.stringify(args)).toBe(false);
    }
  });

  test("dispatch_spec_form reads one owner's documents, or walks a root named alone", () => {
    const schema = schemaFor("dispatch_spec_form");
    const refusals = (args: Record<string, unknown>) =>
      schema.safeParse(args).error?.issues.map((issue) => issue.message);
    const rootRule =
      "root walks every issue under that root: name no issue, project, artifact, version, ref or terms with it.";

    for (const args of [
      { issue: "DSP-1" },
      { issue: "DSP-1", artifact: "spec.md", version: 2 },
      { project: "CORE", artifact: "runbook.md" },
      { ref: "dispatch://DSP-1/spec@v2" },
      { root: "DSP-1" },
      { issue: "DSP-1", terms: true },
      { issue: "DSP-1", artifact: "spec.md", version: 2, terms: true },
    ]) {
      expect(schema.safeParse(args).success, JSON.stringify(args)).toBe(true);
    }
    expect(refusals({ project: "CORE" })).toEqual([
      "Use issue or a supported ref. For a document not attached to an issue, use project and artifact.",
    ]);
    for (const extra of [
      { issue: "DSP-2" },
      { project: "CORE" },
      { artifact: "spec.md" },
      { version: 2 },
      { ref: "dispatch://DSP-2/spec" },
      { terms: true },
    ]) {
      expect(refusals({ root: "DSP-1", ...extra }), JSON.stringify(extra)).toEqual([rootRule]);
    }
    expect(schema.safeParse({ issue: "DSP-1", version: 0 }).success).toBe(false);
    expect(schema.safeParse({ issue: "DSP-1", terms: "yes" }).success).toBe(false);
  });

  test("dispatch_ask takes a refusal's id only with force, and names each broken rule", () => {
    const schema = schemaFor("dispatch_ask");
    const question = "The branch is rebased. May I push it?";
    const refusals = (args: Record<string, unknown>) =>
      schema.safeParse({ question, ...args }).error?.issues.map((issue) => issue.message);
    const rule =
      "Give refusal (--refusal) only with force (--force): it names the refusal that you read before you ask again.";

    expect(refusals({ issue: "DSP-1", force: true })).toBeUndefined();
    expect(refusals({ issue: "DSP-1", force: true, refusal: "3f2c9a1e" })).toBeUndefined();
    expect(refusals({ issue: "DSP-1", refusal: "3f2c9a1e" })).toEqual([rule]);
    expect(refusals({ issue: "DSP-1", force: false, refusal: "3f2c9a1e" })).toEqual([rule]);
    expect(refusals({ project: "CORE", refusal: "3f2c9a1e" })).toEqual([
      `Use issue or a supported ref. For a document not attached to an issue, use project and artifact. ${rule}`,
    ]);
  });

  test("dispatch_answer refuses an answer with no option and no words, and names the rule", () => {
    const schema = schemaFor("dispatch_answer");
    const ask = "01234567-0000-4000-8000-000000000001";
    const edited_at = "null";

    for (const args of [
      { ask, edited_at },
      { ask, options: [], edited_at },
      { ask, text: "", edited_at },
      { ask, text: "   ", edited_at },
      { ask, options: [], text: "\u0085", edited_at },
    ]) {
      const result = schema.safeParse(args);
      expect(result.success, JSON.stringify(args)).toBe(false);
      expect(result.error?.issues.map((issue) => issue.message)).toEqual([
        "An answer gives at least one option or a text: options, the labels of the options it chooses, or text, its own words.",
      ]);
    }
  });

  test("dispatch_review requests changes only with a reason, and names the rule without one", () => {
    const schema = schemaFor("dispatch_review");
    const changes = { issue: "DSP-1", version: 2, verdict: "changes_requested" };

    for (const reason of ["Name the rollback path.", "\uFEFF"]) {
      expect(schema.safeParse({ ...changes, reason }).success, JSON.stringify(reason)).toBe(true);
    }
    for (const args of [
      changes,
      { ...changes, reason: "" },
      { ...changes, reason: "   " },
      { ...changes, reason: "\u0085" },
    ]) {
      const result = schema.safeParse(args);
      expect(result.success, JSON.stringify(args)).toBe(false);
      expect(result.error?.issues.map((issue) => issue.message)).toEqual([
        "verdict changes_requested requires reason, a non-empty note saying what must change before the document can be approved.",
      ]);
    }
  });

  test("dispatch_review takes one owner, a project only with its document, and names each rule a call breaks", () => {
    const schema = schemaFor("dispatch_review");
    const approval = { version: 2, verdict: "approved" };
    const ownerRule =
      "Use issue or a supported ref. For a document not attached to an issue, use project and artifact.";
    const reasonRule =
      "verdict changes_requested requires reason, a non-empty note saying what must change before the document can be approved.";

    expect(schema.safeParse({ ...approval, issue: "DSP-1" }).success).toBe(true);
    expect(schema.safeParse({ ...approval, project: "DSP", artifact: "spec-md" }).success).toBe(
      true
    );
    for (const args of [
      approval,
      { ...approval, project: "DSP" },
      { ...approval, issue: "DSP-1", project: "DSP", artifact: "spec-md" },
    ]) {
      const result = schema.safeParse(args);
      expect(result.success, JSON.stringify(args)).toBe(false);
      expect(result.error?.issues.map((issue) => issue.message)).toEqual([ownerRule]);
    }
    const both = schema.safeParse({ project: "DSP", version: 2, verdict: "changes_requested" });
    expect(both.error?.issues.map((issue) => issue.message)).toEqual([
      `${ownerRule} ${reasonRule}`,
    ]);
  });

  test.each(["dispatch_follow", "dispatch_unfollow"] as const)(
    "%s takes one ask or one comment, nothing else",
    (name) => {
      const schema = schemaFor(name);
      expect(schema.safeParse({ ask: "ask-1" }).success).toBe(true);
      expect(schema.safeParse({ comment: "comment-1" }).success).toBe(true);
      expect(schema.safeParse({ ask: "ask-1", action: "follow" }).success).toBe(false);
      expect(schema.safeParse({ ask: "ask-1", issue: "DSP-1" }).success).toBe(false);
      for (const call of [{ ask: "ask-1", comment: "comment-1" }, {}]) {
        const parsed = schema.safeParse(call);
        expect(parsed.success, JSON.stringify(call)).toBe(false);
        expect(parsed.error?.issues.map((issue) => issue.message)).toEqual([
          "Name exactly one of ask and comment: ask for an ask, comment for a comment thread.",
        ]);
      }
    }
  );

  test("dispatch_followers takes one comment or one issue, nothing else", () => {
    const schema = schemaFor("dispatch_followers");
    expect(schema.safeParse({ comment: "comment-1" }).success).toBe(true);
    expect(schema.safeParse({ issue: "DSP-1" }).success).toBe(true);
    expect(schema.safeParse({ issue: "acme/infra#12" }).success).toBe(true);
    expect(schema.safeParse({ comment: "comment-1", ask: "ask-1" }).success).toBe(false);
    for (const call of [{ comment: "comment-1", issue: "DSP-1" }, {}]) {
      const parsed = schema.safeParse(call);
      expect(parsed.success, JSON.stringify(call)).toBe(false);
      expect(parsed.error?.issues.map((issue) => issue.message)).toEqual([
        "Name exactly one of comment and issue: comment for the sessions that follow a comment thread, issue for the sessions subscribed to an issue.",
      ]);
    }
  });
});

describe("issue component arguments", () => {
  // If this test fails because it is brittle, delete it.
  test.each(["dispatch_issue", "dispatch_issue_update"] as const)(
    "%s refuses the components parseIssueComponents refuses, in the rule its field states",
    (name) => {
      const schema = schemaFor(name);
      const refusals = new Set<string>();
      for (const components of [
        { mode: "explicit" },
        { mode: "none" },
        { mode: "none", reason: " \n" },
        { mode: "none", reason: "\u0085" },
      ]) {
        const result = schema.safeParse({ ...validCalls[name], components });
        expect(result.success, JSON.stringify(components)).toBe(false);
        const messages = result.error?.issues.map((issue) => issue.message) ?? [];
        expect(messages, JSON.stringify(components)).toHaveLength(1);
        for (const message of messages) refusals.add(message);
      }
      expect(refusals.size).toBe(1);
      const [rule = ""] = refusals;
      expect(rule.trim()).not.toBe("");
      const empty = { mode: "explicit", ids: [] };
      expect(schema.safeParse({ ...validCalls[name], components: empty }).success).toBe(false);
      for (const components of [
        { mode: "inherit" },
        { mode: "explicit", ids: ["web"] },
        { mode: "none", reason: "hiring" },
        { mode: "none", reason: "\uFEFF" },
      ]) {
        const result = schema.safeParse({ ...validCalls[name], components });
        expect(result.success, JSON.stringify(components)).toBe(true);
      }
      const description = argumentDescription(name, "components");
      expect(description).toContain("Children inherit unless they set their own attachment.");
    }
  );
});
