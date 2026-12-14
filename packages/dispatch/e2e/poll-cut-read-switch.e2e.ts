/** @stack real which agents view the browser holds follows its mounted reader and route, and
 *  its full-list reader follows a listener change while scoped views are released */
import { writer } from "./agent-name";
import { expectPane, openColumn, openRow, pane } from "./agent-workspace";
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
  backToList,
  CHOOSER,
  NEW_THREAD,
  newThreadPanel,
  threadRow,
  threadsList,
  threadsPath,
} from "./issue-page-threads";
import { byDeadline, listFrames, listRequests } from "./list-views";
import { activeRosterViews, rosterBody, rosterSubscribes } from "./poll-cut-views";
import { navigateInApp } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";

const pHolder = boxSession("switch-p-holder", "P holder");
const pWriter = boxSession("switch-p-writer", "P writer");
const qHolder = boxSession("switch-q-holder", "Q holder");
const qWriter = boxSession("switch-q-writer", "Q writer");
const workspaceA = boxSession("workspace-a", "Workspace A");
const workspaceB = boxSession("workspace-b", "Workspace B");
const undrawn = Array.from({ length: 250 }, (_, index) =>
  boxSession(`candidate-${index}`, `Undrawn candidate ${index}`)
);

// SLOW(>=2s): a 256-session roster, two issues' threads, a changed full-list view, its scoped
// cursor resumed on close, and closing the active one of two agent workspace views.
test("a page holds the full agents view only while New thread's mention options are open, scoped views otherwise, and a route change starts its ids again", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const p = await createIssue({ project: "CORE", title: "Issue P" });
  const q = await createIssue({ project: "CORE", title: "Issue Q" });
  await Promise.all([patchIssue(p.key, { status: "todo" }), patchIssue(q.key, { status: "todo" })]);
  await setLiveSessions([pHolder, pWriter, qHolder, qWriter, workspaceA, workspaceB, ...undrawn]);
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
    const requests = listRequests(page);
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
    await expect(options).toHaveCount(256);
    await newThreadPanel(page).getByRole("combobox").fill("switch-");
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
    await setLiveSessions([
      pHolder,
      pWriter,
      qHolder,
      { ...qWriter, title: "Q writer renamed" },
      workspaceA,
      workspaceB,
      ...undrawn,
    ]);
    await expect(options.filter({ hasText: "Q writer renamed" })).toHaveCount(1, {
      timeout: Math.max(1, 10_000 - (Date.now() - changed)),
    });
    expect(activeRosterViews(frames).some(({ view }) => "query" in view)).toBe(false);

    // A route restart would conceal candidate names kept by the picker.
    const closed = frames.sockets.sent.length;
    const closedAt = Date.now();
    await page.setViewportSize({ height: 900, width: 900 });
    await backToList(page).click();
    await expect(newThreadPanel(page)).toHaveCount(0);
    await expect(page).toHaveURL(new RegExp(`${threadsPath(p.key)}$`));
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
    const afterClose = rosterSubscribes(frames, closed);
    expect(
      afterClose.flatMap(({ view }) =>
        "query" in view
          ? new URLSearchParams(view.query).getAll("id").filter((id) => !pSessions.includes(id))
          : []
      ),
      "step 3: scoped views name undrawn candidates after the mention options closed"
    ).toEqual([]);
    expect(
      afterClose.flatMap(({ view }) =>
        "query" in view ? new URLSearchParams(view.query).getAll("role") : []
      ),
      "step 3: scoped views name roles the page does not draw"
    ).toEqual([]);
    await page.setViewportSize({ height: 900, width: 1440 });
    await threadRow(page, pMessage.id).getByRole("link").click();
    await expect(newThreadPanel(page)).toHaveCount(0);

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

    // The shell stays mounted, so closing A must release its title's names too.
    const a = { id: workspaceA.session_id, name: workspaceA.title };
    const b = { id: workspaceB.session_id, name: workspaceB.title };
    await navigateInApp(page, `/agents/${b.id}/live`);
    await expectPane(pane(page, "left"), b);
    await navigateInApp(page, `/agents/${a.id}/live`);
    await expectPane(pane(page, "left"), a);
    await expect(pane(page, "left")).toHaveAttribute("data-active-pane", "true");
    await byDeadline(
      "step 5: the active workspace session A reaches its agents view",
      Date.now(),
      30_000,
      () => rosterBody(frames),
      (body) => body.agents.some((row) => row.session_id === a.id) && scopedIds().includes(a.id)
    );
    await openRow(openColumn(page), a)
      .getByRole("button", { exact: true, name: `Close ${a.name}` })
      .click();
    await expect(openRow(openColumn(page), a)).toHaveCount(0);
    await expectPane(pane(page, "left"), b);
    await expect(pane(page, "left")).toHaveAttribute("data-active-pane", "true");
    const returned = frames.sockets.sent.length;
    await navigateInApp(page, threadsPath(p.key));
    await expect(threadRow(page, pMessage.id)).toBeVisible();
    await byDeadline(
      "step 5: issue P's scoped agents view releases the closed workspace session A",
      Date.now(),
      30_000,
      () => rosterBody(frames),
      (body) =>
        pSessions.every((id) => body.agents.some((row) => row.session_id === id)) &&
        pSessions.every((id) => scopedIds().includes(id)) &&
        !scopedIds().includes(a.id)
    );
    const afterReturn = rosterSubscribes(frames, returned);
    expect(afterReturn.length, "step 5: scoped subscribes after returning to P").toBeGreaterThan(0);
    expect(
      afterReturn.flatMap(({ view }) =>
        "query" in view
          ? new URLSearchParams(view.query).getAll("id").filter((id) => id === a.id)
          : []
      ),
      "step 5: scoped views still name closed workspace session A"
    ).toEqual([]);
    expect(requests).toEqual([]);
    expect(frames.faults).toEqual([]);
  } finally {
    await alice.close();
  }
});
