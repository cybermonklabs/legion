import { expect, test } from "bun:test";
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
