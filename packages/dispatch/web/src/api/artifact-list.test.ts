import { expect, test } from "bun:test";
import { http } from "msw";
import { answerRequests } from "../__tests__/network";
import { allArtifacts } from "./artifact-list";

const FIRST = "/api/v2/artifacts?issue=CORE-1&limit=200";
const SECOND = "/api/v2/artifacts?issue=CORE-1&limit=200&page_token=a%2Bb%3D";
const THIRD = "/api/v2/artifacts?page_token=c";

function serve(pages: Readonly<Record<string, Response>>): string[] {
  const asked: string[] = [];
  answerRequests(
    http.get("/api/v2/artifacts", ({ request }) => {
      const { pathname, search } = new URL(request.url);
      asked.push(`${pathname}${search}`);
      return pages[`${pathname}${search}`];
    })
  );
  return asked;
}

const page = (ids: readonly string[], next: string | null) =>
  Response.json({ items: ids.map((id) => ({ id })), next, total: 5 });

test("an owner's documents are read to the last page, each page at the address that the one before it gives", async () => {
  const asked = serve({
    [FIRST]: page(["d1", "d2"], SECOND),
    [SECOND]: page(["d3", "d4"], THIRD),
    [THIRD]: page(["d5"], null),
  });

  const ids = (await allArtifacts({ issue: "CORE-1" })).map(({ id }) => id);

  expect(ids).toEqual(["d1", "d2", "d3", "d4", "d5"]);
  expect(asked).toEqual([FIRST, SECOND, THIRD]);
});

test("an owner's documents fail when a later page is refused", async () => {
  serve({
    [FIRST]: page(["d1"], SECOND),
    [SECOND]: Response.json({ code: "FORBIDDEN", error: "refused" }, { status: 403 }),
  });

  await expect(allArtifacts({ issue: "CORE-1" })).rejects.toThrow("refused");
});
