import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { z } from "zod";
import actorSites from "../fixtures/dispatch-event-actors.json";
import * as api from "./dispatch-api";
import {
  ArtifactCreatedEventPayloadSchema,
  ArtifactVersionEventPayloadSchema,
  AskEventPayloadSchema,
  CommentEventPayloadSchema,
  DispatchEventSchema,
  IssueEventPayloadSchema,
  IssuePullRequestAttributionEventPayloadSchema,
  MessageEventPayloadSchema,
  ReferenceChangesPayloadSchema,
} from "./dispatch-api";

test("a bus payload keeps the optional withheld list", () => {
  const withheld = ["ancestors", "blocked_by", "parent", "priority_from", "resolved_priority"];
  expect(IssueEventPayloadSchema.parse({ title: "Child", withheld })).toEqual({
    title: "Child",
    withheld,
  });
  expect(IssueEventPayloadSchema.parse({ title: "Older event" })).toEqual({ title: "Older event" });
  expect(ReferenceChangesPayloadSchema.parse({ withheld: ["references_changed"] })).toEqual({
    withheld: ["references_changed"],
  });
  expect(
    CommentEventPayloadSchema.parse({ id: "comment-1", withheld: ["references_changed"] })
  ).toEqual({
    id: "comment-1",
    withheld: ["references_changed"],
  });
  expect(
    AskEventPayloadSchema.parse({ opened_event_id: 1, withheld: ["references_changed"] })
  ).toEqual({
    opened_event_id: 1,
    withheld: ["references_changed"],
  });
  for (const schema of [
    MessageEventPayloadSchema,
    ArtifactCreatedEventPayloadSchema,
    ArtifactVersionEventPayloadSchema,
  ]) {
    expect(schema.parse({ withheld: ["references_changed"] })).toEqual({
      withheld: ["references_changed"],
    });
  }
  const attribution = {
    repo: "acme/widgets",
    number: 1,
    url: "https://example.test/pull/1",
    from: null,
    to: "PUBA-2",
    source: "branch",
    withheld: ["from"],
  };
  expect(IssuePullRequestAttributionEventPayloadSchema.parse(attribution)).toEqual(attribution);
  const event = {
    issue_key: "PUBA-2",
    type: "issue.updated",
    actor: { kind: "system" },
    payload: { parent: null, withheld: ["parent"] },
  };
  expect(DispatchEventSchema.parse(event)).toEqual(event);
});

test("withheld accepts only a list of field names", () => {
  for (const withheld of [null, "parent", [1], {}]) {
    expect(IssueEventPayloadSchema.safeParse({ withheld }).success).toBe(false);
    expect(ReferenceChangesPayloadSchema.safeParse({ withheld }).success).toBe(false);
  }
});

test("shared role-holder, comment and review copies keep markers beside their reduced fields", () => {
  const bare = { kind: "session", id: "session-hidden" } satisfies api.WrittenActor;
  const holders = {
    key: "PUBA-1",
    holders: [],
    previous_holders: [],
    withheld: ["holders", "previous_holders"],
  };
  expect(api.IssueRoleHoldersChangedEventPayloadSchema.parse(holders)).toEqual(holders);
  const comment = {
    author: bare,
    reply_block: {
      node: "comment/c1#b1",
      block_id: "b1",
      text: "",
      removed: true,
      deleted_by: bare,
    },
    withheld: ["author", "reply_block", "references_changed"],
  };
  expect(CommentEventPayloadSchema.parse(comment)).toEqual(comment);
  const review = {
    artifact_id: "doc-1",
    name: "spec.md",
    version: 1,
    actor: bare,
    reason: null,
    ask_id: null,
    withheld: ["actor"],
  };
  expect(api.ArtifactReviewEventPayloadSchema.parse(review)).toEqual(review);
  expect(api.ActorSchema.parse(bare)).toEqual(bare);
  expect(api.ActorActSchema.parse({ session: bare.id })).toEqual({ session: bare.id });
  for (const withheld of [null, "holders", [1], {}]) {
    expect(
      api.IssueRoleHoldersChangedEventPayloadSchema.safeParse({ ...holders, withheld }).success
    ).toBe(false);
  }
});

/** The top-level payload field that holds a site: its path's first member, without `[]`. */
function rootField(path: string): string {
  const [root = ""] = path.split(".");
  return root.replace(/\[\]/g, "");
}

test("every bus payload with an actor site accepts optional top-level withheld names", () => {
  const source = readFileSync(new URL("./dispatch-api-events.ts", import.meta.url), "utf8");
  const union = source
    .slice(
      source.indexOf("export type DispatchEvent ="),
      source.indexOf('export type EventType = DispatchEvent["type"];')
    )
    .replace(/\s+/g, " ");
  const payloads = new Map(
    [...union.matchAll(/readonly type: "([a-z_.]+)"; readonly payload: ([A-Za-z0-9_]+)/g)].map(
      (match): [string, string] => [match[1] ?? "", match[2] ?? ""]
    )
  );
  const exported: Record<string, unknown> = api;
  const census: Record<string, string[]> = {};
  for (const [type, sites] of Object.entries(actorSites)) {
    const payload = payloads.get(type);
    expect(payload, `${type} has a named written payload`).toBeDefined();
    let name =
      `Written${payload}Schema` in exported ? `Written${payload}Schema` : `${payload}Schema`;
    // Reviews store no marker; only their reduced bus copies carry withheld.
    if (payload === "ArtifactReviewEventPayload") {
      name = "ArtifactReviewEventPayloadSchema";
    }
    const schema = exported[name];
    expect(schema, `${type}: ${name}`).toBeInstanceOf(z.ZodType);
    if (!(schema instanceof z.ZodType)) throw new Error(`${name} is not a schema`);
    const shape = z.toJSONSchema(schema);
    const fields = [...new Set(sites.map((site) => rootField(site.path)))].sort();
    expect(shape.properties?.withheld, `${name}: ${fields.join(", ")}`).toMatchObject({
      type: "array",
      items: { type: "string" },
    });
    expect(shape.required ?? [], `${name}: withheld is optional`).not.toContain("withheld");
    census[name] = fields;
  }
  console.log("Shared payload marker census:", JSON.stringify(census));
});
