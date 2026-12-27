import { expect, test } from "bun:test";

import { issueDecisionsQuery } from "../features/doc/spec-marks";
import { projectArtifactQuery } from "../features/document/useProjectArtifact";
import { artifactQueryOptions } from "../features/inbox/PaneDocument";
import { askQuery } from "../features/refs/reference-target";
import { ApiError } from "./client";
import { askThreadQuery, issueQuery, prioritiesQuery, prioritySummaryQuery } from "./queries";
import { DispatchQueryClient, refusalStands } from "./query-client";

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
    "a document by its address and by its id",
    projectArtifactQuery({ kind: "document", ...document }),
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
    const stands = () => [refusalStands(client, refused), refusalStands(client, other)];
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
    expect(stands()).toEqual([false, false]);

    await fail(404);
    expect(stands()).toEqual([true, true]);
    expect(refusalStands(client, ["issue", "CORE-2"])).toBe(false);

    await succeed(other);
    expect(stands()).toEqual([true, false]);
    await fail(503);
    expect(stands()).toEqual([true, false]);
    await fail(404);
    expect(stands()).toEqual([true, true]);
    await succeed(other);
    await succeed(refused);
    expect(stands()).toEqual([false, false]);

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
    expect(stands()).toEqual([true, false]);
  }
);
