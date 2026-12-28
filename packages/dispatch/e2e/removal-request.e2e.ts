/** @stack real each row reads what a page says of an unsubscribe while the server holds it as a
 *  request, and after the agent's program reports it on its own route */
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts";

import { PAGE_SIZE } from "../web/src/features/issue-page/show-more-fixture";
import { MAX_BACKOFF_MS, SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { type FakeSession, getUnsubscribeCalls, setInterests, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  dashboardOrigin,
  unfollowAsk,
} from "./api";
import { openAskRecipients } from "./ask-card";
import { type EarlierRelease, earlierRelease, earlierReleaseTimeout } from "./earlier-release";
import { entryChunkOf, webDistOf } from "./harness-processes";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { historyEntries } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { answerTo, pendingWrites, replayed, tabEntries } from "./keyed-writes";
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
const OTHER: FakeSession = { session_id: "e2e-removal-other", title: "Other (e2e)" };

const REQUESTED = "Unsubscribe requested";
const REQUESTED_LINE = "Unsubscribe requested for Worker (e2e)";
const REPORTED_LINE = "Unsubscribed Worker (e2e)";
const NOTE =
  "Unsubscribe requested. No released agent program can confirm this yet, so it stays here even after the agent has stopped listening. If messages from here still reach the agent, tell it to unsubscribe. If the agent never comes back, you need do nothing.";
const LOST = "Your unsubscribe request may have been saved.";
const NOT_TAKEN = "Could not request the unsubscribe.";
const SAME_KEY =
  "Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice.";
const NEW_REQUEST = "A Retry makes a new request, which also ends a subscription made since.";
const PERHAPS_NEW = "A Retry can make a new request, which also ends a subscription made since.";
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
  readonly gone: "ARTIFACT_NOT_FOUND" | "ISSUE_NOT_FOUND";
  readonly name: string;
  readonly open: (page: Page, seeded: Subscription) => Promise<View>;
  readonly saved: string;
  readonly seed: () => Promise<Subscription>;
}

async function subscribeWorker(topic: string): Promise<void> {
  await setLiveSessions([WORKER, ASKER]);
  await setInterests([{ session_id: WORKER.session_id, topics: [topic] }]);
}

async function subscribeBeforeWorker(others: readonly FakeSession[], topic: string): Promise<void> {
  const worker = { ...WORKER, last_seen: Date.now() - 60 * 60_000 };
  await setLiveSessions([...others, worker, ASKER]);
  await setInterests(
    [...others, worker].map(({ session_id }) => ({ session_id, topics: [topic] }))
  );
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
  await details.getByRole("button", { name: /^Subscribers: [1-9]/u }).click();
  const activity = page.getByRole("list", { exact: true, name: "Issue activity" });
  return { list: subscribedAgents(page), records: activity.getByRole("listitem") };
}

async function openDetailsForm(page: Page, { at }: Subscription): Promise<View> {
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize({ height: 900, width: 1440 });
  await gotoIssue(page, at);
  await openDetails(page);
  const details = marginShell(page);
  await details.getByRole("button", { name: /^Subscribers: [1-9]/u }).click();
  return { list: subscribedAgents(details), records: historyEntries(page) };
}

async function openDocument(page: Page, { at }: Subscription): Promise<View> {
  await page.goto(at);
  return { list: subscribedAgents(page) };
}

const openQuestionPanel = (page: Page, { askId }: Subscription) =>
  openAskRecipients(page.getByTestId(`ask-${askId}`));

async function openQuestion(page: Page, seeded: Subscription): Promise<View> {
  await page.goto(seeded.at);
  return { list: await openQuestionPanel(page, seeded) };
}

const ISSUE_PAGE: Place = {
  from: "CORE-1",
  gone: "ISSUE_NOT_FOUND",
  name: "the issue page",
  open: openIssuePage,
  saved: "CORE-1",
  seed: seedIssue,
};

const DETAILS: Place = {
  ...ISSUE_PAGE,
  name: "the issue page's Details",
  open: openDetailsForm,
};

const DOCUMENT: Place = {
  from: "CORE/design-notes",
  gone: "ARTIFACT_NOT_FOUND",
  name: "a project document",
  open: openDocument,
  saved: "Design notes",
  seed: seedDocument,
};

const QUESTION: Place = {
  from: "CORE-1",
  gone: "ISSUE_NOT_FOUND",
  name: "a question",
  open: openQuestion,
  saved: "CORE-1",
  seed: seedQuestion,
};

const PLACES: readonly Place[] = [ISSUE_PAGE, DETAILS, DOCUMENT, QUESTION];

const agentIn = (list: Locator, agent: FakeSession) =>
  list.getByRole("listitem").filter({ hasText: agent.title });

const workerIn = (list: Locator) => agentIn(list, WORKER);

const unsubscribeControl = (list: Locator, agent = WORKER) =>
  agentIn(list, agent).getByRole("button", { name: /unsubscribe|requesting/iu });

async function pressUnsubscribe(page: Page, list: Locator, agent = WORKER): Promise<void> {
  await unsubscribeControl(list, agent).click();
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
  readonly letArrive: () => void;
  readonly letThrough: () => void;
}

const NEVER_ARRIVED = 0;

const pressPath = ({ owner }: Subscription) => subscriberPath(owner, WORKER.session_id);

const earlierPressPath = (seeded: Subscription) =>
  pressPath(seeded).replace("/api/v2/", "/api/v1/");

async function interceptPress(
  page: Page,
  seeded: Subscription,
  lose: "arrival" | "drop" | "hold",
  paths: readonly string[] = [pressPath(seeded)]
): Promise<Answers> {
  const statuses: number[] = [];
  const opened = Promise.withResolvers<void>();
  let arrives = lose !== "arrival";
  let through = false;
  await page.route(
    (url) => paths.includes(url.pathname),
    async (route) => {
      if (through || route.request().method() !== "DELETE") return route.fallback();
      if (!arrives) {
        statuses.push(NEVER_ARRIVED);
        return route.abort("internetdisconnected");
      }
      const answer = await route.fetch();
      statuses.push(answer.status());
      if (lose !== "hold") return route.abort("failed");
      await opened.promise;
      await route.fulfill({ response: answer }).catch(() => undefined);
    }
  );
  return {
    letArrive: () => {
      arrives = true;
    },
    letThrough: () => {
      through = true;
      opened.resolve();
    },
    statuses,
  };
}

const refusal = (page: Page) => page.getByRole("alert").filter({ hasText: /unsubscribe/iu });

const refusalText = (page: Page) => refusal(page).locator("xpath=descendant-or-self::p");

const retryBeside = (alert: Locator) =>
  alert
    .locator("xpath=ancestor-or-self::div[1]")
    .getByRole("button", { exact: true, name: "Retry" });

async function expectPendingRows(page: Page, lines: readonly string[]): Promise<void> {
  for (const line of lines) {
    await expect(pendingWrites(page).getByText(line, { exact: true })).toBeVisible();
  }
  await expect(pendingWrites(page).getByRole("listitem")).toHaveCount(lines.length);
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

  for (const lost of [false, true]) {
    // SLOW(>=2s): a page load, and the wait of the page before it repeats a send that got no answer.
    test(`${place.name} says that Dispatch did not take a request for an agent that is not subscribed${lost ? ", also after a send that never reached it" : ""}, and the agent leaves the list`, async ({
      browser,
    }) => {
      const seeded = await place.seed();
      await withAlice(browser, async (page) => {
        let sends = 0;
        await page.route(
          (url) => url.pathname === pressPath(seeded),
          async (route) => {
            if (route.request().method() !== "DELETE") return route.fallback();
            sends += 1;
            await setInterests([]);
            return lost && sends === 1 ? route.abort("failed") : route.fallback();
          }
        );
        const { list } = await place.open(page, seeded);
        const answered = answerTo(page, "DELETE", pressPath(seeded));
        await pressUnsubscribe(page, list);
        const answer = await answered;
        expect(answer.status()).toBe(404);
        expect(await answer.json()).toMatchObject({ code: "SUBSCRIBER_NOT_FOUND" });
        expect(sends, "the sends of the press").toBe(lost ? 2 : 1);
        await expect(workerIn(list)).toHaveCount(0);
        await expect(refusal(page)).toContainText(NOT_TAKEN);
        const kept = `Not saved: ${REQUESTED_LINE} from ${place.saved} — ${NOT_TAKEN}`;
        await expect(pendingWrites(page).getByText(kept, { exact: true })).toBeVisible();
        expect(await subscriptionEvents(seeded.owner)).toEqual([]);
      });
    });
  }
}

const REFUSED_REPEATS = [
  { agent: WORKER, code: () => "SESSION_SCOPE", status: 403 },
  { agent: OTHER, code: ({ gone }: Place) => gone, status: 404 },
] as const;

for (const place of PLACES) {
  // SLOW(>=2s): a page loads twice, and it waits before it repeats a send that got no answer.
  test(`${place.name} and Pending changes say that a stored request whose repeat is refused may have been saved, also after a reload, a Retry leaves one row less, and another agent waits for that answer`, async ({
    browser,
  }) => {
    const seeded = await place.seed();
    await subscribeBeforeWorker([OTHER], seeded.topic);
    await withAlice(browser, async (page) => {
      await page.setViewportSize({ height: 600, width: 1280 });
      const { list } = await place.open(page, seeded);
      const rows: string[] = [];
      for (const { agent, code, status } of REFUSED_REPEATS) {
        const line = `Unsubscribe requested for ${agent.title} from ${place.saved}`;
        await test.step(`${agent.title}'s repeat is refused with ${status}`, async () => {
          const path = subscriberPath(seeded.owner, agent.session_id);
          const repeated = Promise.withResolvers<void>();
          const refused = Promise.withResolvers<void>();
          let sends = 0;
          await page.route(
            (url) => url.pathname === path,
            async (route) => {
              if (route.request().method() !== "DELETE") return route.fallback();
              sends += 1;
              if (sends === 1) {
                expect((await route.fetch()).status()).toBe(202);
                return route.abort("failed");
              }
              repeated.resolve();
              await refused.promise;
              await route.fulfill({ json: { code: code(place), error: "refused" }, status });
            }
          );
          await pressUnsubscribe(page, list, agent);
          await repeated.promise;
          if (agent === WORKER) {
            await expect(unsubscribeControl(list, OTHER)).toHaveText("Unsubscribe");
            await expect(unsubscribeControl(list, OTHER)).toBeDisabled();
          }
          refused.resolve();
          await expect(refusal(page)).toContainText(`${LOST} ${NEW_REQUEST}`);
          rows.push(`Not confirmed: ${line} — it may have been saved. ${NEW_REQUEST}`);
          await expectPendingRows(page, rows);
          expect(sends, "the sends of the press").toBe(2);
        });
      }
      const events = ["subscription.remove_requested", "subscription.remove_requested"];
      expect(await subscriptionEvents(seeded.owner)).toEqual(events);

      await test.step("a reload changes no word", async () => {
        await place.open(page, seeded);
        await expect(refusal(page)).toContainText(`${LOST} ${NEW_REQUEST}`);
        await expectPendingRows(page, rows);
        expect(await subscriptionEvents(seeded.owner)).toEqual(events);
      });

      await test.step("a Retry on the page takes its row along", async () => {
        await page.unrouteAll({ behavior: "ignoreErrors" });
        const taken = answerTo(page, "DELETE", subscriberPath(seeded.owner, OTHER.session_id));
        await retryBeside(refusal(page)).click();
        expect((await taken).status()).toBe(202);
        await expectPendingRows(page, rows.slice(0, 1));
        expect(await subscriptionEvents(seeded.owner)).toEqual([...events, events[0]]);
      });
    });
  });
}

async function loseEveryAnswer(
  page: Page,
  seeded: Subscription,
  place = ISSUE_PAGE
): Promise<Answers & View> {
  const answers = await interceptPress(page, seeded, "drop");
  await page.clock.install();
  const view = await place.open(page, seeded);
  await pressUnsubscribe(page, view.list);
  await expect.poll(() => answers.statuses.length, "the press was sent").toBeGreaterThan(0);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1);
  await expect.poll(() => answers.statuses.length, "the press was repeated").toBeGreaterThan(1);
  await stopTrying(page, `${REQUESTED_LINE} from ${place.saved}`).click();
  if (place === QUESTION) await openQuestionPanel(page, seeded);
  await expect(refusalText(page)).toHaveText(`${LOST} ${SAME_KEY}`);
  await expectNothingSaysUnsubscribed(page);
  expect(new Set(answers.statuses), "Dispatch took each repeat of the press").toEqual(
    new Set([202])
  );
  expect(await subscriptionEvents(seeded.owner), "the repeats made one request").toEqual([
    "subscription.remove_requested",
  ]);
  return { ...answers, ...view };
}

for (const place of PLACES) {
  test(`${place.name} takes a press on another agent once the press that got no answer is stopped`, async ({
    browser,
  }) => {
    const seeded = await place.seed();
    await subscribeBeforeWorker([OTHER], seeded.topic);
    await withAlice(browser, async (page) => {
      const { list } = await loseEveryAnswer(page, seeded, place);
      await expect(unsubscribeControl(list, OTHER)).toHaveText("Unsubscribe");
      await pressUnsubscribe(page, list, OTHER);
      await expect(agentIn(list, OTHER).getByText(REQUESTED, { exact: true })).toBeVisible();
      await expect(pendingWrites(page).getByRole("listitem")).toHaveCount(1);
    });
  });
}

// SLOW(>=2s): a question's page loads twice, and a press is repeated past the page's deadline.
test("a stopped press on a question keeps its words and its Retry once the last agent has left, also when the question is opened again", async ({
  browser,
}) => {
  const seeded = await seedQuestion();
  await unfollowAsk(seeded.askId, ASKER.session_id);
  await withAlice(browser, async (page) => {
    const press = await loseEveryAnswer(page, seeded, QUESTION);
    await setInterests([]);
    await reportUnsubscribeRequest(WORKER.session_id);
    const agents = { name: /^(?:unfollow|unsubscribe)/iu };
    await expect(workerIn(press.list)).toHaveCount(0);
    await expect(press.list.getByRole("button", agents)).toHaveCount(0);
    await expect(refusalText(page)).toHaveText(`${LOST} ${SAME_KEY}`);

    const { list } = await openQuestion(page, seeded);
    await expect(list.getByRole("button", agents)).toHaveCount(0);
    await expect(refusalText(page)).toHaveText(`${LOST} ${SAME_KEY}`);
    press.letThrough();
    const again = replayed(page, "DELETE", pressPath(seeded));
    await list.getByRole("button", { exact: true, name: "Retry" }).click();
    expect((await again).status()).toBe(202);
    await expect(pendingWrites(page)).toHaveCount(0);
    await expect(list).toHaveCount(0);
  });
});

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
    await expect(refusalText(page)).toHaveText(`${LOST} ${NEW_REQUEST}`);
    expect(await subscriptionEvents(seeded.owner)).toEqual(["subscription.remove_requested"]);

    const anew = answerTo(page, "DELETE", subscriberPath(seeded.owner, WORKER.session_id));
    await retry.click();
    expect((await anew).status()).toBe(202);
    await expect(refusal(page)).toHaveCount(0);
    await expect(pendingWrites(page)).toHaveCount(0);
    await expectRequested(page, press, 2);
    expect(await subscriptionEvents(seeded.owner)).toEqual([
      "subscription.remove_requested",
      "subscription.remove_requested",
    ]);
  });
});

test("a press kept over a reload is one request, however often its answer is lost, and another agent waits for it", async ({
  browser,
}) => {
  const seeded = await seedIssue();
  await subscribeBeforeWorker([OTHER], seeded.topic);
  await withAlice(browser, async (page) => {
    const answers = await interceptPress(page, seeded, "drop");
    await page.clock.install();
    const { list } = await openIssuePage(page, seeded);
    await pressUnsubscribe(page, list);
    await expect.poll(() => answers.statuses.length, "the press was sent").toBeGreaterThan(0);

    await page.reload();
    await expect(pendingWrites(page), "the page took the press up").toBeVisible();
    await openIssueDetails(page);
    await page.getByRole("button", { name: /^Subscribers: [1-9]/u }).click();
    await expect(unsubscribeControl(list, OTHER)).toHaveText("Unsubscribe");
    await expect(unsubscribeControl(list, OTHER)).toBeDisabled();
    await page.clock.fastForward(SEND_DEADLINE_MS + 1);
    await expect(
      pendingWrites(page)
        .getByRole("listitem")
        .getByText(`${REQUESTED_LINE} from CORE-1`, { exact: true })
    ).toBeVisible();
    const sent = answers.statuses.length;
    await page.clock.fastForward(MAX_BACKOFF_MS);
    await expect
      .poll(() => answers.statuses.length, "the press was repeated")
      .toBeGreaterThan(sent);
    await expectNothingSaysUnsubscribed(page);
    expect(await subscriptionEvents(seeded.owner), "the repeats made one request").toEqual([
      "subscription.remove_requested",
    ]);

    answers.letThrough();
    await page.clock.fastForward(MAX_BACKOFF_MS);
    await expect(pendingWrites(page)).toHaveCount(0);
    await expect(unsubscribeControl(list, OTHER)).toBeEnabled();
    expect(await subscriptionEvents(seeded.owner)).toEqual(["subscription.remove_requested"]);
  });
});

test("on a question, a press on one agent leaves the other's button its words and takes no press on it meanwhile, and the requested agent comes first", async ({
  browser,
}) => {
  const seeded = await seedQuestion();
  await subscribeBeforeWorker([OTHER], seeded.topic);
  await withAlice(browser, async (page) => {
    const answers = await interceptPress(page, seeded, "hold");
    const view = await openQuestion(page, seeded);
    const rows = view.list
      .getByRole("list", { exact: true, name: "Via issue subscription" })
      .getByRole("listitem");
    await expect(rows).toContainText([OTHER.title, WORKER.title]);
    const other = rows.filter({ hasText: OTHER.title }).getByRole("button");

    await pressUnsubscribe(page, view.list);
    await expect.poll(() => answers.statuses.at(0), "the press reached Dispatch").toBe(202);
    await expect(other).toHaveText("Unsubscribe");
    await expect(other).toBeDisabled();
    answers.letThrough();
    await expectRequested(page, view, 1);
    await expect(rows).toContainText([WORKER.title, OTHER.title]);
    await expect(other).toHaveText("Unsubscribe");
    await expect(other).toBeEnabled();
  });
});

for (const { drawn, place } of [
  { drawn: PAGE_SIZE, place: DETAILS },
  { drawn: PAGE_SIZE + 5, place: DOCUMENT },
]) {
  // SLOW(>=2s): a page load with over 20 subscribed agents, and a request that it takes from the live socket.
  test(`${place.name} draws an agent with an open request first, though more than ${PAGE_SIZE} agents come before it`, async ({
    browser,
  }) => {
    const seeded = await place.seed();
    const others = Array.from({ length: PAGE_SIZE + 4 }, (_, index) => ({
      session_id: `e2e-removal-other-${index}`,
      title: `Other ${index} (e2e)`,
    }));
    await subscribeBeforeWorker(others, seeded.topic);
    await withAlice(browser, async (page) => {
      const view = await place.open(page, seeded);
      const rows = view.list.getByRole("listitem");
      await expect(rows).toHaveCount(drawn);
      await expect(rows.first()).not.toContainText(WORKER.title);

      await requestElsewhere(seeded.owner, WORKER.session_id);
      await expect(rows.first()).toContainText(WORKER.title);
      await expect(rows).toHaveCount(drawn);
      await expectRequested(page, view, 1);
    });
  });
}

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

const UNFOLLOW_LOST =
  "Dispatch has not confirmed the unfollow: it may have been made. A Retry sends the same change again, which is the same however often it is made.";

for (const ending of ["its repeat is refused", "the reader stops it"] as const) {
  // SLOW(>=2s): a page loads twice, and it waits before it repeats a send that got no answer.
  test(`an unfollow of a question's one follower that got no answer says that it may have been made once ${ending}, also after a reload, until its Retry`, async ({
    browser,
  }) => {
    const seeded = await seedQuestion();
    await setInterests([]);
    await withAlice(browser, async (page) => {
      const statuses: number[] = [];
      await page.route(
        (url) => url.pathname === `/api/v1/asks/${seeded.askId}/followers/${ASKER.session_id}`,
        async (route) => {
          if (route.request().method() !== "DELETE") return route.fallback();
          if (statuses.length > 0 && ending === "its repeat is refused") {
            return route.fulfill({
              json: { code: "SESSION_SCOPE", error: "refused" },
              status: 403,
            });
          }
          statuses.push((await route.fetch()).status());
          return route.abort("failed");
        }
      );
      if (ending === "the reader stops it") await page.clock.install();
      let { list } = await openQuestion(page, seeded);
      await list.getByRole("button", { exact: true, name: "Unfollow" }).click();
      await page
        .getByRole("dialog", { exact: true, name: "Unfollow" })
        .getByRole("button", { exact: true, name: "Confirm" })
        .click();
      await expect.poll(() => statuses.at(0), "Dispatch made the unfollow").toBe(204);
      if (ending === "the reader stops it") {
        await page.clock.fastForward(SEND_DEADLINE_MS + 1);
        await pendingWrites(page).getByRole("button", { exact: true, name: "Stop trying" }).click();
        list = await openQuestionPanel(page, seeded);
      }
      await expect(list.getByRole("alert")).toContainText(UNFOLLOW_LOST);
      await expect(list.getByRole("button", { exact: true, name: "Unfollow" })).toHaveCount(0);

      ({ list } = await openQuestion(page, seeded));
      await expect(list.getByRole("alert")).toContainText(UNFOLLOW_LOST);
      await expect(pendingWrites(page).getByRole("listitem")).toHaveCount(1);

      await page.unrouteAll({ behavior: "ignoreErrors" });
      await list.getByRole("button", { exact: true, name: "Retry" }).click();
      await expect(pendingWrites(page)).toHaveCount(0);
      await expect(list).toHaveCount(0);
    });
  });
}

const refusedOnce = { json: { code: "SESSION_SCOPE", error: "refused" }, status: 403 } as const;

for (const { button, place, text } of [
  ...PLACES.map((place) => ({ button: "Unsubscribe", place, text: NOT_TAKEN })),
  { button: "Unfollow", place: QUESTION, text: "Could not unfollow." },
]) {
  test(`${place.name} says that an ${button} was refused, and takes its Retry, while the list is still being read again`, async ({
    browser,
  }) => {
    const seeded = await place.seed();
    await withAlice(browser, async (page) => {
      const { list } = await place.open(page, seeded);
      const press = list.getByRole("button", { exact: true, name: button });
      await expect(press).toBeVisible();
      let reads = 0;
      let sends = 0;
      await page.route(
        (url) => /\/(?:asks\/[^/]+|followers\/[^/]+|subscribers(?:\/[^/]+)?)$/u.test(url.pathname),
        async (route) => {
          if (route.request().method() !== "DELETE") {
            reads += 1;
            return;
          }
          sends += 1;
          await route.fulfill(refusedOnce);
        }
      );
      const alert = page.getByRole("alert").filter({ hasText: text });
      const expectRefused = async (count: number) => {
        await expect.poll(() => sends, "the sends of the press").toBe(count);
        await expect(pendingWrites(page).getByRole("listitem")).toContainText("Not saved");
        await expect(alert).toBeVisible();
        await expect(press).toBeEnabled();
        await expect.poll(() => reads, "the reads that got no answer").toBeGreaterThan(0);
      };
      await press.click();
      await page
        .getByRole("dialog", { exact: true, name: button })
        .getByRole("button", { exact: true, name: "Confirm" })
        .click();
      await expectRefused(1);
      await retryBeside(alert).click();
      await expectRefused(2);
    });
  });
}

test("a Retry of a refused unfollow counts as done once the question's one follower has stopped following, also after a reload", async ({
  browser,
}) => {
  const seeded = await seedQuestion();
  await setInterests([]);
  await withAlice(browser, async (page) => {
    await page.route(
      (url) => url.pathname === `/api/v1/asks/${seeded.askId}/followers/${ASKER.session_id}`,
      async (route) => {
        if (route.request().method() !== "DELETE") return route.fallback();
        expect((await route.fetch()).status(), "the follower stopped following").toBe(204);
        return route.fulfill(refusedOnce);
      }
    );
    let { list } = await openQuestion(page, seeded);
    const unfollow = list.getByRole("button", { exact: true, name: "Unfollow" });
    await unfollow.click();
    await page
      .getByRole("dialog", { exact: true, name: "Unfollow" })
      .getByRole("button", { exact: true, name: "Confirm" })
      .click();
    await expect(list.getByRole("alert")).toContainText("Could not unfollow.");
    await expect(unfollow).toHaveCount(0);

    ({ list } = await openQuestion(page, seeded));
    await expect(list.getByRole("alert")).toContainText("Could not unfollow.");

    await page.unrouteAll({ behavior: "ignoreErrors" });
    await list.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect(pendingWrites(page)).toHaveCount(0);
    await expect(list).toHaveCount(0);
  });
});

test("a question keeps the text and the Retry of a refused unsubscribe once its last agent has left, also after a reload", async ({
  browser,
}) => {
  const seeded = await seedQuestion();
  await withAlice(browser, async (page) => {
    const unfollowed = await page.request.delete(
      `/api/v1/asks/${seeded.askId}/followers/${ASKER.session_id}`,
      { headers: { Origin: dashboardOrigin } }
    );
    expect(unfollowed.status(), "the asker no longer follows its question").toBe(204);
    await page.route(
      (url) => url.pathname === subscriberPath(seeded.owner, WORKER.session_id),
      async (route) => {
        if (route.request().method() !== "DELETE") return route.fallback();
        await setInterests([]);
        return route.fulfill(refusedOnce);
      }
    );
    let { list } = await openQuestion(page, seeded);
    await pressUnsubscribe(page, list);
    await expect(list.getByRole("alert")).toContainText(NOT_TAKEN);
    await expect(workerIn(list)).toHaveCount(0);

    ({ list } = await openQuestion(page, seeded));
    await expect(list.getByRole("alert")).toContainText(NOT_TAKEN);
    await expect(list.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    await expect(pendingWrites(page).getByRole("listitem")).toHaveCount(1);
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

  const expectEntry = (page: Page, entry: string) =>
    expect(page.locator('script[type="module"][src]')).toHaveAttribute("src", entry);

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
      await expectEntry(page, earlier.dist.entry);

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

  const OLDER_REMOVAL = ["subscription.remove_requested", "subscription.removed"];

  const bothPressPaths = (seeded: Subscription) => [earlierPressPath(seeded), pressPath(seeded)];

  async function reloadOntoThisBuild(page: Page): Promise<void> {
    await page.unroute("**/*");
    await page.reload();
    await expectEntry(page, entryChunkOf(webDistOf("a")));
  }

  async function repeatThePress(page: Page, answers: Answers): Promise<void> {
    await expect.poll(() => answers.statuses.length, "the press was sent").toBeGreaterThan(0);
    await page.clock.fastForward(SEND_DEADLINE_MS + 1);
    await expect.poll(() => answers.statuses.length, "the press was repeated").toBeGreaterThan(1);
  }

  for (const { earlierServer, lose, place, stored } of [
    ...PLACES.map((place) => ({ earlierServer: "", lose: "drop" as const, place, stored: [] })),
    {
      earlierServer: " and the earlier release's server took, where no send of this build arrives",
      lose: "arrival" as const,
      place: ISSUE_PAGE,
      stored: OLDER_REMOVAL,
    },
  ]) {
    // SLOW(>=2s): a page of each build loads, and a press is repeated past the page's deadline.
    test(`keeps a press on ${place.name} that got no answer${earlierServer}, says after Stop trying that a Retry can make a new request, and all its repeats after a reload onto this build make one request`, async ({
      browser,
    }) => {
      const seeded = await place.seed();
      await withAlice(browser, async (page) => {
        await page.clock.install();
        await routeLegacyDist(page, earlier.dist, dashboardOrigin);
        const held = await interceptPress(page, seeded, "hold", [earlierPressPath(seeded)]);
        const { list } = await place.open(page, seeded);
        await expectEntry(page, earlier.dist.entry);
        await pressUnsubscribe(page, list);
        await expect.poll(() => held.statuses.at(0), "the press reached Dispatch").toBe(409);
        if (stored.length > 0) {
          await plantOlderBuildRemoval(seeded.owner, WORKER.session_id, [seeded.topic]);
        }
        expect(await subscriptionEvents(seeded.owner)).toEqual(stored);
        const kept = Object.values(await tabEntries(page, "dispatch.write:"));
        expect(kept.map((entry) => JSON.parse(entry))).toEqual([
          expect.objectContaining({
            keyed: false,
            kind: "write",
            label: `Worker (e2e) unsubscribed from ${place.saved}`,
            request: { method: "DELETE", path: earlierPressPath(seeded) },
          }),
        ]);

        const answers = await interceptPress(page, seeded, lose, bothPressPaths(seeded));
        await reloadOntoThisBuild(page);
        held.letThrough();
        await repeatThePress(page, answers);
        const events = [...stored, "subscription.remove_requested"];
        expect(await subscriptionEvents(seeded.owner), "the repeats made one request").toEqual(
          lose === "drop" ? events : stored
        );
        const label = `${REQUESTED_LINE} from ${place.saved}`;
        const pending = pendingWrites(page).getByRole("listitem");
        await expect(pending.getByText(label, { exact: true })).toBeVisible();
        await expectNothingSaysUnsubscribed(page);

        await stopTrying(page, label).click();
        await expect(
          pending.getByText(`Not confirmed: ${label} — it may have been saved. ${PERHAPS_NEW}`, {
            exact: true,
          })
        ).toBeVisible();
        const again = replayed(page, "DELETE", pressPath(seeded));
        if (lose === "drop") answers.letThrough();
        else answers.letArrive();
        await pending.getByRole("button", { exact: true, name: "Retry" }).click();
        await expect.poll(() => answers.statuses.at(-1), "Dispatch has the request").toBe(202);
        answers.letThrough();
        await page.clock.fastForward(MAX_BACKOFF_MS);
        expect((await again).status()).toBe(202);
        await expect(pendingWrites(page)).toHaveCount(0);
        await expectRequested(page, await place.open(page, seeded), events.length);
        expect(await subscriptionEvents(seeded.owner)).toEqual(events);
      });
    });
  }

  // SLOW(>=2s): a page of each build loads, this build's a second time, and a press is repeated past the page's deadline.
  test("keeps a press that Dispatch refused, and this build says that it may have been saved, also after a second reload and an older copy's 404, and all the repeats of its Retry make one request", async ({
    browser,
  }) => {
    const seeded = await seedDocument();
    await withAlice(browser, async (page) => {
      await page.clock.install();
      await routeLegacyDist(page, earlier.dist, dashboardOrigin);
      const { list } = await openDocument(page, seeded);
      await expectEntry(page, earlier.dist.entry);
      const answered = answerTo(page, "DELETE", earlierPressPath(seeded));
      await pressUnsubscribe(page, list);
      expect((await answered).status()).toBe(409);
      const pending = pendingWrites(page).getByRole("listitem");
      await expect(pending).toHaveCount(1);

      const answers = await interceptPress(page, seeded, "drop", bothPressPaths(seeded));
      const mayHaveBeenSaved = [
        `Not confirmed: ${REQUESTED_LINE} from Design notes — it may have been saved. ${NEW_REQUEST}`,
      ];
      await reloadOntoThisBuild(page);
      await expectPendingRows(page, mayHaveBeenSaved);
      await page.reload();
      await expectPendingRows(page, mayHaveBeenSaved);

      const retry = pending.getByRole("button", { exact: true, name: "Retry" });
      await page.route(
        (url) => url.pathname === pressPath(seeded),
        (route) =>
          route.fulfill({ json: { code: "SUBSCRIBER_NOT_FOUND", error: "refused" }, status: 404 }),
        { times: 1 }
      );
      const olderCopy = answerTo(page, "DELETE", pressPath(seeded));
      await retry.click();
      expect((await olderCopy).status()).toBe(404);
      await expectPendingRows(page, mayHaveBeenSaved);
      await expectNothingSaysUnsubscribed(page);
      expect(await subscriptionEvents(seeded.owner)).toEqual([]);

      await retry.click();
      await repeatThePress(page, answers);
      answers.letThrough();
      await page.clock.fastForward(MAX_BACKOFF_MS);
      await expect(pendingWrites(page)).toHaveCount(0);
      await expectRequested(page, { list: subscribedAgents(page) }, 1);
      expect(await subscriptionEvents(seeded.owner)).toEqual(["subscription.remove_requested"]);
    });
  });
});
