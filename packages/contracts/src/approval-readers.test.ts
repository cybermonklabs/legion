import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import v1Document from "../generated/dispatch-api-v1/openapi.json";
import * as contract from "./dispatch-api";

type Json = Record<string, unknown>;

function captured(name: string): Record<string, Json> {
  return JSON.parse(
    readFileSync(new URL(`../fixtures/approval-readers/${name}`, import.meta.url), "utf8")
  ) as Record<string, Json>;
}

const REVIEW_EVENTS = [
  "own_approved",
  "carried_approved",
  "plan_review_approved",
  "changes_requested",
  "parent_approved",
];
const events = captured("events.json");

function payloadOf(scenario: string): Json {
  const event = events[scenario];
  if (event === undefined) throw new Error(`events.json holds no ${scenario}`);
  return event.payload as Json;
}

test("captured artifact reads and approvals parse", () => {
  const artifacts = captured("v1-artifact.json");
  for (const [scenario, artifact] of Object.entries(artifacts)) {
    expect<unknown>(contract.ArtifactSchema.parse(artifact), scenario).toEqual(artifact);
    expect<unknown>(
      contract.ArtifactRemovedEventPayloadSchema.parse({ artifact }),
      scenario
    ).toEqual({
      artifact,
    });
    const renamed = { artifact, previous_name: "x.md" };
    expect<unknown>(contract.ArtifactRenamedEventPayloadSchema.parse(renamed), scenario).toEqual(
      renamed
    );
  }
  for (const [file, reads] of [
    ["v1-artifact.json", artifacts],
    ["v2-artifact.json", captured("v2-artifact.json")],
  ] as const) {
    for (const [scenario, { approval }] of Object.entries(reads)) {
      expect<unknown>(
        contract.ArtifactApprovalSchema.parse(approval),
        `${file}: ${scenario}`
      ).toEqual(approval);
    }
  }
});

test("the artifact approval reader refuses an undeclared member", () => {
  const approval = captured("v1-artifact.json").own?.approval as Json;
  expect(contract.ArtifactApprovalSchema.safeParse(approval).success).toBeTrue();
  for (const member of ["carried_from_version", "current_sha256", "digest_owed"]) {
    expect(
      contract.ArtifactApprovalSchema.safeParse({ ...approval, [member]: null }).success,
      member
    ).toBeFalse();
  }
});

test("captured artifact creation and version payloads parse", () => {
  const created = payloadOf("draft_created");
  expect<unknown>(contract.WrittenArtifactCreatedEventPayloadSchema.parse(created)).toEqual(
    created
  );
  expect(contract.ArtifactCreatedEventPayloadSchema.parse(created)).toEqual({
    artifact: { id: "00000000-0000-4000-8000-000000000012", slug: "draft-md", name: "draft.md" },
  });

  const version = payloadOf("carried_version");
  expect<unknown>(contract.WrittenArtifactVersionEventPayloadSchema.parse(version)).toEqual(
    version
  );
  expect(contract.ArtifactVersionEventPayloadSchema.parse(version)).toEqual({
    artifact_id: "00000000-0000-4000-8000-000000000004",
    name: "notes.md",
    version: { number: 3, summary: null },
  });
});

test("written review payloads match the producer", () => {
  for (const scenario of REVIEW_EVENTS) {
    const payload = payloadOf(scenario);
    expect<unknown>(
      contract.WrittenArtifactReviewEventPayloadSchema.parse(payload),
      scenario
    ).toEqual(payload);
    if (scenario === "parent_approved") {
      expect(payload.kind).toBe("parent_owner");
      expect(payload.parent_issue_key).toBe("BRK-1");
    } else {
      expect(payload, scenario).not.toHaveProperty("parent_issue_key");
    }
  }
});

test("tolerant review parsing keeps declared provenance and accepts old frames", () => {
  const schema = contract.ArtifactReviewEventPayloadSchema;
  for (const scenario of REVIEW_EVENTS) {
    const payload = payloadOf(scenario);
    const parsed = schema.safeParse({ ...payload, carried_from_version: 1 });
    const { kind: _kind, ...declared } = payload;
    expect(parsed.success && parsed.data, scenario).toEqual(declared);
  }
  for (const file of ["artifact-approved.json", "artifact-changes-requested.json"]) {
    const envelope = JSON.parse(
      readFileSync(
        new URL(`../../daemon/internal/intake/testdata/dispatch/${file}`, import.meta.url),
        "utf8"
      )
    ) as Json;
    const event = JSON.parse(String(envelope.payload)) as Json;
    const old = event.payload as Json;
    expect("content_sha256" in old || "kind" in old, file).toBe(false);
    const parsed = schema.safeParse(old);
    expect(parsed.success && parsed.data, file).toEqual(old);
  }
});

test("baseline general event reader accepts added review members", () => {
  for (const [scenario, event] of Object.entries(events)) {
    const payload = { ...(event.payload as Json), carried_from_version: 1, digest_owed: false };
    const added = { ...event, payload };
    const parsed = contract.DispatchEventSchema.safeParse(added);
    expect(parsed.success && parsed.data.payload, scenario).toEqual(payload);
    const reading = contract.readDispatchPayload(added);
    expect(reading.kind, scenario).toBe("event");
    if (reading.kind === "event") {
      expect(reading.event.payload, scenario).toEqual(payload);
      expect(reading.wireEvent, scenario).toBe(added);
    }
  }
});

const MY_REVIEWS_ANSWER = [
  "get",
  "responses",
  "200",
  "content",
  "application/json",
  "schema",
] as const;
const MY_REVIEWS_PATH = ["paths", "/api/v1/me/reviews", ...MY_REVIEWS_ANSWER] as const;
const MY_REVIEW_ROW = ["components", "schemas", "MyReviewRow", "properties"] as const;
const MY_REVIEW_DOCUMENT = ["components", "schemas", "MyReviewDocument", "properties"] as const;
const REQUIRED_REVIEW_MEMBERS = [
  [MY_REVIEW_ROW, "carries_version"],
  [MY_REVIEW_DOCUMENT, "slug"],
] as const;

function valueAt(document: unknown, path: readonly string[]): unknown {
  let value = document;
  for (const member of path) {
    if (value === null || typeof value !== "object") return undefined;
    value = (value as Json)[member];
  }
  return value;
}

function myReviewsProblems(document: unknown): string[] {
  const problems: string[] = [];
  const refs = [
    [[...MY_REVIEWS_PATH, "$ref"], "MyReviewsResponse"],
    [
      ["components", "schemas", "MyReviewsResponse", "properties", "rows", "items", "$ref"],
      "MyReviewRow",
    ],
    [[...MY_REVIEW_ROW, "document", "$ref"], "MyReviewDocument"],
  ] as const;
  for (const [at, schema] of refs) {
    const ref = valueAt(document, at);
    if (ref !== `#/components/schemas/${schema}`) problems.push(`${at.join(".")}: ${String(ref)}`);
  }
  for (const [properties, name] of REQUIRED_REVIEW_MEMBERS) {
    const at = [...properties, name];
    if (valueAt(document, at) === undefined) problems.push(`${at.join(".")}: not declared`);
    const required = valueAt(document, [...properties.slice(0, -1), "required"]);
    if (!Array.isArray(required) || !required.includes(name)) {
      problems.push(`${at.join(".")}: not required`);
    }
  }
  return problems;
}

test("the caller's reviews route answers rows that declare the carried version and the document's slug", () => {
  expect(myReviewsProblems(v1Document)).toEqual([]);
});

test("a document whose reviews chain names another schema or drops a member fails the chain check", () => {
  const dropped = structuredClone(v1Document);
  Reflect.deleteProperty(valueAt(dropped, MY_REVIEW_ROW) as Json, "carries_version");
  Reflect.deleteProperty(valueAt(dropped, MY_REVIEW_DOCUMENT) as Json, "slug");
  expect(myReviewsProblems(dropped)).toEqual([
    "components.schemas.MyReviewRow.properties.carries_version: not declared",
    "components.schemas.MyReviewDocument.properties.slug: not declared",
  ]);

  const optional = structuredClone(v1Document);
  for (const [properties, name] of REQUIRED_REVIEW_MEMBERS) {
    const component = valueAt(optional, properties.slice(0, -1)) as { required: string[] };
    component.required = component.required.filter((field) => field !== name);
  }
  expect(myReviewsProblems(optional)).toEqual([
    "components.schemas.MyReviewRow.properties.carries_version: not required",
    "components.schemas.MyReviewDocument.properties.slug: not required",
  ]);

  const retargeted = structuredClone(v1Document);
  (valueAt(retargeted, MY_REVIEWS_PATH) as Json).$ref = "#/components/schemas/MyRepliesResponse";
  (valueAt(retargeted, ["paths", "/api/v1/me/replies", ...MY_REVIEWS_ANSWER]) as Json).$ref =
    "#/components/schemas/MyReviewsResponse";
  (valueAt(retargeted, [...MY_REVIEW_ROW, "document"]) as Json).$ref =
    "#/components/schemas/InboxDocument";
  expect(myReviewsProblems(retargeted)).toEqual([
    "paths./api/v1/me/reviews.get.responses.200.content.application/json.schema.$ref: #/components/schemas/MyRepliesResponse",
    "components.schemas.MyReviewRow.properties.document.$ref: #/components/schemas/InboxDocument",
  ]);
});
