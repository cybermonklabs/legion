/** @stack real A live issue edit rereads just the loaded List page containing the issue. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";

interface ListAnswer {
  items: { key: string; title: string }[];
  next_cursor?: string;
}

test("a title edit on page two rereads only that cursor's page", async ({ page }) => {
  test.setTimeout(150_000);
  await createProject({ key: "AA", name: "Alpha" });
  for (let batch = 0; batch < 21; batch++) {
    const size = batch === 20 ? 5 : 10;
    await Promise.all(
      Array.from({ length: size }, (_, index) =>
        createIssue({ project: "AA", title: `List issue ${batch * 10 + index + 1}` })
      )
    );
  }
  const cursors: (string | null)[] = [];
  const readList = (url: string) => new URL(url).pathname === "/api/v2/issues";
  page.on("request", (request) => {
    if (request.method() === "GET" && readList(request.url())) {
      cursors.push(new URL(request.url()).searchParams.get("cursor"));
    }
  });
  const firstResponse = page.waitForResponse((response) => readList(response.url()));
  await page.goto("/issues");
  const first: ListAnswer = await (await firstResponse).json();
  expect(first.items).toHaveLength(100);
  expect(first.next_cursor).toEqual(expect.any(String));

  const secondResponse = page.waitForResponse(
    (response) =>
      readList(response.url()) &&
      new URL(response.url()).searchParams.get("cursor") === first.next_cursor
  );
  await page.getByRole("button", { name: "Show more" }).click();
  const second: ListAnswer = await (await secondResponse).json();
  expect(second.items).toHaveLength(100);
  expect(second.next_cursor).toEqual(expect.any(String));
  const thirdResponse = page.waitForResponse(
    (response) =>
      readList(response.url()) &&
      new URL(response.url()).searchParams.get("cursor") === second.next_cursor
  );
  await page.getByRole("button", { name: "Show more" }).click();
  const third: ListAnswer = await (await thirdResponse).json();
  expect(third.items).toHaveLength(5);
  await expect(page.getByText("205 issues in board order.", { exact: true })).toBeVisible();
  expect(cursors).toEqual([null, first.next_cursor, second.next_cursor]);

  const changed = second.items.at(40);
  if (changed === undefined)
    throw new Error("The control did not seed an issue in the second page.");
  const refresh = page.waitForResponse(
    (response) =>
      readList(response.url()) &&
      new URL(response.url()).searchParams.get("cursor") === first.next_cursor
  );
  await patchIssue(changed.key, { title: "Title changed on page two" });
  const answer: ListAnswer = await (await refresh).json();
  expect(answer.items).toContainEqual(
    expect.objectContaining({ key: changed.key, title: "Title changed on page two" })
  );
  expect(answer.next_cursor).toBe(second.next_cursor);
  expect(cursors).toEqual([null, first.next_cursor, second.next_cursor, first.next_cursor]);
});
