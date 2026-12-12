// The reads of a document's approval and reviews that this client and the CLI and plugins built on
// it make (T5 of the approval reader inventory, `packages/contracts/src/approval-readers.test.ts`),
// and the two published OpenAPI documents' verdicts on those answers (C8 and C9), replayed over
// what Dispatch's own routes answered (`packages/contracts/fixtures/approval-readers`, which
// `TestTheApprovalReaderFixturesAreThisBuildsAnswers` in `packages/envoy/internal/dispatch/api`
// captures, and that package's `testdata/first_load/issue.artifacts-brief.json`, held by
// `TestFirstLoadOptionsAnswerTheirShape`). No answer here is written by hand: each is a captured
// one, or a captured one with members a later Dispatch may add laid over it. The inventory's scan
// of this package's deployed sources runs here too.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { ArtifactApprovalSchema } from "@legion/contracts/dispatch-api";
import {
  ADDED,
  captured,
  deployedApprovalReaders,
  withAddedApproval,
} from "../../test/approval-readers";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { answerErrors } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

type Json = Record<string, unknown>;

/** A client of a fake Dispatch that answers every request with `body`, and each request the client
 *  sent, as `METHOD path?query`. */
function answering(body: unknown) {
  const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => Response.json(body) });
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);
  const requests = () => calls.map(({ method, url }) => `${method} ${url.pathname}${url.search}`);
  return { client, requests };
}

describe("the approval reader inventory's client reads (T5)", () => {
  // `getArtifact` and `getIssueEvents` parse JSON and cast it: every member Dispatch sends reaches
  // the caller, and none is refused. So each document read of `v1-artifact.json`, in every
  // approval state, and each event of `events.json` reads as Dispatch sent it, and so does each
  // with members a later Dispatch may add, on the approval, on the document and on an event's
  // payload.
  test("baseline HTTP reads tolerate approval additions", async () => {
    const reads = Object.entries(captured("v1-artifact.json"));
    expect(reads.map(([scenario]) => scenario).sort()).toEqual([
      "awaiting",
      "carried",
      "changes_requested",
      "draft",
      "own",
      "plan_review",
      "stale",
    ]);
    for (const [scenario, read] of reads) {
      const body = read as Json;
      for (const answer of [body, withAddedApproval(body)]) {
        const { client, requests } = answering(answer);
        expect<unknown>(await client.getArtifact(body.id as string), scenario).toEqual(answer);
        expect(requests()).toEqual([`GET /api/v1/artifacts/${body.id as string}`]);
      }
    }

    const events = Object.values(captured("events.json")) as Json[];
    const withProvenance = events.map((event) => ({
      ...event,
      payload: { ...(event.payload as Json), ...ADDED },
    }));
    for (const answer of [events, withProvenance]) {
      const { client, requests } = answering(answer);
      expect<unknown>(await client.getIssueEvents("READER-1", 0, 50)).toEqual(answer);
      expect(requests()).toEqual(["GET /api/v1/issues/READER-1/events?after=0&limit=50"]);
    }
  });
});

describe("the approval reader inventory's scan of envoy-client", () => {
  test("every deployed envoy-client file that parses the approval shapes is an entry's, and no anchor there is dead", () => {
    const { readers, unregistered, deadAnchors } = deployedApprovalReaders("envoy-client");
    expect(unregistered).toEqual([]);
    expect(deadAnchors).toEqual([]);
    // delivery.ts, T8's renderer, is among the files the scan finds, so a scan that recognizes no
    // parser fails here too.
    expect(readers).toContain("envoy-client/src/delivery.ts");
  });
});

const V1_ARTIFACT = "GET /api/v1/artifacts/{id}";
const V1_ISSUE = "GET /api/v1/issues/{key}";
const V1_REVIEWS = "GET /api/v1/artifacts/{id}/reviews";
const V1_EVENTS = "GET /api/v1/issues/{key}/events";
const V2_ARTIFACT = "GET /api/v2/artifacts/{id}";
const V2_REVIEWS = "GET /api/v2/artifacts/{id}/reviews";
/** Ajv's words for a member a closed object does not declare. */
const CLOSED = "must NOT have additional properties";

describe("the published OpenAPI documents' verdicts on approval answers (C8, C9)", () => {
  // Each captured answer this test reads is one its version's document declares, which
  // `answerErrors` reads it against (the v2 document for a route under /api/v2/): the v1 document
  // holds `v1-artifact.json`, `v1-artifact-trees.json`, `v1-reviews.json`, `events.json`, the brief
  // issue answer captured under `testdata/first_load`, and the three /api/v1 review routes' answers
  // of `write-answers.json`. The brief answer uses IssueBriefDetail's ArtifactBriefRow and
  // ArtifactBriefRead, not a new Zod parser: only its nested approvals are read through the
  // existing strict ArtifactApprovalSchema. The v2 document holds `v2-artifact.json`,
  // `v2-reviews.json` and the two /api/v2 review routes' answers. A member a later Dispatch adds to
  // an approval or a review is one the v1 document still admits, since its objects take members
  // they do not name, and one the v2 document refuses, since each of its objects is closed: a client
  // that validated against the old v2 document would refuse that answer, which is why the change
  // that sends such a member declares it in both documents in the same change.
  test("the baseline v1 document admits added approval members and the closed v2 document refuses them", () => {
    for (const name of ["v1-artifact.json", "v1-artifact-trees.json"]) {
      for (const [scenario, read] of Object.entries(captured(name))) {
        const body = read as Json;
        expect(answerErrors(V1_ARTIFACT, 200, body), `${name} ${scenario}`).toEqual([]);
        const added = withAddedApproval(body);
        expect(answerErrors(V1_ARTIFACT, 200, added), `${name} ${scenario}`).toEqual([]);
      }
    }
    const { body: brief, status } = JSON.parse(
      readFileSync(
        new URL(
          "../../../envoy/internal/dispatch/api/testdata/first_load/issue.artifacts-brief.json",
          import.meta.url
        ),
        "utf8"
      )
    ) as { body: Json & { artifacts: Json[] }; status: number };
    expect(answerErrors(V1_ISSUE, status, brief), "brief issue").toEqual([]);
    const documents = brief.artifacts.filter((artifact) => artifact.kind === "doc");
    const states = documents.map((artifact) => (artifact.approval as Json).state);
    expect([...new Set(states)].sort()).toEqual(["draft", "stale"]);
    for (const artifact of documents) {
      const approval = artifact.approval as Json;
      const versions = artifact.versions as Json[];
      expect(artifact, artifact.slug as string).not.toHaveProperty("created_by");
      expect(versions, artifact.slug as string).toHaveLength(1);
      expect(versions[0], artifact.slug as string).not.toHaveProperty("authors");
      expect(versions[0]?.number, artifact.slug as string).toBe(approval.latest_version);
      expect(artifact.version_count, artifact.slug as string).toBeGreaterThanOrEqual(
        versions.length
      );
      const parsed = ArtifactApprovalSchema.safeParse(approval);
      expect<unknown>(parsed.success && parsed.data, artifact.slug as string).toEqual(approval);
      if (approval.state === "draft") {
        expect(approval).toEqual({
          state: "draft",
          latest_version: versions[0]?.number,
          carries_version: null,
        });
      } else {
        expect(approval).toMatchObject({
          state: "stale",
          kind: "person",
          by: { kind: "user", proven: true },
          carries_version: null,
        });
        expect(approval.version).toBeLessThan(approval.latest_version as number);
        expect(approval.content_sha256).toMatch(/^[0-9a-f]{64}$/);
        expect(artifact.version_count).toBeGreaterThan(versions.length);
      }
      const added = ArtifactApprovalSchema.safeParse({ ...approval, ...ADDED });
      expect(added.success, artifact.slug as string).toBe(false);
      if (!added.success) {
        const keys = added.error.issues.flatMap((issue) =>
          issue.code === "unrecognized_keys" && issue.path.length === 0 ? issue.keys : []
        );
        expect(keys.sort(), artifact.slug as string).toEqual(Object.keys(ADDED).sort());
      }
    }
    const withBriefAdditions = {
      ...brief,
      artifacts: brief.artifacts.map((artifact) =>
        artifact.kind === "doc" ? withAddedApproval(artifact) : artifact
      ),
    };
    expect(answerErrors(V1_ISSUE, status, withBriefAdditions), "brief approval additions").toEqual(
      []
    );

    // The validator must read the brief projection and its nested approval, not accept any JSON.
    const withoutCounts = {
      ...brief,
      artifacts: brief.artifacts.map(({ version_count: _count, ...artifact }) => artifact),
    };
    expect(answerErrors(V1_ISSUE, status, withoutCounts)).toContain(
      "/artifacts/0 must have required property 'version_count'"
    );
    const wrongApproval = {
      ...brief,
      artifacts: brief.artifacts.map((artifact) =>
        artifact.kind === "doc"
          ? {
              ...artifact,
              approval: { ...(artifact.approval as Json), latest_version: "not-a-version" },
            }
          : artifact
      ),
    };
    const briefErrors = answerErrors(V1_ISSUE, status, wrongApproval);
    for (const [index, artifact] of brief.artifacts.entries()) {
      if (artifact.kind !== "doc") continue;
      expect(briefErrors, artifact.slug as string).toContain(
        `/artifacts/${index}/approval/latest_version must be integer`
      );
    }

    for (const [scenario, list] of Object.entries(captured("v1-reviews.json"))) {
      const reviews = list as Json[];
      expect(answerErrors(V1_REVIEWS, 200, reviews), scenario).toEqual([]);
      const added = reviews.map((review) => ({ ...review, ...ADDED }));
      expect(answerErrors(V1_REVIEWS, 200, added), scenario).toEqual([]);
    }
    const answers = captured("write-answers.json") as Record<string, Json>;
    for (const [scenario, route] of [
      ["v1_reviews", "POST /api/v1/artifacts/{id}/reviews"],
      ["v1_version_reviews", "POST /api/v1/artifacts/{id}/versions/{number}/reviews"],
      ["v1_plan_reviews", "POST /api/v1/artifacts/{id}/plan-reviews"],
    ] as const) {
      const review = answers[scenario] as Json;
      expect(answerErrors(route, 201, review), scenario).toEqual([]);
      expect(answerErrors(route, 201, { ...review, ...ADDED }), scenario).toEqual([]);
    }
    const events = Object.values(captured("events.json"));
    expect(answerErrors(V1_EVENTS, 200, events)).toEqual([]);

    for (const [scenario, read] of Object.entries(captured("v2-artifact.json"))) {
      const body = read as Json;
      expect(answerErrors(V2_ARTIFACT, 200, body), scenario).toEqual([]);
      const refused = answerErrors(V2_ARTIFACT, 200, {
        ...body,
        approval: { ...(body.approval as Json), carried_from_version: 1 },
      });
      expect(refused, scenario).toContain(`/approval ${CLOSED}`);
    }
    for (const [scenario, read] of Object.entries(captured("v2-reviews.json"))) {
      const page = read as Json & { items: Json[] };
      expect(answerErrors(V2_REVIEWS, 200, page), scenario).toEqual([]);
      const refused = answerErrors(V2_REVIEWS, 200, {
        ...page,
        items: page.items.map((review) => ({ ...review, carried_from_version: null })),
      });
      expect(refused, scenario).toContain(`/items/0 ${CLOSED}`);
    }
    for (const [scenario, route] of [
      ["v2_reviews", "POST /api/v2/artifacts/{id}/reviews"],
      ["v2_plan_reviews", "POST /api/v2/artifacts/{id}/plan-reviews"],
    ] as const) {
      const review = answers[scenario] as Json;
      expect(answerErrors(route, 201, review), scenario).toEqual([]);
      const added = { ...review, carried_from_version: null };
      expect(answerErrors(route, 201, added), scenario).toEqual([`/ ${CLOSED}`]);
    }
  });
});
