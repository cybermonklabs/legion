/** @stack real a row that grows after it is drawn, by the longer words of a later read or by a
 *  picture that loads late, where it stands above the window, moves no row the reader sees in the
 *  Conversation tree, at 1440 px and on a phone: a row wholly above the window, and the top of a
 *  row taller than the window whose end the reader reads */

import { createComment, createIssue, createProject, editComment, uploadIssueFile } from "./api";
import { versionPath } from "./file-kinds";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";

declare global {
  interface Window {
    treePlaces?: (number | null)[];
  }
}

const LONG =
  "A reader that holds a lease reads the log in the order it was written, and a reader whose lease ran out reads nothing until it takes a new one; the store refuses a read without a lease, and says which lease it wanted.";

const LONGER = `${LONG} ${LONG} ${LONG}`;

const SHORT = "A short first word from Bob.";

const PARAGRAPHS = Array.from({ length: 30 }, (_, at) => `Paragraph ${at + 1}: ${LONG}`).join(
  "\n\n"
);

const PICTURE =
  '<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360" viewBox="0 0 640 360"><rect width="640" height="360" fill="#3a7d5c"/></svg>';

const POSTS_ABOVE = 4;
const POSTS_BELOW = 40;

type GrownTree = { readonly grown: string; readonly key: string; readonly last: string };

async function seedTree(
  project: string,
  grownWords: (key: string) => Promise<string>
): Promise<GrownTree> {
  await createProject({ key: project, name: "Rows that grow above" });
  const key = (await createIssue({ project, title: "A reader below a row that grows" })).key;
  const under = `dispatch://${key}`;
  for (let at = 0; at < POSTS_ABOVE; at += 1) {
    await createComment(key, { body: `A post above, the ${at + 1} of them.`, under });
  }
  const grown = (await createComment(key, { body: await grownWords(key), under }, { login: "bob" }))
    .id;
  let last = "";
  for (let at = 0; at < POSTS_BELOW; at += 1) {
    const body = at % 2 === 1 ? LONG : `A post of the tree, the ${at + 1} of them.`;
    last = (await createComment(key, { body, under }, { login: at % 3 === 0 ? "bob" : "alice" }))
      .id;
  }
  return { grown, key, last };
}

async function widthOf(page: Page, testInfo: TestInfo): Promise<string> {
  if (testInfo.project.name !== "iphone") await page.setViewportSize({ height: 900, width: 1440 });
  return `${page.viewportSize()?.width ?? 0} px`;
}

function rowOf(page: Page, row: string): Locator {
  return page.locator(`[data-tree-row="${row}"]`);
}

async function placeTheReader(page: Page, grown: string, tall: boolean): Promise<string> {
  const reader = await page.evaluate(
    ({ grownRow, windows }) => {
      const above = document
        .querySelector(`[data-tree-row="${grownRow}"]`)
        ?.getBoundingClientRect();
      if (above === undefined) return null;
      const rows = [...document.querySelectorAll<HTMLElement>('[role="treeitem"][data-tree-row]')];
      const from = above.bottom + windows * window.innerHeight;
      return (
        rows
          .find((row) => row.getBoundingClientRect().top >= from)
          ?.getAttribute("data-tree-row") ?? null
      );
    },
    { grownRow: grown, windows: tall ? 0 : 1 }
  );
  expect(reader, "a row stands below the row that grows").not.toBeNull();
  const row = reader ?? "";
  for (const _pass of [1, 2]) {
    await rowOf(page, row).evaluate((element) => element.scrollIntoView({ block: "center" }));
    await page.waitForTimeout(600);
  }
  return row;
}

async function topsInView(page: Page, grown: string): Promise<ReadonlyMap<string, number>> {
  const tops = await page.evaluate(
    (grownRow) =>
      [...document.querySelectorAll<HTMLElement>('[role="treeitem"][data-tree-row]')].flatMap(
        (row) => {
          const box = row.getBoundingClientRect();
          const id = row.getAttribute("data-tree-row") ?? "";
          const seen = box.bottom > 0 && box.top < window.innerHeight;
          return seen && id !== grownRow ? [[id, box.top]] : [];
        }
      ),
    grown
  );
  return new Map(tops as [string, number][]);
}

async function topsNow(page: Page, rows: readonly string[]): Promise<readonly (number | null)[]> {
  return page.evaluate((ids) => {
    const drawn = new Map(
      [...document.querySelectorAll<HTMLElement>('[role="treeitem"][data-tree-row]')].map((row) => [
        row.getAttribute("data-tree-row") ?? "",
        row.getBoundingClientRect().top,
      ])
    );
    return ids.map((id) => drawn.get(id) ?? null);
  }, rows);
}

function tenths(size: number): number {
  return Math.round(size * 10) / 10;
}

type Before = {
  readonly height: number;
  readonly part: number;
  readonly reader: number;
  readonly reach: number;
  readonly tops: ReadonlyMap<string, number>;
  readonly view: number;
};

type Growth = {
  readonly grown: Locator;
  readonly label: string;
  readonly part: Locator;
  readonly reader: string;
  readonly row: string;
  readonly tall: boolean;
};

async function readBefore(page: Page, growth: Growth): Promise<Before> {
  const { height, reach } = await growth.grown.evaluate((row) => {
    const box = row.getBoundingClientRect();
    return { height: box.height, reach: box.bottom };
  });
  const part = await growth.part.evaluate((element) => element.getBoundingClientRect().bottom);
  const view = page.viewportSize()?.height ?? 0;
  const tops = await topsInView(page, growth.row);
  const top = tops.get(growth.reader);
  expect(top, `${growth.label}: the row the reader reads stands in the window`).toBeDefined();
  await page.evaluate((selector) => {
    const places: (number | null)[] = [];
    window.treePlaces = places;
    const list = document.querySelector('[role="tree"]');
    if (list === null) return;
    new ResizeObserver(() => {
      places.push(document.querySelector(selector)?.getBoundingClientRect().top ?? null);
    }).observe(list);
  }, `[data-tree-row="${growth.reader}"]`);
  return { height, part, reach, reader: top ?? Number.NaN, tops, view };
}

async function expectNothingMoved(page: Page, growth: Growth, before: Before): Promise<void> {
  const { label } = growth;
  expect(
    before.part,
    `${label}: what grows stands more than a quarter of a window above the window`
  ).toBeLessThan(-before.view / 4);
  if (growth.tall) {
    expect(before.reach, `${label}: the row that grows reaches into the window`).toBeGreaterThan(0);
  }
  const grewBy = tenths(
    (await growth.grown.evaluate((row) => row.getBoundingClientRect().height)) - before.height
  );
  expect(grewBy, `${label}: the row that grows grew`).toBeGreaterThan(40);
  const places = await page.evaluate(() => window.treePlaces ?? []);
  const now = await rowOf(page, growth.reader).evaluate((row) => row.getBoundingClientRect().top);
  const moved = tenths(now - before.reader);
  expect(
    Math.abs(moved),
    `${label}: the row the reader reads moved by ${moved} px when the row above grew by ${grewBy} px`
  ).toBeLessThan(1);
  expect(
    places.length,
    `${label}: the tree's list was read after its own keepers, in the frame it grew`
  ).toBeGreaterThan(1);
  expect(
    places.flatMap((place, at) =>
      place === null
        ? [`read ${at}: the row is not drawn`]
        : Math.abs(place - before.reader) >= 1
          ? [`read ${at}: ${tenths(place - before.reader)} px`]
          : []
    ),
    `${label}: the row the reader reads, in each frame the tree's list changed size, after the tree's own keepers`
  ).toEqual([]);
  const ids = [...before.tops.keys()];
  const after = await topsNow(page, ids);
  const others = ids.flatMap((id, at) => {
    const top = after[at] ?? null;
    if (top === null) return [`${id} is gone`];
    const by = tenths(top - (before.tops.get(id) ?? Number.NaN));
    return Math.abs(by) >= 1 ? [`${id} by ${by} px`] : [];
  });
  expect(others, `${label}: the rows in the window moved`).toEqual([]);
}

async function longerWords(page: Page, testInfo: TestInfo, project: string, tall: boolean) {
  const width = await widthOf(page, testInfo);
  const label = `${width}, ${tall ? "the top of a row taller than the window" : "a row above the window"}, longer words by a later read`;
  const tree = await seedTree(project, async () => (tall ? `${SHORT}\n\n${PARAGRAPHS}` : SHORT));
  await page.goto(`/issues/${tree.key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${tree.last}`)).toBeAttached();
  const row = `comment/${tree.grown}`;
  const grown = rowOf(page, row);
  const reader = await placeTheReader(page, row, tall);
  const growth = {
    grown,
    label,
    part: grown.getByText(SHORT, { exact: false }).last(),
    reader,
    row,
    tall,
  };

  let asked = false;
  const answer = Promise.withResolvers<void>();
  await page.route(
    (url) => url.pathname === `/api/v2/issues/${tree.key}/tree`,
    async (route) => {
      if (route.request().method() === "GET") {
        asked = true;
        await answer.promise;
      }
      await route.fallback();
    }
  );
  await editComment(
    tree.grown,
    { body: tall ? `${LONGER}\n\n${PARAGRAPHS}` : LONGER },
    { login: "bob" }
  );
  await expect.poll(() => asked, { message: `${label}: the tree is read again` }).toBe(true);
  const before = await readBefore(page, growth);
  answer.resolve();
  await expect(grown).toContainText(LONG.slice(0, 60));
  await expect(grown).not.toContainText(SHORT);
  await page.waitForTimeout(800);
  await expectNothingMoved(page, growth, before);
}

async function latePicture(page: Page, testInfo: TestInfo, project: string, tall: boolean) {
  const width = await widthOf(page, testInfo);
  const label = `${width}, ${tall ? "the top of a row taller than the window" : "a row above the window"}, a picture that loads late`;
  let src = "";
  const tree = await seedTree(project, async (key) => {
    const { artifact } = await uploadIssueFile(
      key,
      {
        bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
        contentType: "image/png",
        name: "layout.png",
      },
      "bob"
    );
    src = versionPath(artifact);
    const picture = `The layout Bob drew:\n\n![The layout](dispatch://${key}/artifact/${artifact.slug}@v1)`;
    return tall ? `${picture}\n\n${PARAGRAPHS}` : picture;
  });

  let asked = false;
  const answer = Promise.withResolvers<void>();
  await page.route(
    (url) => url.pathname === src,
    async (route) => {
      asked = true;
      await answer.promise;
      await route.fulfill({ body: PICTURE, contentType: "image/svg+xml" });
    }
  );
  await page.goto(`/issues/${tree.key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${tree.last}`)).toBeAttached();
  const row = `comment/${tree.grown}`;
  const grown = rowOf(page, row);
  const picture = grown.getByRole("img", { name: "The layout" });
  await grown.evaluate((element) => element.scrollIntoView({ block: "start" }));
  await expect(picture).toBeAttached();
  await expect.poll(() => asked, { message: `${label}: the picture is asked for` }).toBe(true);
  const reader = await placeTheReader(page, row, tall);
  await expect(picture, `${label}: the picture is still drawn above the window`).toBeAttached();
  const growth = { grown, label, part: picture, reader, row, tall };
  const before = await readBefore(page, growth);
  answer.resolve();
  await expect
    .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth), {
      message: `${label}: the picture loaded`,
    })
    .toBeGreaterThan(0);
  await page.waitForTimeout(800);
  await expectNothingMoved(page, growth, before);
}

// SLOW(>=2s): a tree of 45 posts, a page load, and an edit of a post above the window read again.
test("a row above the window that a later read gives longer words moves no row the reader sees @phone", async ({
  page,
}, testInfo) => {
  await longerWords(page, testInfo, "LONGER", false);
});

// SLOW(>=2s): a tree of 45 posts, an uploaded picture, a page load, and the picture's late answer.
test("a picture that loads late in a row above the window moves no row the reader sees @phone", async ({
  page,
}, testInfo) => {
  await latePicture(page, testInfo, "PICTURE", false);
});

// SLOW(>=2s): a tree of 45 posts, one taller than the window, a page load, and an edit read again.
test("the top of a row taller than the window that a later read gives longer words above the window moves no row the reader sees @phone", async ({
  page,
}, testInfo) => {
  await longerWords(page, testInfo, "TALLWORDS", true);
});

// SLOW(>=2s): a tree of 45 posts, one taller than the window, a page load, and a late picture.
test("a picture that loads late at the top of a row taller than the window, above the window, moves no row the reader sees @phone", async ({
  page,
}, testInfo) => {
  await latePicture(page, testInfo, "TALLPIC", true);
});
