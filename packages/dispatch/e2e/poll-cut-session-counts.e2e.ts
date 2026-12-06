/** @stack real the sessions are the fake Envoy's registrations on one host, the counts each session
 *  carries are the server's own rule over the asks those sessions wrote, and a new ask reaches the
 *  open Agents page as the live socket's event */
import { writer } from "./agent-name";
import { agentRow, openAgents, setLiveSessions, shownAgentRows } from "./agents";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { machineSession, openMachine, THREE_PANE_LAYOUT, tmuxPlace } from "./machines";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";
import { describeReads, recordWireReads } from "./wire-reads";

// c-session-counts (dispatch://INFRA-8052, the Verification document), steps 2 and 3: the Agents
// page and a machine page draw each session's counts from the per-session count read
// (`GET /api/v1/me/asks/by-session`), not from `GET /api/v1/inbox`, and draw what the base drew
// from the Inbox for the same seed:
// - the Asker's question on alice's issue A waits on her: `Needs you 1`, and its pane on the
//   machine page is in `needs-you`;
// - the Waiter's question on alice's issue B, which alice answered in its thread, waits on the
//   Waiter: `Waiting on agent 1`; its question on bob's issue C waits on bob, so neither count
//   holds it, yet a search of C's key finds the Waiter, whose open ask names C; its pane is
//   `active`, from its own writes;
// - the Idler wrote nothing: no count, and its pane is `idle`.
// A new question of the Asker's for alice then raises its `Needs you` to 2 on the ask's event.
//
// At the base the Agents page and the machine page read `GET /api/v1/inbox`, so step 2 finds a
// request there on each page. Those findings are soft, so the base run still reads every count
// this row states and fails on them alone.

const INBOX = "/api/v1/inbox";
/** The one host every session reports, in one tmux window of three panes. */
const HOST = "counts-box";
/** Each seeded session: its id, its title and the pane of the window it sits in. */
const asker = { pane: 0, session_id: "019a1c81-6d4b-7e8a-bf39-4a1b5c8d9e81", title: "Asker" };
const waiter = { pane: 1, session_id: "019a1c82-7e5c-7f9b-8a4a-5b2c6d9e0f82", title: "Waiter" };
const idler = { pane: 2, session_id: "019a1c83-8f6d-7a0c-9b5b-6c3d7e0f1a83", title: "Idler" };

/** The seed above; answers the three issues' keys. Each session was seen 30 s before the seed,
 *  taken when the row seeds rather than at the module's scope, which a worker evaluates once. */
async function seedSessionCounts() {
  const lastSeen = Date.now() - 30_000;
  await setLiveSessions(
    [asker, waiter, idler].map(({ pane, session_id, title }) =>
      machineSession(session_id, title, {
        host: HOST,
        lastSeen,
        place: tmuxPlace({ layout: THREE_PANE_LAYOUT, pane_id: `%${pane}`, pane_index: pane }),
      })
    )
  );
  await createProject({ key: "CORE", name: "Core" });
  const a = await createIssue({ project: "CORE", title: "Release order" });
  const b = await createIssue({ project: "CORE", title: "Changelog wording" });
  const c = await createIssue({ project: "CORE", title: "Bob's rollout" }, { login: "bob" });
  await createAsk(a.key, { question: "Which branch ships first?" }, writer(asker.session_id));
  const answered = await createAsk(
    b.key,
    { question: "Should the changelog name the flag?" },
    writer(waiter.session_id)
  );
  await createComment(b.key, { ask_id: answered.id, body: "Name it, with its default." });
  await createAsk(
    c.key,
    { question: "Does the rollout wait for Monday?" },
    writer(waiter.session_id)
  );
  return { a: a.key, c: c.key };
}

/** A session's ask-count pill on the Agents page: `Needs you N` or `Waiting on agent N`. */
function pill(page: Page, sessionId: string, wording: string) {
  return agentRow(page, sessionId).getByRole("link", { name: new RegExp(`^${wording} \\d+$`) });
}

/** The state a session's pane draws on the machine page. */
function paneState(page: Page, sessionId: string) {
  return page.locator(`li[data-agent="${sessionId}"]`).getByTestId("window-pane-state");
}

/** Every frame the page's live socket brings from now on, as text. */
function watchFrames(page: Page): string[] {
  const frames: string[] = [];
  page.on("websocket", (socket) => {
    socket.on("framereceived", ({ payload }) => {
      frames.push(typeof payload === "string" ? payload : payload.toString("utf8"));
    });
  });
  return frames;
}

// SLOW(>=2s): three sessions' asks seeded, the Agents page loaded twice and searched, the machine
// page loaded, and an ask written and its event awaited.
test("the Agents page and a machine page draw each session's counts and issue keys from the per-session read, not the Inbox, and a count rises on an ask's event", async ({
  browser,
}) => {
  const issues = await seedSessionCounts();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const frames = watchFrames(page);
    const reads = await recordWireReads(page);

    // (2) The Agents page: each session's two counts, then the issue-key search, then no Inbox
    // read. The present pills are read first: they come from the same answer as the absent ones.
    await openAgents(page);
    await expect(pill(page, asker.session_id, "Needs you"), "step 2: the Asker's").toHaveText(
      "Needs you 1"
    );
    await expect(
      pill(page, waiter.session_id, "Waiting on agent"),
      "step 2: the Waiter's"
    ).toHaveText("Waiting on agent 1");
    await expect(pill(page, asker.session_id, "Waiting on agent")).toHaveCount(0);
    await expect(pill(page, waiter.session_id, "Needs you")).toHaveCount(0);
    await expect(agentRow(page, idler.session_id)).toBeVisible();
    await expect(pill(page, idler.session_id, "(Needs you|Waiting on agent)")).toHaveCount(0);
    const search = page.getByRole("searchbox", { name: "Search agents" });
    const titles = shownAgentRows(page).locator("h2");
    await search.fill(issues.a);
    await expect(titles, `step 2: a search of ${issues.a}`).toHaveText([asker.title]);
    await search.fill(issues.c);
    await expect(titles, `step 2: a search of ${issues.c}`).toHaveText([waiter.title]);
    await search.fill("");
    await expect(titles).toHaveCount(3);
    await reads.settle([INBOX]);
    expect
      .soft(describeReads(reads.sent(INBOX)), `step 2: requests to ${INBOX} on the Agents page`)
      .toBe("none");

    // The host's machine page: each pane's state, then no Inbox read.
    const machine = reads.mark();
    await openMachine(page, HOST);
    await expect(paneState(page, asker.session_id), "step 2: the Asker's pane").toHaveAttribute(
      "data-state",
      "needs-you"
    );
    await expect(paneState(page, waiter.session_id), "step 2: the Waiter's pane").toHaveAttribute(
      "data-state",
      "active"
    );
    await expect(paneState(page, idler.session_id), "step 2: the Idler's pane").toHaveAttribute(
      "data-state",
      "idle"
    );
    await reads.settle([INBOX]);
    expect
      .soft(
        describeReads(reads.sent(INBOX, machine)),
        `step 2: requests to ${INBOX} on the machine page`
      )
      .toBe("none");

    // (3) Back on the Agents page, a new question of the Asker's for alice raises its count on the
    // ask's event, with no reload. The count reads poll nothing, so only the event can move it.
    await openAgents(page);
    await expect(pill(page, asker.session_id, "Needs you")).toHaveText("Needs you 1");
    await page.evaluate(() => Reflect.set(window, "__pollCutSessionCountsLoad", true));
    const ask = await createAsk(
      issues.a,
      { question: "Which tag does the release take?" },
      writer(asker.session_id)
    );
    await expect
      .poll(() => frames.some((frame) => frame.includes(ask.id)), {
        message: "step 3: the ask's event never reached the page",
      })
      .toBe(true);
    await expect(
      pill(page, asker.session_id, "Needs you"),
      "step 3: the Asker's count after the ask's event"
    ).toHaveText("Needs you 2");
    expect(
      await page.evaluate(() => Reflect.get(window, "__pollCutSessionCountsLoad")),
      "step 3: the page was loaded again"
    ).toBe(true);
  } finally {
    await alice.close();
  }
});
