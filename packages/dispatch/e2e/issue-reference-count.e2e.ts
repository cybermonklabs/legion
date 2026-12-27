/** @stack real which numbers of links the server puts in each answer of an issue page's load, and
 *  the links it lists for the press that asks for them */

import { createAsk, createComment, createIssue, createProject } from "./api";
import { openIssueDetails } from "./issue-details";
import { openDetails, phase } from "./issue-page";
import { expect, type Locator, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

interface Seeded {
  readonly ask: string;
  readonly cited: string;
  readonly fresh: string;
}

async function seedIssues(): Promise<Seeded> {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "Target issue" });
  const citing = await createIssue({ project: "CORE", title: "Source issue" });
  const fresh = await createIssue({ project: "CORE", title: "Fresh start" });
  const ask = await createAsk(cited.key, { question: "Does the cited issue ship?" });
  await createComment(citing.key, {
    body: `Waits on dispatch://${cited.key} and dispatch://${cited.key}/ask/${ask.id}.`,
  });
  await createComment(cited.key, { body: `This comment cites its own dispatch://${cited.key}.` });
  return { ask: ask.id, cited: cited.key, fresh: fresh.key };
}

function asksForTheCount(path: string): boolean {
  const { pathname, searchParams } = new URL(path, "http://dispatch");
  const version = /^\/api\/(v\d+)\/issues\/[^/]+$/.exec(pathname)?.[1];
  if (version === undefined) return false;
  return version === "v1"
    ? searchParams.get("referenced_by_count") !== "none"
    : searchParams.getAll("include").join(",").split(",").includes("referenced_by_count");
}

interface LinkCount {
  readonly count: number;
  readonly of: string | null;
}

/** Every number of links an answer holds, with the id of what it counts for. A question and a
 *  document stand under an id of their own; an issue, and a count of an issue's links, do not. */
function linkCounts(value: unknown): LinkCount[] {
  if (Array.isArray(value)) return value.flatMap(linkCounts);
  if (typeof value !== "object" || value === null) return [];
  const count: unknown = Reflect.get(value, "referenced_by_count");
  const id: unknown = Reflect.get(value, "id");
  return [
    ...(typeof count === "number" ? [{ count, of: typeof id === "string" ? id : null }] : []),
    ...Object.values(value).flatMap(linkCounts),
  ];
}

/** The numbers of links in every answer the page gets while `load` runs. Each answer is read on its
 *  way to the page: the browser can drop a body before the load has settled. */
async function linkCountsDuring(page: Page, load: () => Promise<void>): Promise<LinkCount[]> {
  const counts: LinkCount[] = [];
  await page.route(
    (url) => url.pathname.startsWith("/api/"),
    async (route) => {
      const response = await route.fetch();
      if (response.headers()["content-type"]?.includes("json")) {
        counts.push(...linkCounts(await response.json()));
      }
      await route.fulfill({ response });
    }
  );
  await load();
  await page.unrouteAll({ behavior: "wait" });
  return counts;
}

interface IssuePage {
  readonly loaded: Locator;
  readonly openProperties: (page: Page) => Promise<unknown>;
}

/** Loads the issue, reads every answer of the load, and presses Referenced by, which the page can
 *  draw anywhere, twice at one point: the second press closes the list, so the control has to stay
 *  under the pointer when it takes its number. Answers the numbers of links the load's answers
 *  hold. */
async function expectTheCountOnlyOnThePress(
  page: Page,
  { loaded, openProperties }: IssuePage,
  key: string,
  sources: readonly string[]
): Promise<LinkCount[]> {
  const traffic = watchApiRequests(page);
  const counts = await linkCountsDuring(page, async () => {
    await page.goto(`/issues/${key}`);
    await expectQueriesSettled(page, traffic, () => expect(loaded).toBeVisible());
  });
  expect(
    {
      issueCounts: counts.filter(({ of }) => of === null || of === key),
      readsThatCount: traffic.requests.map(({ path }) => path).filter(asksForTheCount),
    },
    `${key}'s load counts what links to the issue`
  ).toEqual({ issueCounts: [], readsThatCount: [] });

  await openProperties(page);
  const control = (name: string) => page.getByRole("button", { exact: true, name });
  await expect(control("Referenced by")).toHaveText("Referenced by");
  await control("Referenced by").scrollIntoViewIfNeeded();
  const box = await control("Referenced by").boundingBox();
  if (box === null) throw new Error(`${key}'s page draws no Referenced by`);
  const press = () => page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
  await press();
  const list = page.getByRole("region", { exact: true, name: "Referenced by" });
  const rows = list.locator(":scope > ul > li > ul > li");
  await expect(rows).toHaveCount(sources.length);
  for (const source of sources) await expect(rows.filter({ hasText: source })).toHaveCount(1);
  const counted = control(`Referenced by (${sources.length})`);
  await expect(counted).toHaveAttribute("aria-expanded", "true");
  await press();
  await expect(counted, "a second press at the same point left the list open").toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await expect(list).toHaveCount(0);
  return counts;
}

async function expectNoCountOnEitherLoad(
  page: Page,
  issuePage: IssuePage,
  { ask, cited, fresh }: Seeded,
  citedSources: readonly string[]
): Promise<void> {
  const counts = await expectTheCountOnlyOnThePress(page, issuePage, cited, citedSources);
  expect(counts, "no answer of the load holds the question's own number").toContainEqual({
    count: 1,
    of: ask,
  });
  await expectTheCountOnlyOnThePress(page, issuePage, fresh, [SPEC]);
}

const SPEC = "spec.md";
const CITING = "Waits on";
const OWN = "This comment cites its own";

// SLOW(>=2s): it seeds three issues, a question and two comments, then waits for two page loads.
test("today's issue page loads with no count of what links to the issue, and its Referenced by counts the list it opens", async ({
  page,
}) => {
  await expectNoCountOnEitherLoad(
    page,
    { loaded: page.getByTestId("issue-header"), openProperties: openIssueDetails },
    await seedIssues(),
    [SPEC, CITING, OWN]
  );
});

// SLOW(>=2s): it seeds three issues, a question and two comments, then waits for two page loads.
test("the new issue page loads with no count of what links to the issue, and its Referenced by counts the list it opens", async ({
  browser,
}) => {
  await phase(browser, seedIssues, (page, seeded) =>
    expectNoCountOnEitherLoad(
      page,
      { loaded: page.getByTestId("issue-column"), openProperties: openDetails },
      seeded,
      [SPEC, CITING]
    )
  );
});
