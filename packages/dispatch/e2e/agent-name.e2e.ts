/** @stack real margin comment on the live document, plus the fake registry; lands on the live view,
 *  whose frames come from the relay; a registry change after load must reach the open page */
import {
  agentIn,
  expectAgent,
  livePath,
  messageTurn,
  openMarginThread,
  runCurrent,
  runId,
  runStamped,
  seed,
  stopId,
  stopShort,
  stopStamped,
  untitledId,
  untitledShort,
} from "./agent-name";
import { setLiveSessions, setSessionLive } from "./agents";
import { askCard } from "./inbox-pane";
import { devices, expect, type Page, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): the seed's session writes and four page views - the issue, the Conversation, the
test("Claimed by, a Conversation turn, an Inbox ask card and a margin comment show the agent's current name, whether it runs, and a live link", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();

    await page.goto(`/issues/${seeded.runIssue}`);
    const runClaim = page.getByTestId("issue-claim");
    await expectAgent(runClaim, runId, { hidden: runStamped, name: runCurrent, running: true });
    await expect(agentIn(runClaim, runId)).toContainText(`${runCurrent} (for alice)`);
    await page.goto(`/issues/${seeded.stopIssue}`);
    await expectAgent(page.getByTestId("issue-claim"), stopId, {
      name: stopStamped,
      running: false,
    });

    await page.goto(`/issues/${seeded.runIssue}/conversation`);
    await expectAgent(messageTurn(page, seeded.runMessage), runId, {
      hidden: runStamped,
      name: runCurrent,
      running: true,
    });
    await expectAgent(messageTurn(page, seeded.stopMessage), stopId, {
      name: stopStamped,
      running: false,
    });
    await expectAgent(messageTurn(page, seeded.untitledMessage), untitledId, {
      name: untitledShort,
      running: false,
    });

    await page.goto("/");
    for (const [askId, id, name, running] of [
      [seeded.runAsk, runId, runCurrent, true],
      [seeded.stopAsk, stopId, stopStamped, false],
    ] as const) {
      const card = await askCard(page, askId);
      await expectAgent(card, id, { name, running });
      const live = card.getByRole("link", {
        exact: true,
        name: `Open live conversation with ${name}`,
      });
      await expect(live).toHaveAttribute("href", livePath(id));
      expect(await live.evaluate((link) => link.closest("button") === null)).toBe(true);
      await expect(
        card.getByRole("button", {
          expanded: false,
          name: new RegExp(name.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&")),
        })
      ).toBeVisible();
    }

    await page.goto(`/issues/${seeded.runIssue}/spec`);
    const runThread = await openMarginThread(page, seeded.runComment);
    await expectAgent(runThread, runId, { hidden: runStamped, name: runCurrent, running: true });
    const stopThread = await openMarginThread(page, seeded.stopComment);
    await expectAgent(stopThread, stopId, { name: stopStamped, running: false });
  } finally {
    await alice.close();
  }
});

test("the live link opens that agent's conversation, running or not", async ({ browser }) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  const bylineTrace: string[] = [];
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${seeded.runIssue}`);
    const runLink = agentIn(page.getByTestId("issue-claim"), runId).locator(
      `a[href="${livePath(runId)}"]`
    );
    await expect(runLink).toBeVisible();
    await runLink.click();
    await expect(page).toHaveURL(new RegExp(`${livePath(runId)}$`));
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(runCurrent);

    await page.goto(`/issues/${seeded.runIssue}/spec`);
    await observeStoppedByline(page, seeded.stopComment, bylineTrace).catch((error: unknown) => {
      bylineTrace.push(
        JSON.stringify({ event: "observer-setup-failed", error: String(error).slice(0, 240) })
      );
    });
    const stopThread = await openMarginThread(page, seeded.stopComment);
    const stopLink = agentIn(stopThread, stopId).locator(`a[href="${livePath(stopId)}"]`);
    await expect(stopLink).toBeVisible();
    await stopLink.click();
    await expect(page).toHaveURL(new RegExp(`${livePath(stopId)}$`));
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(stopShort);
  } finally {
    const body =
      bylineTrace.length === 0 ? '{"event":"no-browser-records"}\n' : `${bylineTrace.join("\n")}\n`;
    await test
      .info()
      .attach("stopped-agent-byline.jsonl", { body, contentType: "application/jsonl" })
      .catch(() => process.stdout.write(body));
    await alice.close();
  }
});

// SLOW(>=2s): the seed's session writes, the Conversation loaded, and two polls moved on the
test("the page reads its agents' states together, asks nothing per agent, and shows a rename and a stop without a reload", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const statesReads: URL[] = [];
    const listReads: string[] = [];
    const perAgentReads: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname === "/api/v1/agents/states") {
        statesReads.push(url);
      } else if (url.pathname === "/api/v1/agents") {
        listReads.push(url.pathname);
      } else if (url.pathname.startsWith("/api/v1/agents/")) {
        perAgentReads.push(url.pathname);
      }
    });
    await page.goto(`/issues/${seeded.runIssue}/conversation`);
    const claim = agentIn(page.getByTestId("issue-claim"), runId);
    await expect(claim).toHaveAttribute("data-agent-state", "running");
    await expect(agentIn(messageTurn(page, seeded.stopMessage), stopId)).toHaveAttribute(
      "data-agent-state",
      "not-running"
    );
    await expect(agentIn(messageTurn(page, seeded.untitledMessage), untitledId)).toBeVisible();
    await expect
      .poll(() => statesReads.at(-1)?.searchParams.getAll("id").sort())
      .toEqual([runId, stopId, untitledId].sort());
    expect(listReads).toEqual([]);
    expect(perAgentReads).toEqual([]);

    await setLiveSessions([{ session_id: runId, title: "Running agent (renamed)" }]);
    await page.clock.fastForward(15_000);
    await page.clock.runFor(1);
    await expect(claim).toContainText("Running agent (renamed)");
    await expect(agentIn(messageTurn(page, seeded.runMessage), runId)).toContainText(
      "Running agent (renamed)"
    );
    await setSessionLive(runId, false);
    await page.clock.fastForward(15_000);
    await page.clock.runFor(1);
    const stopped = agentIn(messageTurn(page, seeded.runMessage), runId);
    await expect(stopped).toHaveAttribute("data-agent-state", "not-running");
    await expect(stopped.getByRole("img", { exact: true, name: "Not running" })).toBeVisible();
    expect(listReads).toEqual([]);
    expect(perAgentReads).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("on a phone the ask card's asker reads its whole name beside the live link, and names no turn of the reader's own @phone", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = await askCard(page, seeded.runAsk);
    await expect(card.getByTestId(`turn-${seeded.runAsk}`)).toHaveCount(0);
    await expect(
      card.getByRole("link", { exact: true, name: `Open live conversation with ${runCurrent}` })
    ).toBeVisible();
    const name = card
      .getByRole("button", { expanded: false, name: /Running agent \(current\)/ })
      .locator(`[title="${runCurrent} · ${runId}"]`);
    await expect(name).toHaveText(runCurrent);
    const fits = await name.evaluate((element) => ({
      client: element.clientWidth,
      scroll: element.scrollWidth,
    }));
    expect(fits.scroll, "the asker's name is not cut short").toBeLessThanOrEqual(fits.client);
  } finally {
    await alice.close();
  }
});

async function observeStoppedByline(page: Page, commentId: string, trace: string[]): Promise<void> {
  const prefix = "stopped-agent-byline ";
  page.on("console", (message) => {
    const text = message.text();
    if (text.startsWith(prefix) && trace.length < 41) trace.push(text.slice(prefix.length));
  });
  await page.evaluate(
    ({ commentId, agentId, href, prefix }) => {
      const root = document.getElementById("root") ?? document.body;
      const cardSelector = `[data-margin-item="${CSS.escape(commentId)}"]`;
      const agentSelector = `[data-agent-name="${CSS.escape(agentId)}"]`;
      const linkSelector = `a[href="${CSS.escape(href)}"]`;
      const listeners = new AbortController();
      let entries = 0;
      let lastState = "";
      const emit = (event: string, detail: object) => {
        if (entries > 40) return;
        const row =
          entries++ === 40 ? { event: "truncated" } : { event, ms: performance.now(), ...detail };
        console.debug(prefix + JSON.stringify(row));
      };
      const snapshot = () => {
        const cards = [...root.querySelectorAll(cardSelector)];
        const state = {
          cardCount: cards.length,
          articleCount: cards.filter((card) => card.localName === "article").length,
          cards: cards.slice(0, 4).map((card) => {
            const agents = [...card.querySelectorAll(agentSelector)];
            const [first, ...later] = agents;
            const laterWithExpectedHref = later.filter((agent) => agent.querySelector(linkSelector));
            return {
              expanded: card.getAttribute("aria-expanded"),
              agentCount: agents.length,
              firstState: first?.getAttribute("data-agent-state") ?? null,
              firstHrefs: [...(first?.querySelectorAll("a") ?? [])]
                .slice(0, 4)
                .map((link) => link.getAttribute("href")?.slice(0, 160) ?? null),
              firstHasExpectedHref: Boolean(first?.querySelector(linkSelector)),
              laterWithExpectedHref: laterWithExpectedHref.length,
            };
          }),
        };
        const signature = JSON.stringify(state);
        if (signature === lastState) return;
        lastState = signature;
        emit("card", state);
      };
      const observer = new MutationObserver((records) => {
        for (const { attributeName, oldValue, target } of records) {
          if (
            attributeName === "aria-expanded" &&
            target instanceof Element &&
            target.matches(cardSelector)
          ) {
            emit("expansion", { oldValue, atDelivery: target.getAttribute("aria-expanded") });
          }
        }
        snapshot();
      });
      observer.observe(root, {
        attributeFilter: ["aria-expanded", "data-agent-name", "data-agent-state", "href"],
        attributeOldValue: true,
        childList: true,
        subtree: true,
      });
      const capture = (event: Event) => {
        const target = event.target instanceof Element ? event.target : null;
        const card = target?.closest("[data-margin-item]");
        const button = target?.closest("button") ?? null;
        const link = target?.closest("a");
        const onExpectedCard = card?.matches(cardSelector) === true;
        emit(event.type, {
          target: target?.localName ?? null,
          card: card?.getAttribute("data-margin-item") ?? null,
          expanded: card?.getAttribute("aria-expanded") ?? null,
          onExpectedDisclosure:
            onExpectedCard &&
            button !== null &&
            button === card?.querySelector('button[aria-expanded="false"]'),
          href: link?.getAttribute("href")?.slice(0, 160) ?? null,
        });
        if (
          event.type === "click" &&
          onExpectedCard &&
          link?.matches(`${agentSelector} ${linkSelector}`)
        ) {
          snapshot();
          observer.disconnect();
          listeners.abort();
        }
      };
      for (const type of ["pointerdown", "pointerup", "click"]) {
        window.addEventListener(type, capture, {
          capture: true,
          passive: true,
          signal: listeners.signal,
        });
      }
      emit("start", { commentId, agentId, href });
      snapshot();
    },
    { commentId, agentId: stopId, href: livePath(stopId), prefix }
  );
}
