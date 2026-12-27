/** @stack real each row reads what a page says of an unsubscribe while the server holds it as a
 *  request, and after the agent's program reports it on its own route */
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts";

import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { type FakeSession, getUnsubscribeCalls, setInterests, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  dashboardOrigin,
} from "./api";
import { openAskRecipients } from "./ask-card";
import { type EarlierRelease, earlierRelease, earlierReleaseTimeout } from "./earlier-release";
import { entryChunkOf, webDistOf } from "./harness-processes";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { historyEntries } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { answerTo, pendingWrites, replayed } from "./keyed-writes";
import { routeLegacyDist } from "./legacy-web-dist";
import { stopTrying } from "./pick-writes";
import { expect, type Locator, type Page, test } from "./test";
import { loadsDocument } from "./traffic";
import {
  openUnsubscribeRequests,
  plantOlderBuildRemoval,
  reportUnsubscribeRequest,
  requestElsewhere,
  type SubscriptionOwner,
  subscriberPath,
  subscriptionEvents,
} from "./unsubscribe-requests";
import { withAlice } from "./users";

const WORKER: FakeSession = { session_id: "e2e-removal-worker", title: "Worker (e2e)" };
const ASKER: FakeSession = { session_id: "e2e-removal-asker", title: "Asker (e2e)" };

const REQUESTED = "Unsubscribe requested";
const REQUESTED_LINE = "Unsubscribe requested for Worker (e2e)";
const REPORTED_LINE = "Unsubscribed Worker (e2e)";
const NOTE =
  "Unsubscribe requested: the agent's program has not confirmed it yet. If this stays, restart the agent with an up-to-date plugin. A plugin that can confirm requests acts on yours when it starts. If it still stays, ask the agent. If the agent never comes back, you need do nothing.";
const LOST = "Your unsubscribe request may have been saved.";
const SAME_KEY =
  "Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice.";
const NEW_REQUEST = "A Retry makes a new request, which also ends a subscription made since.";
const UNSUBSCRIBED = /unsubscribed/iu;

const WHAT_A_REQUEST_DOES =
  "The agent's program ends the subscription when it gets your request, and tells the agent. A request also ends a subscription the agent makes later, however much later. You cannot take a request back.";

interface Subscription {
  readonly askId?: string;
  readonly at: string;
  readonly owner: SubscriptionOwner;
  readonly topic: string;
}

interface QuestionSubscription extends Subscription {
  readonly askId: string;
  readonly owner: Extract<SubscriptionOwner, { kind: "issue" }>;
}

interface View {
  readonly list: Locator;
  readonly records?: Locator;
}

interface Place {
  readonly from: string;
  readonly name: string;
  readonly open: (page: Page, seeded: Subscription) => Promise<View>;
  readonly saved: string;
  readonly seed: () => Promise<Subscription>;
}

async function subscribeWorker(topic: string): Promise<void> {
  await setLiveSessions([WORKER, ASKER]);
  await setInterests([{ session_id: WORKER.session_id, topics: [topic] }]);
}

async function seedIssue(): Promise<Subscription> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Who follows this issue" });
  const topic = `notifications.dispatch.issue.${key}.>`;
  await subscribeWorker(topic);
  return { at: `/issues/${key}`, owner: { key, kind: "issue" }, topic };
}

async function seedDocument(): Promise<Subscription> {
  await createProject({ key: "CORE", name: "Core" });
  const { artifact } = await createProjectDocument("CORE", {
    content: "# Design notes\n\nWho follows this document.\n",
    name: "Design notes",
  });
  const topic = `notifications.dispatch.document.CORE.${artifact.slug}.>`;
  await subscribeWorker(topic);
  return {
    at: `/projects/CORE/documents/${artifact.slug}`,
    owner: { id: artifact.id, kind: "document" },
    topic,
  };
}

async function seedQuestion(): Promise<QuestionSubscription> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Who hears the answer" });
  const ask = await createAsk(
    key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: { id: ASKER.session_id, kind: "session" }, as: "agent" }
  );
  const topic = `notifications.dispatch.issue.${key}.>`;
  await subscribeWorker(topic);
  return { askId: ask.id, at: "/", owner: { key, kind: "issue" }, topic };
}

const subscribedAgents = (scope: Page | Locator) =>
  scope.getByRole("region", { exact: true, name: "Subscribed agents" });

async function openIssuePage(page: Page, { at }: Subscription): Promise<Required<View>> {
  await page.goto(`${at}/activity`);
  const details = await openIssueDetails(page);
  await details.getByRole("button", { exact: true, name: "Subscribers: 1" }).click();
  const activity = page.getByRole("list", { exact: true, name: "Issue activity" });
  return { list: subscribedAgents(page), records: activity.getByRole("listitem") };
}

async function openDetailsForm(page: Page, { at }: Subscription): Promise<View> {
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize({ height: 900, width: 1440 });
  await gotoIssue(page, at);
  await openDetails(page);
  const details = marginShell(page);
  await details.getByRole("button", { exact: true, name: "Subscribers: 1" }).click();
  return { list: subscribedAgents(details), records: historyEntries(page) };
}

async function openDocument(page: Page, { at }: Subscription): Promise<View> {
  await page.goto(at);
  return { list: subscribedAgents(page) };
}

async function openQuestion(page: Page, { askId, at }: Subscription): Promise<View> {
  await page.goto(at);
  return { list: await openAskRecipients(page.getByTestId(`ask-${askId}`)) };
}

const ISSUE_PAGE: Place = {
  from: "CORE-1",
  name: "the issue page",
  open: openIssuePage,
  saved: "CORE-1",
  seed: seedIssue,
};

const PLACES: readonly Place[] = [
  ISSUE_PAGE,
  { ...ISSUE_PAGE, name: "the issue page's Details", open: openDetailsForm },
  {
    from: "CORE/design-notes",
    name: "a project document",
    open: openDocument,
    saved: "Design notes",
    seed: seedDocument,
  },
  {
    from: "CORE-1",
    name: "a question",
    open: openQuestion,
    saved: "CORE-1",
    seed: seedQuestion,
  },
];

const workerIn = (list: Locator) => list.getByRole("listitem").filter({ hasText: WORKER.title });

const unsubscribeControl = (list: Locator) =>
  workerIn(list).getByRole("button", { name: /unsubscribe|requesting/iu });

async function pressUnsubscribe(page: Page, list: Locator): Promise<void> {
  await unsubscribeControl(list).click();
  await page
    .getByRole("dialog", { exact: true, name: "Unsubscribe" })
    .getByRole("button", { exact: true, name: "Confirm" })
    .click();
}

async function expectNothingSaysUnsubscribed(page: Page): Promise<void> {
  await expect(page.locator("body")).not.toContainText(UNSUBSCRIBED);
}

async function expectRequested(page: Page, view: View, events: number): Promise<void> {
  await expect(workerIn(view.list).getByText(REQUESTED, { exact: true })).toBeVisible();
  await expect(unsubscribeControl(view.list)).toHaveCount(0);
  await expect(view.list.getByText(NOTE, { exact: true })).toBeVisible();
  if (view.records !== undefined) {
    await expect(view.records.filter({ hasText: REQUESTED_LINE })).toHaveCount(events);
  }
  await expectNothingSaysUnsubscribed(page);
}

async function expectReported(view: View): Promise<void> {
  await expect(workerIn(view.list)).toHaveCount(0);
  await expect(view.list.getByText(NOTE, { exact: true })).toHaveCount(0);
  if (view.records !== undefined) {
    await expect(view.records.filter({ hasText: REPORTED_LINE })).toHaveCount(1);
  }
}

interface Answers {
  readonly statuses: readonly number[];
  readonly letThrough: () => void;
}

async function interceptPress(
  page: Page,
  { owner }: Subscription,
  lose: "drop" | "hold"
): Promise<Answers> {
  const statuses: number[] = [];
  const opened = Promise.withResolvers<void>();
  let through = false;
  const path = subscriberPath(owner, WORKER.session_id);
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      if (through || route.request().method() !== "DELETE") return route.fallback();
      const answer = await route.fetch();
      statuses.push(answer.status());
      if (lose === "drop") return route.abort("failed");
      await opened.promise;
      await route.fulfill({ response: answer }).catch(() => undefined);
    }
  );
  return {
    letThrough: () => {
      through = true;
      opened.resolve();
    },
    statuses,
  };
}

for (const place of PLACES) {
  // SLOW(>=2s): a page load, a press whose answer is held past the page's deadline, and a report.
  test(`${place.name} says requested from the press to the report of the agent's program`, async ({
    browser,
  }) => {
    const seeded = await place.seed();
    await withAlice(browser, async (page) => {
      const answers = await interceptPress(page, seeded, "hold");
      await page.clock.install();
      const view = await place.open(page, seeded);

      await test.step("the dialog says what a request does", async () => {
        await unsubscribeControl(view.list).click();
        const dialog = page.getByRole("dialog", { exact: true, name: "Unsubscribe" });
        await expect(dialog.locator("p")).toHaveText(
          `Unsubscribe Worker (e2e) from ${place.from}? ${WHAT_A_REQUEST_DOES}`
        );
        expect(await subscriptionEvents(seeded.owner)).toEqual([]);
        await dialog.getByRole("button", { exact: true, name: "Confirm" }).click();
      });

      await test.step("the notice of a write that is still being sent says requested", async () => {
        await expect.poll(() => answers.statuses.at(0), "the press reached Dispatch").toBe(202);
        await page.clock.fastForward(SEND_DEADLINE_MS + 1);
        const notice = pendingWrites(page).getByRole("listitem");
        await expect(
          notice.getByText(`${REQUESTED_LINE} from ${place.saved}`, { exact: true })
        ).toBeVisible();
        await expectNothingSaysUnsubscribed(page);
        answers.letThrough();
        await expect(pendingWrites(page)).toHaveCount(0);
      });

      await test.step("before the report every place says requested", async () => {
        await expectRequested(page, view, 1);
        expect(await subscriptionEvents(seeded.owner)).toEqual(["subscription.remove_requested"]);
      });

      await test.step("after the report the agent is gone", async () => {
        await reportUnsubscribeRequest(WORKER.session_id);
        await expectReported(view);
        expect(await subscriptionEvents(seeded.owner)).toEqual([
          "subscription.remove_requested",
          "subscription.removed, reported",
        ]);
      });
    });
  });

  // SLOW(>=2s): a page load, and a report that the page takes from the live socket.
  test(`${place.name} says requested for a removal that an older build stored`, async ({
    browser,
  }) => {
    const seeded = await place.seed();
    await plantOlderBuildRemoval(seeded.owner, WORKER.session_id, [seeded.topic]);
    await setInterests([]);
    await withAlice(browser, async (page) => {
      const view = await place.open(page, seeded);
      await expectRequested(page, view, 2);
      await reportUnsubscribeRequest(WORKER.session_id);
      await expectReported(view);
    });
  });
}

const refusal = (page: Page) => page.getByRole("alert").filter({ hasText: /unsubscribe/iu });

async function loseEveryAnswer(page: Page, seeded: Subscription): Promise<Answers & View> {
  const answers = await interceptPress(page, seeded, "drop");
  await page.clock.install();
  const view = await openIssuePage(page, seeded);
  await pressUnsubscribe(page, view.list);
  await expect.poll(() => answers.statuses.length, "the press was sent").toBeGreaterThan(0);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1);
  await expect.poll(() => answers.statuses.length, "the press was repeated").toBeGreaterThan(1);
  await stopTrying(page, `${REQUESTED_LINE} from CORE-1`).click();
  await expect(refusal(page).locator("p")).toHaveText(`${LOST} ${SAME_KEY}`);
  await expectNothingSaysUnsubscribed(page);
  expect(new Set(answers.statuses), "Dispatch took each repeat of the press").toEqual(
    new Set([202])
  );
  expect(await subscriptionEvents(seeded.owner), "the repeats made one request").toEqual([
    "subscription.remove_requested",
  ]);
  return { ...answers, ...view };
}

test("a Retry after every answer to a press was lost repeats the one request", async ({
  browser,
}) => {
  const seeded = await seedIssue();
  await withAlice(browser, async (page) => {
    const press = await loseEveryAnswer(page, seeded);
    press.letThrough();
    const again = replayed(page, "DELETE", subscriberPath(seeded.owner, WORKER.session_id));
    await refusal(page).getByRole("button", { exact: true, name: "Retry" }).click();
    expect((await again).status()).toBe(202);
    await expect(refusal(page)).toHaveCount(0);
    await expectRequested(page, press, 1);
    expect(await subscriptionEvents(seeded.owner)).toEqual(["subscription.remove_requested"]);
  });
});

test("a Retry once the key of a press is over 24 hours old says that it makes a new request", async ({
  browser,
}) => {
  const seeded = await seedIssue();
  await withAlice(browser, async (page) => {
    const press = await loseEveryAnswer(page, seeded);
    press.letThrough();
    await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS);
    const retry = refusal(page).getByRole("button", { exact: true, name: "Retry" });
    await retry.click();
    await expect(refusal(page).locator("p")).toHaveText(`${LOST} ${NEW_REQUEST}`);
    expect(await subscriptionEvents(seeded.owner)).toEqual(["subscription.remove_requested"]);

    const anew = answerTo(page, "DELETE", subscriberPath(seeded.owner, WORKER.session_id));
    await retry.click();
    expect((await anew).status()).toBe(202);
    await expect(refusal(page)).toHaveCount(0);
    await expectRequested(page, press, 2);
    expect(await subscriptionEvents(seeded.owner)).toEqual([
      "subscription.remove_requested",
      "subscription.remove_requested",
    ]);
  });
});

// SLOW(>=2s): a question's page load, and a dialog read before and after another person's request.
test("the dialog that unfollows an agent with an open request says that answers can still reach it", async ({
  browser,
}) => {
  const seeded = await seedQuestion();
  await createComment(
    seeded.owner.key,
    { ask_id: seeded.askId, body: "The tests are green." },
    { actor: { id: WORKER.session_id, kind: "session" }, as: "agent" }
  );
  await withAlice(browser, async (page) => {
    const { list } = await openQuestion(page, seeded);
    const unfollow = workerIn(list).getByRole("button", { exact: true, name: "Unfollow" });
    const dialog = page.getByRole("dialog", { exact: true, name: "Unfollow" });
    await unfollow.click();
    await expect(dialog.locator("p")).toHaveText(
      "Unfollow Worker (e2e) from this ask? Its answer and replies still reach them through the issue subscription. They will be told."
    );
    await requestElsewhere(seeded.owner, WORKER.session_id);
    await expect(dialog.locator("p")).toHaveText(
      "Unfollow Worker (e2e) from this ask? Its answer and replies can still reach them until the unsubscribe is confirmed. They will be told."
    );
  });
});

// SLOW(>=2s): two people load the issue, one of them presses, and a report follows.
test("a second page open on the issue during a press shows the mark and no button, and then no agent, without a reload", async ({
  browser,
}) => {
  const seeded = await seedIssue();
  await withAlice(browser, (second) =>
    withAlice(browser, async (first) => {
      const loads: string[] = [];
      second.on("request", (request) => {
        if (loadsDocument(second, request)) loads.push(request.url());
      });
      const watching = await openIssuePage(second, seeded);
      await expect(unsubscribeControl(watching.list)).toBeEnabled();

      const answers = await interceptPress(first, seeded, "hold");
      const pressing = await openIssuePage(first, seeded);
      await pressUnsubscribe(first, pressing.list);
      await expect.poll(() => answers.statuses.at(0), "the press reached Dispatch").toBe(202);
      await expectRequested(second, watching, 1);
      answers.letThrough();
      await expectRequested(first, pressing, 1);

      await reportUnsubscribeRequest(WORKER.session_id);
      await expectReported(watching);
      expect(loads, "the second page loaded once").toHaveLength(1);
    })
  );
});

test.describe("a page of the last release before unsubscribe requests", () => {
  let earlier: EarlierRelease;

  test.beforeAll(async () => {
    test.setTimeout(earlierReleaseTimeout);
    earlier = await earlierRelease();
  });

  test.afterAll(() => earlier?.release());

  test("has its press refused with nothing recorded, and reads another person's as requested", async ({
    browser,
  }) => {
    const seeded = await seedIssue();
    await withAlice(browser, async (page) => {
      expect(earlier.dist.entry, "the release is another build").not.toBe(
        entryChunkOf(webDistOf("a"))
      );
      await routeLegacyDist(page, earlier.dist, dashboardOrigin);
      const { list, records } = await openIssuePage(page, seeded);
      await expect(page.locator('script[type="module"][src]')).toHaveAttribute(
        "src",
        earlier.dist.entry
      );

      await test.step("its press is refused and records nothing", async () => {
        const answered = page.waitForResponse(
          (response) =>
            response.request().method() === "DELETE" &&
            new URL(response.url()).pathname.endsWith(`/subscribers/${WORKER.session_id}`)
        );
        await pressUnsubscribe(page, list);
        const answer = await answered;
        expect(answer.status()).toBe(409);
        expect(await answer.json()).toMatchObject({ code: "EARLIER_PAGE_REFUSED" });
        await expect(
          page.getByText("Could not unsubscribe this agent.", { exact: true })
        ).toBeVisible();
        expect(await subscriptionEvents(seeded.owner)).toEqual([]);
        expect(await openUnsubscribeRequests(WORKER.session_id)).toEqual([]);
        expect(await getUnsubscribeCalls()).toEqual([]);
      });

      await test.step("a request made elsewhere reads requested", async () => {
        await requestElsewhere(seeded.owner, WORKER.session_id);
        const row = records.filter({ hasText: /unsubscribe/iu });
        await expect(row).toHaveCount(1);
        await row.getByRole("button", { exact: true, name: "Pin" }).click();
        const margin = page.getByTestId("margin-sheet");
        await margin.getByRole("tab", { exact: true, name: "Pinned" }).click();
        await expect(margin.getByRole("article")).toContainText(REQUESTED_LINE);
        await expectNothingSaysUnsubscribed(page);
      });
    });
  });
});
