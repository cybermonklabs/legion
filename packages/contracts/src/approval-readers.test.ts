import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import * as contract from "./dispatch-api";

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
/**
 * The approval reader inventory: every reader and writer, deployed or exported, of a document's
 * review, its approval and the `artifact.approved` and `artifact.changes_requested` payload, with
 * the way each one parses what Dispatch sends it. It is
 * `packages/contracts/testdata/approval-readers.json`, whose `about` points here. This comment
 * describes each of its other members, every path in them relative to `packages/`:
 *
 * - `readers`: the entries. The ids are the inventory's: G for Dispatch's own Go shapes, writers
 *   and wrappers, D for the Legion daemon's reads, C for this package's contracts and the
 *   published OpenAPI documents, T for the deployed TypeScript readers. Each entry names what it
 *   reads (`reads`), the source it describes (`anchors`, each `[file, text]`: the file, or a
 *   package directory ending in `/` for an envoy anchor, and the text it cites there), how it
 *   parses (`mode`), the tests in this tree that hold the entry
 *   (`held`, each `[file, name]`), and the tests the change that alters its shape adds (`later`,
 *   named so that change knows what it owes). Where a later change deleted the reader, or a part
 *   of it, the entry keeps its id and says what went and the pull request that took it
 *   (`removed`); an entry whose whole reader went anchors, holds and owes nothing. The tests read
 *   an entry's `id` and its `anchors`, but D1-D6's anchors, and `REPLAYS` below holds each
 *   contract parser's replays under the id of its entry. `reads`, `mode`, `held`, `later` and
 *   `removed` are the inventory's
 *   record: no test reads them.
 * - `shape_parsers`: each exported contract schema that reaches the three shapes: the approval,
 *   the artifact that nests it, the version, or a field of the review payload or of the version.
 *   A test below holds it to this package's exports, and the deployed scans look for these names.
 * - `deployed_sources`: the deployed TypeScript trees scanned for each package by
 *   `deployedApprovalReaders` in `packages/envoy-client/test/approval-readers.ts`.
 *
 * A source read guards the exported parser inventory: a new parser that reaches these shapes
 * fails here until the inventory names it. The deployed scan reports a file that starts parsing
 * the shapes with a contract schema until an entry anchors it.
 * In the envoy module, the code-rule analyzer `approvalreaders`
 * (`packages/envoy/internal/lint/approvalreaders`)
 * refuses a declaration that starts holding `model.ArtifactReview` until the text of an entry's
 * anchor stands inside it, and a non-test file whose strings start naming `artifact_reviews` until
 * the text of an entry's anchor stands in the file. It reads its own copy of this file's envoy
 * anchors (`approvalreaders.Anchors`). The analyzer and its tests check envoy anchors. The deployed
 * scan (`deadAnchors`) reports missing files and empty or unmatched anchor text in the trees it reads.
 * Real parser replay proves each parse mode: the captured answers under `fixtures/approval-readers`
 * are what this build's routes answered (`TestTheApprovalReaderFixturesAreThisBuildsAnswers` in
 * `packages/envoy/internal/dispatch/api`), and each replay reads the captured value it names
 * through its contract parser, as captured and with a member no release names.
 */

/** The packages directory, which every path of the inventory is relative to. */
const PACKAGES = path.join(import.meta.dir, "..", "..");

=======
/**
 * The approval reader inventory: every reader and writer, deployed or exported, of a document's
 * review, its approval and the `artifact.approved` and `artifact.changes_requested` payload, with
 * the way each one parses what Dispatch sends it. It is
 * `packages/contracts/testdata/approval-readers.json`, whose `about` points here. This comment
 * describes each of its other members, every path in them relative to `packages/`:
 *
 * - `readers`: the entries. The ids are the inventory's: G for Dispatch's own Go shapes, writers
 *   and wrappers, D for the Legion daemon's reads, C for this package's contracts and the
 *   published OpenAPI documents, T for the deployed TypeScript readers. Each entry names what it
 *   reads (`reads`), the source it describes (`anchors`, each `[file, text]`: the file, or a
 *   package directory ending in `/` for an envoy anchor, and the text it cites there), how it
 *   parses (`mode`), the tests in this tree that hold the entry
 *   (`held`, each `[file, name]`), and the tests the change that alters its shape adds (`later`,
 *   named so that change knows what it owes). Where a later change deleted the reader, or a part
 *   of it, the entry keeps its id and says what went and the pull request that took it
 *   (`removed`); an entry whose whole reader went anchors, holds and owes nothing.
 * - `shape_parsers`: each exported contract schema that reaches the three shapes: the approval,
 *   the artifact that nests it, the version, or a field of the review payload or of the version.
 *
 * In the envoy module, the code-rule analyzer `approvalreaders`
 * (`packages/envoy/internal/lint/approvalreaders`)
 * refuses a declaration that starts holding `model.ArtifactReview` until the text of an entry's
 * anchor stands inside it, and a non-test file whose strings start naming `artifact_reviews` until
 * the text of an entry's anchor stands in the file. It reads its own copy of this file's envoy
 * anchors (`approvalreaders.Anchors`).
 * Real parser replay proves each parse mode: the captured answers under `fixtures/approval-readers`
 * are what this build's routes answered (`TestTheApprovalReaderFixturesAreThisBuildsAnswers` in
 * `packages/envoy/internal/dispatch/api`), and each replay reads the captured value it names
 * through its contract parser, as captured and with a member no release names.
 */

/** The packages directory, which every path of the inventory is relative to. */
const PACKAGES = path.join(import.meta.dir, "..", "..");

>>>>>>> f18118e6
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
