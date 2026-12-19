import { documentEditor } from "./editor";
import { expect, type Locator, type Page } from "./test";

// The seeded rows' documents, orders and held reads (`block-places.e2e.ts`), and how a report's
// places are compared with a full read.

/** How many frames pass with no report before the reports are taken as done. */
const QUIET_FRAMES = 10;

/** Each place of a report, by id: its position in the document and its top below the editor. */
type Places = Record<string, { pos: number; top: number }>;

/** The seeds of the seeded comparison rows: a fixed list, so a failing order runs again as it was. */
const SEEDS = [11, 23, 37] as const;

/** The two widths the large-document cost row measures. */
const WIDTHS = [
  { label: "1440x900", viewport: { height: 900, width: 1440 } },
  { label: "390x844", viewport: { height: 844, width: 390 } },
] as const;

/** The agent whose edits insert a block, as `dispatch doc-edit` does. */
const AGENT = { actor: { id: "e2e-placements", kind: "session" as const }, as: "agent" as const };

/** `items` in an order drawn from `seed` (mulberry32), the same order for the same seed. */
function seededOrder<T>(items: readonly T[], seed: number): T[] {
  let state = seed >>> 0;
  const next = () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  const order = [...items];
  for (let index = order.length - 1; index > 0; index -= 1) {
    const other = Math.floor(next() * (index + 1));
    [order[index], order[other]] = [order[other], order[index]];
  }
  return order;
}

/** A picture whose answer the page waits for until `release`: an SVG of a fixed size, so its load
 *  grows its block with no edit. */
async function heldPicture(page: Page, issueKey: string, slug: string) {
  const { promise, resolve } = Promise.withResolvers<void>();
  await page.route(`**/api/v1/issues/${issueKey}/artifacts/${slug}/versions/1*`, async (route) => {
    await promise;
    await route.fulfill({
      body: '<svg xmlns="http://www.w3.org/2000/svg" width="160" height="72"><rect width="160" height="72" fill="#888"/></svg>',
      contentType: "image/svg+xml",
      status: 200,
    });
  });
  return { release: resolve };
}

/** The issue's asks, from which the page draws each decision's answer card (`GET
 *  /api/v1/issues/<key>/asks`, `ownerAsksQueryOptions`), held until `release` and then handed on
 *  `QUIET_FRAMES + 1` frames later: after the page's reports went quiet, so the cards draw while
 *  the row settles the editor's box. A request the page makes after `release` goes on at once.
 *  `requested` counts the reads held. `drawn` waits until the page has what the release set off:
 *  each held read answered, the answer card of each of `decisions`, and each card's own read of
 *  its ask (`/api/v1/asks/<id>`, by the id the card carries in `data-ask-card`). A card reads its
 *  ask alone (`GET /api/v1/asks/<id>`) or as one member of the page's read of several records
 *  (`GET /api/v1/reference-reads?read=/api/v1/asks/<id>`, `ReadTogether`), so both count. */
async function heldAsks(page: Page, issueKey: string) {
  const { promise, resolve } = Promise.withResolvers<void>();
  let requested = 0;
  let answered = 0;
  let released = false;
  const askReads = new Set<string>();
  page.on("response", (response) => {
    if (!released) return;
    const url = new URL(response.url());
    const reads =
      url.pathname === "/api/v1/reference-reads" ? url.searchParams.getAll("read") : [url.pathname];
    for (const read of reads) if (/^\/api\/v1\/asks\/[^/]+$/.test(read)) askReads.add(read);
  });
  await page.route(
    (url) => url.pathname === `/api/v1/issues/${issueKey}/asks`,
    async (route) => {
      if (released || route.request().method() !== "GET") {
        await route.continue();
        return;
      }
      requested += 1;
      await promise;
      await page.evaluate(async (frames) => {
        for (let frame = 0; frame < frames; frame += 1) {
          const { promise, resolve } = Promise.withResolvers<void>();
          requestAnimationFrame(() => setTimeout(resolve, 0));
          await promise;
        }
      }, QUIET_FRAMES + 1);
      await route.continue();
      await route.request().response();
      answered += 1;
    }
  );
  return {
    release: () => {
      released = true;
      resolve();
    },
    requested: () => requested,
    drawn: async (decisions: readonly Locator[]) => {
      await expect
        .poll(() => answered, { message: "every held read of the asks was answered" })
        .toBe(requested);
      for (const decision of decisions) {
        const card = decision.locator("[data-ask-card]");
        await expect(card, "the decision's answer card").toBeVisible();
        // The card was visible a line earlier and carries its ask's id from its first draw.
        const id = await card.getAttribute("data-ask-card");
        if (id === null) throw new Error("the answer card carries no ask id");
        await expect
          .poll(() => askReads.has(`/api/v1/asks/${id}`), { message: `card ${id} read its ask` })
          .toBe(true);
      }
    },
  };
}

/** How many places a full read after an event has that differ from the one before it: a place
 *  added, removed, or with another top. */
function movedPlaces(
  before: { blocks: Places; marks: Places },
  after: { blocks: Places; marks: Places }
): number {
  let moved = 0;
  for (const kind of ["blocks", "marks"] as const) {
    const ids = new Set([...Object.keys(before[kind]), ...Object.keys(after[kind])]);
    for (const id of ids) {
      const from = before[kind][id];
      const to = after[kind][id];
      if (from === undefined || to === undefined || Math.abs(from.top - to.top) > 0.5) moved += 1;
    }
  }
  return moved;
}

/** Two open decisions with the same options, a comment's words between them and one below:
 *  the caret moving from one into the other hides one option list and shows the other, which
 *  moves the words between them and leaves the root's height as it was. */
const DECISIONS = [
  ':::ask{#first urgency="med" multiple="false" state="open"}\nFirst question?\n\n- Yes\n- No\n:::',
  "Between the decisions",
  ':::ask{#second urgency="med" multiple="false" state="open"}\nSecond question?\n\n- Yes\n- No\n:::',
  "Below the decisions",
];

/** The face the font document's row adds, served under a file name of the row's own so that no
 *  other request of the page is held. Its ascent and descent overrides give it a taller box than
 *  the editor's own stack: a line's height is the line-height and stays, while a mark's box is its
 *  font's ascent and descent, so the swap moves each mark's top by a few pixels and leaves every
 *  block's box as it was. */
const ROW_FACE = "Placements Row Face";
const ROW_FACE_FILE = "placements-row-face.woff2";
const INTER = new URL("../web/src/fonts/inter/InterVariable-subset.woff2", import.meta.url);

/** Puts the row's face in front of the editor's own stack. The page requests the face's file at
 *  once, and until it arrives the text draws in the stack it had, so adding the face moves nothing. */
async function addRowFace(page: Page): Promise<void> {
  const stack = await documentEditor(page).evaluate(
    (editor) => getComputedStyle(editor).fontFamily
  );
  await page.addStyleTag({
    content: `@font-face { font-family: "${ROW_FACE}"; src: url("/${ROW_FACE_FILE}") format("woff2"); font-display: swap; ascent-override: 150%; descent-override: 50%; }
[role="textbox"][aria-label="Document editor"] { font-family: "${ROW_FACE}", ${stack}; }`,
  });
}

/** The documents of the seeded rows. Each `short` one stays at the editor's 24rem minimum height
 *  through all its events, so none of them resizes the root; `decisions` and `long` are taller.
 *  `last` is the text `openSpec` waits for. */
const DOCUMENTS = {
  "fold and edits": {
    blocks: [
      "## Folded",
      "Hidden one",
      "## Rest",
      "Local words",
      "Join me",
      "##Heading-to-be words",
      "Target words",
    ],
    last: "Target words",
    quotes: ["Target words"],
    short: true,
  },
  picture: {
    blocks: ["Target words", "Below the picture"],
    last: "Below the picture",
    quotes: ["Target words", "Below the picture"],
    short: true,
  },
  "inserted picture": {
    blocks: ["Peer anchor words", "Target words"],
    last: "Target words",
    quotes: ["Target words"],
    short: true,
  },
  decisions: {
    blocks: ["Intro words", ...DECISIONS],
    last: "Below the decisions",
    quotes: ["Between the decisions", "Below the decisions"],
    short: false,
  },
  // The row adds a face after the first report and holds its file: until the file arrives the
  // editor's text keeps its own stack (`font-display: swap`), and then it swaps into the face.
  font: {
    blocks: ["Target words", "Below words"],
    last: "Below words",
    quotes: ["Target words", "Below words"],
    short: true,
  },
  long: {
    blocks: [
      "```mermaid\ngraph LR\n  A --> B\n```",
      "Local words",
      "Join me",
      "Peer anchor words",
      "##Heading-to-be words",
      "Target words",
      ...DECISIONS,
      ...Array.from({ length: 30 }, (_, index) => `Filler paragraph ${index + 1}.`),
      "## Folded",
      "Hidden one",
      "## Rest",
      "Rest words",
    ],
    last: "Rest words",
    quotes: ["Target words", "Between the decisions", "Below the decisions"],
    short: false,
  },
} as const;

/** The places of a report that differ from a full read: a place missing from one of them, or
 *  with another position, or a top more than half a pixel away. Marks come first. */
function differences(
  reported: { blocks: Places; marks: Places },
  read: { blocks: Places; marks: Places }
): string[] {
  const found: string[] = [];
  for (const kind of ["marks", "blocks"] as const) {
    const ids = new Set([...Object.keys(reported[kind]), ...Object.keys(read[kind])]);
    for (const id of ids) {
      const given = reported[kind][id];
      const fresh = read[kind][id];
      if (given === undefined || fresh === undefined) {
        found.push(`${kind} ${id} ${given === undefined ? "missing" : "extra"}`);
      } else if (given.pos !== fresh.pos || Math.abs(given.top - fresh.top) > 0.5) {
        found.push(
          `${kind} ${id} at ${given.pos}, top ${given.top}, read ${fresh.pos}, top ${fresh.top}`
        );
      }
    }
  }
  return found;
}

export type { Places };
export {
  AGENT,
  addRowFace,
  DOCUMENTS,
  differences,
  heldAsks,
  heldPicture,
  INTER,
  movedPlaces,
  QUIET_FRAMES,
  ROW_FACE,
  ROW_FACE_FILE,
  SEEDS,
  seededOrder,
  WIDTHS,
};
