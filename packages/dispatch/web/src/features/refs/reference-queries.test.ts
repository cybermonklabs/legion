import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";
import { namedRow } from "../../__tests__/document-rows";
import { answerRequests } from "../../__tests__/network";
import { agentArtifactsQuery } from "./reference-queries";

test("an agent's files are its newest hundred, the newest first, in one request", async () => {
  const files = Array.from({ length: 205 }, (_, index) =>
    namedRow({ id: `file-${index + 1}`, name: "run.png", slug: `run-png-${index + 1}` })
  );
  const asked: string[] = [];
  answerRequests(
    http.get("/api/v2/agents/ses-1/artifacts", ({ request }) => {
      const { search, searchParams } = new URL(request.url);
      asked.push(search);
      const limit = Number(searchParams.get("limit") ?? 50);
      const offset = Number(searchParams.get("offset") ?? 0);
      const sorted = searchParams.get("sort") === "-created_at" ? [...files].reverse() : files;
      const items = sorted.slice(offset, offset + limit);
      return Response.json({ items, limit, offset, total: files.length });
    })
  );

  const listed = await new QueryClient().fetchQuery(agentArtifactsQuery("ses-1"));

  expect(asked).toEqual(["?limit=100&sort=-created_at"]);
  expect(listed.map(({ id }) => id)).toEqual(
    Array.from({ length: 100 }, (_, index) => `file-${205 - index}`)
  );
});
