import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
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

const approvalDocument = {
  artifact_id: "00000000-0000-4000-8000-000000000004",
  name: "Member ledger",
  version: 1,
  requested_version: 1,
};

test("approval document parsing preserves the server-provided address", () => {
  const address = { project: "V1MEM", slug: "member-ledger" };
  const parsed = contract.AskApprovalDocumentSchema.safeParse({ ...approvalDocument, address });
  expect(parsed).toMatchObject({ success: true, data: { address } });
});

test("approval document parsing accepts a legacy payload without an address", () => {
  const parsed = contract.AskApprovalDocumentSchema.parse(approvalDocument);
  expect(parsed).toStrictEqual(approvalDocument);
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
