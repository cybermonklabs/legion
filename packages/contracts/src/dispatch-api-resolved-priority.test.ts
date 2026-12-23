import { describe, expect, test } from "bun:test";

import {
  IssueEventPayloadSchema,
  IssueSchema,
  WrittenIssueEventPayloadSchema,
} from "./dispatch-api";

/**
 * The priority an issue takes from the issues above it, as `@legion/contracts` carries it
 * (dispatch://INFRA-5793, J1 and J2).
 *
 * An issue with no priority of its own takes the priority of the nearest issue above it that has
 * one. Every issue read, and the issue of every `issue.*` event, carries that priority as
 * `resolved_priority` (0 to 3, or null) and the key of the issue it comes from as `priority_from`
 * (null where the priority is the issue's own, or where there is none), beside `priority`, which
 * stays the issue's own. The server writes both on every body, null where there is none, so the
 * OpenAPI document marks them required and nullable. The schemas here take them as optional: a
 * Dispatch older than the walk sends neither, and its answers and events still parse.
 *
 * `IssueSchema` and `WrittenIssueEventPayloadSchema` are `z.strictObject`: each refuses a key it
 * does not declare. `IssueEventPayloadSchema` is `z.object`: it drops a key it does not declare,
 * so a parse that did not declare the new fields would succeed and hand its caller nothing of
 * them. Each row therefore reads what the parse answers, not only whether it succeeded.
 */

const ISSUE = {
  key: "ACME-2",
  project: "ACME",
  number: 2,
  title: "Wire the importer",
  status: "todo",
  priority: null,
  rank: "0|hzzzzz:",
  labels: [],
  parent: "ACME-1",
  blocked_by: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  external_links: [],
  route: null,
  repo: null,
  resolved_repo: null,
  created_by: null,
  created_at: "2026-11-27T00:00:00Z",
  updated_at: "2026-11-27T00:00:00Z",
  closed_at: null,
  primary_artifact_id: "artifact-2",
  last_seq: 3,
} as const;

/** The four bodies a reader meets, each as the fields it sets on ACME-2: the three readings a
 *  current Dispatch writes (a priority taken from ACME-1, a priority of the issue's own, and no
 *  priority anywhere on the chain), and an older Dispatch's, which sends neither field. */
const READINGS = [
  ["a priority it takes from ACME-1", { resolved_priority: 0, priority_from: "ACME-1" }],
  ["a priority of its own", { priority: 2, resolved_priority: 2, priority_from: null }],
  ["no priority on its chain", { resolved_priority: null, priority_from: null }],
  ["neither field, as a Dispatch older than the walk sends it", {}],
] as const;

function parsed(schema: { safeParse(input: unknown): unknown }, input: unknown) {
  const answer = schema.safeParse(input) as {
    readonly data?: unknown;
    readonly error?: { readonly issues: readonly unknown[] };
  };
  return { problems: answer.error?.issues ?? [], data: answer.data };
}

describe("the contract's issue schemas carry the priority an issue takes", () => {
  for (const [name, schema] of [
    ["IssueSchema", IssueSchema],
    ["WrittenIssueEventPayloadSchema", WrittenIssueEventPayloadSchema],
  ] as const) {
    test(`${name} reads each reading of an issue's priority and keeps both fields`, () => {
      for (const [reading, fields] of READINGS) {
        const body = { ...ISSUE, ...fields };

        const { problems, data } = parsed(schema, body);

        expect(problems, `${name} refuses an issue with ${reading}`).toEqual([]);
        expect(data, `${name} reads an issue with ${reading} as it came`).toEqual(body);
      }
    });
  }

  test("the bus's reading of an issue.* payload keeps both fields, and still reads one without them", () => {
    // A J3 event: ACME-2's resolved priority moved because a write reached ACME-1, so `changed`
    // names the resolved fields alone.
    const moved = {
      title: "Wire the importer",
      status: "todo",
      priority: null,
      resolved_priority: 0,
      priority_from: "ACME-1",
      changed: ["resolved_priority", "priority_from"],
    };
    const older = {
      title: "Wire the importer",
      status: "todo",
      priority: 1,
      changed: ["priority"],
    };

    expect(
      parsed(IssueEventPayloadSchema, moved).data,
      "IssueEventPayloadSchema keeps resolved_priority and priority_from rather than dropping them"
    ).toEqual(moved);
    expect(
      parsed(IssueEventPayloadSchema, older).data,
      "IssueEventPayloadSchema reads an older Dispatch's payload, which carries neither field"
    ).toEqual(older);
  });
});

test("issue schemas retain equal dependency spellings and read an earlier server's blocked_by alone", () => {
  const body = {
    ...ISSUE,
    blocked_by: ["ACME-3"],
    needs: ["ACME-3"],
    verification_artifact_id: "verification-1",
    plan_artifact_id: "plan-1",
  };
  for (const schema of [IssueSchema, WrittenIssueEventPayloadSchema]) {
    expect(parsed(schema, body)).toEqual({ problems: [], data: body });
    expect(parsed(schema, ISSUE)).toEqual({ problems: [], data: ISSUE });
  }
});
