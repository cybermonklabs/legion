/** @stack real the server answers the issue, its approval request and the review that Approve
 *  sends, while the row holds the read of the parent's title unanswered */
import { ANSWER_LINES } from "../web/src/features/issue-page/page-words";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import { getArtifact, requestApproval } from "./api";
import { gotoIssue, phase } from "./issue-page";
import { openReview, seedHeader } from "./issue-page-p";
import { expect, type Page, type Route, test } from "./test";

const REVIEW_LIMIT_MS = 2_500;

interface ReviewWait {
  readonly approveAt?: number;
  readonly bothAt?: number;
  readonly loadingAt?: number;
  readonly titlesAt?: number;
  readonly titlesEndedAt?: number;
}

function isTitlesRead(url: URL, reference: string): boolean {
  return (
    url.pathname === "/api/v1/reference-targets" &&
    url.searchParams.getAll("ref").includes(reference)
  );
}

async function holdTitles(page: Page, reference: string): Promise<() => void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  await page.route(
    (url) => isTitlesRead(url, reference),
    async (route: Route) => {
      await promise;
      await route.fallback();
    }
  );
  return resolve;
}

async function watchReviewWait(page: Page, reference: string): Promise<() => Promise<ReviewWait>> {
  await page.addInitScript(
    ({ loading, parent }) => {
      const seen: Record<string, number> = {};
      const mark = (name: string) => {
        seen[name] ??= performance.now();
      };
      window.fetch = new Proxy(window.fetch, {
        apply(target, thisArg, args: Parameters<typeof fetch>) {
          const [input] = args;
          const address = input instanceof Request ? input.url : String(input);
          const url = new URL(address, window.location.href);
          const titles =
            url.pathname === "/api/v1/reference-targets" &&
            url.searchParams.getAll("ref").includes(parent);
          if (titles) mark("titlesAt");
          const answer: Promise<Response> = Reflect.apply(target, thisArg, args);
          if (titles) {
            answer.then(
              () => mark("titlesEndedAt"),
              () => mark("titlesEndedAt")
            );
          }
          return answer;
        },
      });
      const read = () => {
        const group = document.querySelector(
          "aside[data-details] section#issue-property-group-review"
        );
        const line = [...(group?.querySelectorAll('[role="status"]') ?? [])].find(
          (each) =>
            each.textContent === loading && each.checkVisibility({ visibilityProperty: true })
        );
        const approve = [...(group?.querySelectorAll("button") ?? [])].find((button) =>
          /^Approve\b/u.test((button.textContent ?? "").trim())
        );
        const active =
          approve?.checkVisibility({ opacityProperty: true, visibilityProperty: true }) === true &&
          approve.closest("[inert], [aria-hidden='true']") === null &&
          !approve.disabled &&
          approve.getAttribute("aria-disabled") !== "true";
        if (line !== undefined) mark("loadingAt");
        if (active) mark("approveAt");
        if (active && line !== undefined) mark("bothAt");
      };
      new MutationObserver(read).observe(document, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
      const everyFrame = () => {
        read();
        requestAnimationFrame(everyFrame);
      };
      requestAnimationFrame(everyFrame);
      Reflect.set(window, "__reviewWait", seen);
    },
    { loading: ANSWER_LINES.loading_review, parent: reference }
  );
  return () =>
    page.evaluate(() => ({ ...(Reflect.get(window, "__reviewWait") as Record<string, number>) }));
}

// SLOW(>=2s): one load whose Review waits out its 2.5 s bound while the parent's title is held.
test("with the parent's title held, a loading line stands in Review's place, and Approve is drawn and takes a press within 2.5 s of the title's read", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    const parent = buildDispatchReference({ key: seeded.parentKey, kind: "issue" });
    const release = await holdTitles(page, parent);
    const reading = await watchReviewWait(page, parent);
    try {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      const review = await openReview(page);
      const approve = review.getByRole("button", { exact: true, name: "Approve" });
      await expect(approve, "Review drew no Approve while the parent's title was held").toBeEnabled(
        {
          timeout: 10_000,
        }
      );

      const wait = await reading();
      expect(wait.titlesAt, "Details read no title of the parent").toBeDefined();
      expect(
        wait.titlesEndedAt,
        "the parent's title was answered, so the row held no read"
      ).toBeUndefined();
      expect(
        wait.loadingAt,
        "no loading line stood in Review's place while the title was out"
      ).toBeDefined();
      expect(wait.bothAt, "the loading line stood beside a drawn Approve").toBeUndefined();
      expect(
        (wait.loadingAt ?? Number.POSITIVE_INFINITY) <=
          (wait.approveAt ?? Number.NEGATIVE_INFINITY),
        "Approve was drawn before the loading line"
      ).toBe(true);
      expect(
        (wait.approveAt ?? Number.POSITIVE_INFINITY) - (wait.titlesAt ?? 0),
        "Approve was drawn later than 2.5 s after the title's read started"
      ).toBeLessThanOrEqual(REVIEW_LIMIT_MS);

      await approve.click();
      await expect
        .poll(async () => (await getArtifact(seeded.specArtifactId)).approval?.state, {
          message: "Approve, drawn while the title was held, recorded no approval",
        })
        .toBe("approved");
    } finally {
      release();
    }
  });
});
