/** @stack real which agents view the browser holds follows its mounted reader and route, and
 *  its full-list reader follows a listener change while scoped views are released */
import { writer } from "./agent-name";
import { boxSession, setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createMessage,
  createProject,
  mintAgentToken,
  patchIssue,
} from "./api";
import { withIssuePage } from "./issue-page-option";
import {
  CHOOSER,
  NEW_THREAD,
  newThreadPanel,
  threadRow,
  threadsList,
  threadsPath,
} from "./issue-page-threads";
import { byDeadline, listFrames } from "./list-views";
import { activeRosterViews, rosterBody, rosterSubscribes } from "./poll-cut-views";
import { navigateInApp } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";

const pHolder = boxSession("switch-p-holder", "P holder");
const pWriter = boxSession("switch-p-writer", "P writer");
const qHolder = boxSession("switch-q-holder", "Q holder");
const qWriter = boxSession("switch-q-writer", "Q writer");

// SLOW(>=2s): two issues' threads, a full-list reader opened and changed, its scoped cursor
// resumed on close, and the route's replacement session set.
test("a page holds the full agents view only while New thread's mention options are open, scoped views otherwise, and a route change starts its ids again", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const p = await createIssue({ project: "CORE", title: "Issue P" });
  const q = await createIssue({ project: "CORE", title: "Issue Q" });
  await Promise.all([patchIssue(p.key, { status: "todo" }), patchIssue(q.key, { status: "todo" })]);
  await setLiveSessions([pHolder, pWriter, qHolder, qWriter]);
  const token = await mintAgentToken("poll-cut-read-switch", "alice");
  await claimIssue(p.key, { ...writer(pHolder.session_id, pHolder.title), token });
  await claimIssue(q.key, { ...writer(qHolder.session_id, qHolder.title), token });
  const pMessage = await createMessage(
    p.key,
    { body: "P's holder writes." },
    writer(pHolder.session_id, pHolder.title)
  );
  await createMessage(
    p.key,
    { body: "P's writer writes." },
    writer(pWriter.session_id, pWriter.title)
  );
  await createMessage(
    q.key,
    { body: "Q's holder writes." },
    writer(qHolder.session_id, qHolder.title)
  );
  await createMessage(
    q.key,
    { body: "Q's writer writes." },
    writer(qWriter.session_id, qWriter.title)
  );
  const pSessions = [pHolder.session_id, pWriter.session_id].sort();
  const qSessions = [qHolder.session_id, qWriter.session_id].sort();
  const alice = await asUser(browser, "alice");
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const frames = listFrames(page);
    const requests: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (/^\/api\/v[12]\/agents(?:\/states)?$/.test(url.pathname)) requests.push(url.pathname);
    });
    const scopedIds = () =>
      activeRosterViews(frames)
        .flatMap(({ view }) =>
          "query" in view ? new URLSearchParams(view.query).getAll("id") : []
        )
        .sort();
    await page.goto(threadsPath(p.key));
    await expect(threadRow(page, pMessage.id)).toBeVisible();
    await byDeadline(
      "UNKNOWN: issue P's scoped view names its two sessions",
      Date.now(),
      30_000,
      scopedIds,
      (ids) => ids.join() === pSessions.join()
    );
    await expect
      .poll(() =>
        rosterBody(frames)
          .agents.map((row) => row.session_id)
          .sort()
      )
      .toEqual(pSessions);
    expect(activeRosterViews(frames).some(({ view }) => "all" in view)).toBe(false);
    const held = frames.of("agents").at(-1);
    if (held === undefined || held.frame.type === "error")
      throw new Error("UNKNOWN: no scoped cursor");

    const opened = frames.sockets.sent.length;
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    const options = newThreadPanel(page)
      .getByRole("listbox", { exact: true, name: CHOOSER })
      .getByRole("option");
    await expect(options).toHaveCount(4);
    await byDeadline(
      "New thread holds only the full seen view",
      Date.now(),
      5_000,
      () => activeRosterViews(frames).map(({ view }) => view),
      (views) => views.length === 1 && "all" in views[0] && views[0].seen === true
    );
    expect(
      frames.sockets.sent
        .slice(opened)
        .some((frame) => frame.type === "unsubscribe" && frame.sub === held.frame.sub)
    ).toBe(true);
    const full = activeRosterViews(frames)[0];
    if (full === undefined) throw new Error("UNKNOWN: no full agents view");
    const changed = Date.now();
    await setLiveSessions([pHolder, pWriter, qHolder, { ...qWriter, title: "Q writer renamed" }]);
    await expect(options.filter({ hasText: "Q writer renamed" })).toHaveCount(1, {
      timeout: Math.max(1, 10_000 - (Date.now() - changed)),
    });
    expect(activeRosterViews(frames).some(({ view }) => "query" in view)).toBe(false);

    const closed = frames.sockets.sent.length;
    const closedAt = Date.now();
    await threadRow(page, pMessage.id).getByRole("link").click();
    await expect(newThreadPanel(page)).toHaveCount(0);
    await byDeadline(
      "closing New thread restores issue P's scoped view",
      closedAt,
      5_000,
      scopedIds,
      (ids) => ids.join() === pSessions.join()
    );
    const resumed = rosterSubscribes(frames, closed).find(({ view }) => "query" in view);
    expect(
      resumed?.resume,
      "the scoped cursor is retained while the full view is open"
    ).toMatchObject({ seq: held.frame.seq });
    expect(resumed?.resume).toHaveProperty("revs");
    expect(
      frames.sockets.sent
        .slice(closed)
        .some((frame) => frame.type === "unsubscribe" && frame.sub === full.sub)
    ).toBe(true);
    expect(activeRosterViews(frames).some(({ view }) => "all" in view)).toBe(false);

    const moved = frames.sockets.sent.length;
    await navigateInApp(page, threadsPath(q.key));
    await expect(page).toHaveURL(new RegExp(`${threadsPath(q.key)}$`));
    await byDeadline(
      "issue Q replaces the scoped set with only its own sessions",
      Date.now(),
      10_000,
      scopedIds,
      (ids) => ids.join() === qSessions.join()
    );
    for (const { view } of rosterSubscribes(frames, moved)) {
      expect("query" in view).toBe(true);
      if ("query" in view)
        expect(
          new URLSearchParams(view.query).getAll("id").filter((id) => pSessions.includes(id))
        ).toEqual([]);
    }
    await expect
      .poll(() =>
        rosterBody(frames)
          .agents.map((row) => row.session_id)
          .sort()
      )
      .toEqual(qSessions);
    expect(requests).toEqual([]);
    expect(frames.faults).toEqual([]);
  } finally {
    await alice.close();
  }
});
