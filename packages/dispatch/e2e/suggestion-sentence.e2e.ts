/** @stack real the sentence an accept changes is read from the live document, which a second writer
 *  rewrites while the reader looks at it, and the accept edits that document */
import AxeBuilder from "@axe-core/playwright";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import type { Comment } from "../web/src/api/types";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { createComment, createIssue, createProject, editArtifact, getArtifactText } from "./api";
import { type DocumentTransport, documentTransport, marginCard, setSheet } from "./editor";
import { gotoIssue, issuePage } from "./issue-page";
import { nodeRow } from "./issue-page-g";
import { focusedRowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";

const ACCEPT = { name: "Accept suggestion" } as const;
const REJECT = { name: "Reject suggestion" } as const;
const NEXT = "The boats wait outside.";

interface Seed {
  readonly artifact: string;
  readonly key: string;
  readonly suggestion: Comment;
}

async function seedSuggestion(): Promise<Seed> {
  await createProject({ key: "SUGG", name: "Suggestions" });
  const issue = await createIssue({
    project: "SUGG",
    spec: `:::requirement{#r-port}\nThe port closes early on Fridays. ${NEXT}\n:::\n`,
    title: "The port's hours",
  });
  const suggestion = await createComment(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "early" },
      body: "Say when.",
      suggestion: { replace_with: "at noon" },
    },
    { login: "bob" }
  );
  return { artifact: issue.primary_artifact_id, key: issue.key, suggestion };
}

interface Place {
  readonly name: string;
  readonly open: (page: Page, seed: Seed) => Promise<Locator>;
  readonly still: readonly string[];
}

const PLACES: readonly Place[] = [
  {
    name: "the card beside the document",
    open: async (page, { key, suggestion }) => {
      await page.goto(buildIssuePath({ key, kind: "spec" }));
      const phone = (page.viewportSize()?.width ?? 0) < 600;
      await setSheet(page, phone ? "iphone" : "chromium", true);
      return marginCard(page, suggestion.id);
    },
    still: ["Reject suggestion"],
  },
  {
    name: "the Threads tab",
    open: async (page, { key, suggestion }) => {
      await page.goto(
        `${buildIssuePath({ key, kind: "threads", record: suggestion.id })}?threads=1`
      );
      return page.locator(`[data-inbox-thread-turn="${suggestion.id}"]`);
    },
    still: ["Pin", "Reject suggestion"],
  },
];

for (const { name, open, still } of PLACES) {
  // SLOW(>=2s): the document opens, a second writer changes it, and the accept changes it again.
  test(`${name} shows the sentence an accept changes with its words marked, follows a rewrite of it, and Accept changes exactly that sentence`, async ({
    page,
  }) => {
    const seed = await seedSuggestion();
    const place = await open(page, seed);
    const accept = place.getByRole("button", ACCEPT);
    await expect(accept).toHaveAccessibleDescription(
      "The port closes removed early added at noon on Fridays."
    );
    await expect(place.locator("del")).toHaveText("early");
    await expect(place.locator("ins")).toHaveText("at noon");
    await expect(place).not.toContainText(NEXT);
    await expect(place.getByRole("link", { name: "Open in document" })).toHaveCount(0);
    const scan = await new AxeBuilder({ page })
      .include(
        name === "the Threads tab"
          ? `[data-inbox-thread-turn="${seed.suggestion.id}"]`
          : `[data-margin-item="${seed.suggestion.id}"]`
      )
      .analyze();
    expect(scan.violations).toEqual([]);

    await editArtifact(
      seed.artifact,
      { ops: [{ find: "on Fridays", op: "replace", with: "on the last day of each month" }] },
      { login: "bob" }
    );
    await expect(accept).toHaveAccessibleDescription(
      "The port closes removed early added at noon on the last day of each month."
    );
    await accept.click();
    await expect(accept).toHaveCount(0);
    await expect
      .poll(async () => (await getArtifactText(seed.artifact)).markdown)
      .toContain(`The port closes at noon on the last day of each month. ${NEXT}`);
  });

  for (const [width, height] of [
    [1440, 900],
    [390, 844],
  ] as const) {
    // SLOW(>=2s): the document opens, loses its connection, and connects again.
    test(`${name} offers no Accept while the document's connection is lost, and its return moves nothing at ${width} px`, async ({
      page,
    }) => {
      const seed = await seedSuggestion();
      await page.setViewportSize({ height, width });
      const transport: DocumentTransport = await documentTransport(page);
      await page.clock.install();
      const place = await open(page, seed);
      const accept = place.getByRole("button", ACCEPT);
      const boxes = () =>
        Promise.all(
          still.map((button) =>
            place.getByRole("button", { exact: true, name: button }).boundingBox()
          )
        );
      await expect(accept).toBeVisible();
      const offered = await boxes();

      await page.clock.pauseAt(Date.now() + 1_000);
      await transport.sever();
      await expect(accept).toHaveCount(0);
      expect(await boxes(), "without Accept").toEqual(offered);

      await page.clock.fastForward(RECONNECT_SPREAD_MS);
      await page.clock.resume();
      await expect(accept).toBeVisible();
      expect(await boxes(), "once Accept is back").toEqual(offered);
    });
  }
}

const ELSEWHERE: readonly {
  readonly name: string;
  readonly newer?: true;
  readonly open: (page: Page, seed: Seed) => Promise<Locator>;
}[] = [
  {
    name: "a card in the Conversation",
    open: async (page, { key, suggestion }) => {
      await page.goto(buildIssuePath({ key, kind: "conversation" }));
      return page.locator(`[data-turn="comment:${suggestion.id}"]`);
    },
  },
  {
    name: "a card in the Comments column beside the Conversation",
    open: async (page, { key, suggestion }) => {
      await page.goto(buildIssuePath({ key, kind: "conversation" }));
      const margin = page.getByRole("complementary", { name: "Review margin" });
      await margin.getByRole("tab", { name: "Comments" }).click();
      return margin.locator(`[data-margin-item="${suggestion.id}"]`);
    },
  },
  {
    name: "a card beside a row of the newer page",
    newer: true,
    open: async (page, { key, suggestion }) => {
      await gotoIssue(page, `/issues/${key}/comments/${suggestion.id}`);
      return nodeRow(page, "spec#b-r-port").locator(
        `[data-text-margin] [data-margin-item="${suggestion.id}"]`
      );
    },
  },
  {
    name: "the Details of the newer page",
    newer: true,
    open: async (page, { key, suggestion }) => {
      await gotoIssue(page, presetPath(key, "conversation"));
      return focusedRowFacts(page, suggestion.id);
    },
  },
];

for (const { name, newer, open } of ELSEWHERE) {
  // SLOW(>=2s): a page with no document opens, and its link then opens the document.
  test(`${name} offers Reject and no Accept, and its link leads to the sentence`, async ({
    page,
  }) => {
    const seed = await seedSuggestion();
    await page.setViewportSize({ height: 900, width: 1770 });
    if (newer === true) await withIssuePage(page.context(), "alice");
    const place = await open(page, seed);
    await expect(place.getByRole("button", { name: /^Reject/ })).toBeVisible();
    await expect(place.getByRole("button", { name: /^Accept/ })).toHaveCount(0);

    await place.getByRole("link", { name: "Open in document" }).click();
    await expect(issuePage(page)).toHaveCount(0);
    await expect(
      marginCard(page, seed.suggestion.id).getByRole("button", ACCEPT)
    ).toHaveAccessibleDescription("The port closes removed early added at noon on Fridays.");
    await expect(marginCard(page, seed.suggestion.id).getByRole("button", REJECT)).toBeVisible();
  });
}
