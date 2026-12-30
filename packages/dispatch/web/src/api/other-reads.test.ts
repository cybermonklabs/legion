import { expect, test } from "bun:test";

import { issueDecisionsQuery } from "../features/doc/spec-marks";
import { projectArtifactQuery } from "../features/document/useProjectArtifact";
import { artifactQueryOptions } from "../features/inbox/PaneDocument";
import { askQuery } from "../features/refs/reference-target";
import { ApiError } from "./client";
import { readState } from "./page-error";
import {
  askThreadQuery,
  issueListingQuery,
  issueQuery,
  listingFirstPageQuery,
  membersQuery,
  prioritiesQuery,
  prioritySummaryQuery,
} from "./queries";
import { DispatchQueryClient } from "./query-client";

const document = { project: "CORE", slug: "notes" };

const pairs = [
  ["an issue, short and whole", issueQuery("CORE-1"), issueQuery("CORE-1", true)],
  ["an ask and its thread", askQuery("ask-1"), askThreadQuery("ask-1")],
  [
    "an issue's decisions and its spec marks",
    issueDecisionsQuery("CORE-1", true),
    issueDecisionsQuery("CORE-1", true, "spec-marks"),
  ],
  ["the priorities and their summary", prioritiesQuery(), prioritySummaryQuery()],
  [
    "a priority's work and its first page",
    issueListingQuery({ advances: "ship-it" }, true),
    listingFirstPageQuery({ advances: "ship-it" }, true),
  ],
  [
    "the work of a priority whose id is pages, closed issues included, and its first page",
    issueListingQuery({ advances: "pages" }),
    listingFirstPageQuery({ advances: "pages" }),
  ],
  ["two pages of the members", membersQuery(100), membersQuery(100, 100)],
  [
    "a document by its address and by its id",
    projectArtifactQuery({ kind: "document", ...document }),
    artifactQueryOptions("artifact-1"),
  ],
  [
    "an issue's document by its address and by its id",
    { queryKey: ["artifacts", "CORE-1", "notes"] },
    artifactQueryOptions("artifact-1"),
  ],
] as const;

test.each(
  pairs.flatMap(([what, one, other]) => [
    { other: other.queryKey, refused: one.queryKey, title: `${what}` },
    { other: one.queryKey, refused: other.queryKey, title: `${what}, the other way round` },
  ])
)(
  "$title: a refusal of one read stands for both until each succeeds",
  async ({ other, refused }) => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const item = { id: "artifact-1" };
    const stands = () => [readState(client, refused).kind, readState(client, other).kind];
    const succeed = (queryKey: readonly unknown[]) =>
      client.fetchQuery({ queryFn: async () => ({ ...item }), queryKey });
    const fail = (status: number) =>
      client
        .fetchQuery({
          queryFn: () => Promise.reject(new ApiError(status, { error: "no" })),
          queryKey: refused,
        })
        .catch(() => undefined);
    await succeed(refused);
    await succeed(other);
    await succeed(["issue", "CORE-2"]);
    expect(stands()).toEqual(["current", "current"]);

    await fail(404);
    expect(stands()).toEqual(["refused", "refused"]);
    expect(readState(client, ["issue", "CORE-2"]).kind).toBe("current");

    await succeed(other);
    expect(stands()).toEqual(["refused", "current"]);
    await fail(503);
    expect(stands()).toEqual(["refused", "current"]);
    await fail(404);
    expect(stands()).toEqual(["refused", "refused"]);
    await succeed(other);
    await succeed(refused);
    expect(stands()).toEqual(["current", "current"]);

    const retried = Promise.withResolvers<void>();
    const cut = client
      .fetchQuery({
        queryFn: () => {
          retried.resolve();
          return Promise.reject(new ApiError(404, { error: "no" }));
        },
        queryKey: refused,
        retry: 1,
        retryDelay: 60_000,
      })
      .catch(() => undefined);
    await retried.promise;
    await new Promise((heard) => setTimeout(heard));
    await client.cancelQueries({ queryKey: refused });
    await cut;
    await succeed(other);
    await fail(503);
    expect(stands()).toEqual(["old", "current"]);
  }
);
