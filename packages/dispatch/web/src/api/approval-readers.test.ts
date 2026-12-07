import { expect, test } from "bun:test";

import artifactReads from "../../../../contracts/fixtures/approval-readers/v1-artifact-trees.json";
import reviewLists from "../../../../contracts/fixtures/approval-readers/v1-reviews-trees.json";
import writeAnswers from "../../../../contracts/fixtures/approval-readers/write-answers.json";
import { createApiClient, type FetchImplementation } from "./client";

type Json = Record<string, unknown>;

/** Members a later Dispatch may add to an approval or a review: the source version of a carried
 *  approval, the verdict on the latest version, and one no release names yet. */
const ADDED = {
  carried_from_version: 1,
  current_sha256: "a".repeat(64),
  digest_owed: false,
  a_member_no_release_names: { nested: [1, "two", null] },
};

/** A Dispatch that answers every request with `body` and `status`, recording what it was sent. */
function answering(body: unknown, status = 200) {
  const requests: { path: string; trees: string | null; method: string }[] = [];
  const fetchImpl: FetchImplementation = async (input, init) => {
    requests.push({
      path: input.toString(),
      trees: new Headers(init?.headers).get("Dispatch-Trees"),
      method: init?.method ?? "GET",
    });
    return Response.json(body, { status });
  };
  return { api: createApiClient(fetchImpl), requests };
}

// The web app's reads and review writes (T1 of the approval reader inventory,
// `packages/contracts/src/approval-readers.test.ts`) parse JSON and cast it to the generated type:
// no schema reads the answer, so every member Dispatch sends reaches the page and none is
// refused. The page asks for the display trees, so Dispatch answers the trees wrapper; each
// answer here is one Dispatch's own route gave (`packages/contracts/fixtures/approval-readers`),
// as captured and with members a later Dispatch may add. The page tells a carried approval from
// the person's own only by its reason: both read approved, by the same person.
test("baseline web client reads own and carried approvals", async () => {
  const reads = artifactReads as Record<string, Json>;
  for (const [scenario, body] of Object.entries(reads)) {
    const added = {
      ...body,
      another_member_no_release_names: true,
      approval: { ...(body.approval as Json), ...ADDED },
    };
    for (const answer of [body, added]) {
      const { api, requests } = answering(answer);
      expect(await api.getArtifact(body.id as string), scenario).toEqual(answer as never);
      expect(requests).toEqual([
        { path: `/api/v1/artifacts/${body.id as string}`, trees: "1", method: "GET" },
      ]);
    }
  }
  const own = reads.own?.approval as Json;
  const carried = reads.carried?.approval as Json;
  expect([own.state, carried.state]).toEqual(["approved", "approved"]);
  expect(carried.by).toEqual(own.by);
  expect(own.reason).toBeUndefined();
  expect(carried.reason).toStartWith("Carried forward from the approval of version 1:");

  for (const [scenario, list] of Object.entries(reviewLists as Record<string, Json[]>)) {
    const id = list[0]?.artifact_id as string;
    const added = list.map((review) => ({ ...review, ...ADDED }));
    for (const answer of [list, added]) {
      const { api, requests } = answering(answer);
      expect(await api.listArtifactReviews(id), scenario).toEqual(answer as never);
      expect(requests).toEqual([
        { path: `/api/v1/artifacts/${id}/reviews`, trees: "1", method: "GET" },
      ]);
    }
  }

  const review = (writeAnswers as Record<string, Json>).v1_reviews as Json;
  for (const answer of [review, { ...review, ...ADDED }]) {
    const { api, requests } = answering(answer, 201);
    const id = review.artifact_id as string;
    const written = await api.createArtifactReview(id, { state: "approved" }, { key: "write-1" });
    expect(written).toEqual(answer as never);
    expect(requests).toEqual([
      { path: `/api/v1/artifacts/${id}/reviews`, trees: "1", method: "POST" },
    ]);
  }
});
