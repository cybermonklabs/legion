/** @stack real the sessions are the fake Envoy's registrations, which Dispatch's states read and
 *  agents list answer from; which of the two the page polls follows what the page mounts and its
 *  route, on the page's own clock */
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
import { navigateInApp } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";
import {
  AGENTS,
  describeReads,
  moveClockUntil,
  moveClockUntilAnswers,
  recordWireReads,
  STATES,
  type WireRead,
} from "./wire-reads";

// c-read-switch (dispatch://INFRA-8052, the Verification document): a page reads the full agents
// list (`GET /api/v1/agents`) only while a reader of every session is open - here New thread's
// mention options, on the Threads view of the issue page - and never beside the states read
// (`GET /api/v1/agents/states`), which it reads for the sessions it draws the rest of the time; and
// a route change starts the page's set of ids again, so the next issue's reads name its own
// sessions and none of the last one's. The polls run on the page's clock (`moveClockUntil`), and
// each step names the requests it saw; a step that sees none fails with UNKNOWN.

/** The shell's poll, which each step moves the page's clock by. */
const POLL_MS = 15_000;

const pHolder = boxSession("switch-p-holder", "P holder");
const pWriter = boxSession("switch-p-writer", "P writer");
const qHolder = boxSession("switch-q-holder", "Q holder");
const qWriter = boxSession("switch-q-writer", "Q writer");
const workspaceA = boxSession("workspace-a", "Workspace A");
const workspaceB = boxSession("workspace-b", "Workspace B");
const undrawn = Array.from({ length: 250 }, (_, index) =>
  boxSession(`candidate-${index}`, `Undrawn candidate ${index}`)
);

/** Each read's `id` values, one line per read, for a step's message. */
function idsOf(reads: readonly WireRead[]): string[][] {
  return reads.map((read) => read.url.searchParams.getAll("id"));
}

// SLOW(>=2s): seed the roster and two issues, then move polls across the mention picker, issue
// navigation and closing the active one of two agent workspace views.
test("a page reads the full agents list only while New thread's mention options are open, the states of the sessions it draws otherwise, and a route change starts its set of ids again", async ({
  browser,
}) => {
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
  const pSessions = [pHolder.session_id, pWriter.session_id];
  const qSessions = [qHolder.session_id, qWriter.session_id];

  const alice = await asUser(browser, "alice");
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.clock.install();
    const reads = await recordWireReads(page);
    const family = (after: number) =>
      [...reads.sent(STATES, after), ...reads.sent(AGENTS, after)].sort(
        (left, right) => left.seq - right.seq
      );

    // (1) Issue page P, which draws its sessions' names: two states reads, and no full list.
    await page.goto(threadsPath(p.key));
    await expect(threadRow(page, pMessage.id)).toBeVisible();
    await moveClockUntilAnswers(page, reads, {
      after: 0,
      count: 2,
      pathname: STATES,
      stepMs: POLL_MS,
      what: "step 1: two states reads on issue page P",
      withinMs: 2 * POLL_MS,
    });
    console.log(`c-read-switch step 1:\n${describeReads(family(0))}`);
    expect(reads.sent(AGENTS), `step 1: ${describeReads(family(0))}`).toEqual([]);

    // (2) New thread's mention options open: the full list is read, and every request of the
    // agents family sent after the first full-list read is the full list again - no states read.
    const opened = reads.mark();
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    await expect(
      newThreadPanel(page).getByRole("listbox", { exact: true, name: CHOOSER }).getByRole("option")
    ).toHaveCount(256);
    await newThreadPanel(page).getByRole("combobox").fill("switch-");
    await expect(
      newThreadPanel(page).getByRole("listbox", { exact: true, name: CHOOSER }).getByRole("option")
    ).toHaveCount(4);
    const [{ seq: listed }] = await reads.waitForAnswers(
      AGENTS,
      1,
      opened,
      "step 2: the full list read as the mention options open"
    );
    await moveClockUntil(
      page,
      reads,
      {
        failure: () => {
          const seen = family(listed);
          return seen.length === 0
            ? "UNKNOWN: step 2: no request of the agents family after the first full-list read"
            : `step 2: ${seen.length} of 2 requests of the agents family after the first full-list read:\n${describeReads(seen)}`;
        },
        pathnames: [STATES, AGENTS],
        stepMs: POLL_MS,
        withinMs: 3 * POLL_MS,
      },
      () => family(listed).length >= 2
    );
    console.log(`c-read-switch step 2:\n${describeReads(family(opened))}`);
    expect(
      reads.sent(STATES, listed),
      `step 2: a states read while the full list is read:\n${describeReads(family(opened))}`
    ).toEqual([]);

    // (3) Close the options without navigating, so a route restart cannot conceal candidate
    // names kept by the picker. Two states reads must arrive within 40 s, with no full list.
    const closed = reads.mark();
    await page.setViewportSize({ height: 900, width: 900 });
    await backToList(page).click();
    await expect(newThreadPanel(page)).toHaveCount(0);
    await expect(page).toHaveURL(new RegExp(`${threadsPath(p.key)}$`));
    const statesAgain = await moveClockUntil(
      page,
      reads,
      {
        failure: () => {
          const seen = reads.sent(STATES, closed);
          return seen.length === 0
            ? "UNKNOWN: step 3: no states read after the mention options closed"
            : `step 3: ${seen.length} of 2 states reads after the mention options closed:\n${describeReads(seen)}`;
        },
        pathnames: [STATES, AGENTS],
        stepMs: 5_000,
        withinMs: 40_000,
      },
      () => reads.sent(STATES, closed).length >= 2 || reads.sent(AGENTS, closed).length > 0
    ).then(
      () => undefined,
      (error: unknown) => error
    );
    console.log(`c-read-switch step 3:\n${describeReads(family(closed))}`);
    expect(
      reads.sent(AGENTS, closed),
      `step 3: a full list read after the mention options closed:\n${describeReads(family(closed))}`
    ).toEqual([]);
    if (statesAgain !== undefined) throw statesAgain;
    const afterClose = reads.sent(STATES, closed);
    expect(
      idsOf(afterClose)
        .flat()
        .filter((id) => !pSessions.includes(id)),
      `step 3: states reads name undrawn candidates after the mention options closed:\n${describeReads(afterClose)}`
    ).toEqual([]);
    expect(
      [...new Set(idsOf(afterClose).flat())].sort(),
      `step 3: states reads must still name the drawn sessions:\n${describeReads(afterClose)}`
    ).toEqual([...pSessions].sort());
    expect(
      afterClose.flatMap((read) => read.url.searchParams.getAll("role")),
      `step 3: states reads name roles the page does not draw:\n${describeReads(afterClose)}`
    ).toEqual([]);
    await page.setViewportSize({ height: 900, width: 1440 });
    await threadRow(page, pMessage.id).getByRole("link").click();
    await expect(newThreadPanel(page)).toHaveCount(0);

    // (4) Issue page Q, reached inside the app, draws its own sessions: two states reads, whose
    // ids name Q's sessions and none of P's, and no full list.
    const moved = reads.mark();
    await navigateInApp(page, threadsPath(q.key));
    await expect(page).toHaveURL(new RegExp(`${threadsPath(q.key)}$`));
    // The wait stops early at a read that names P's sessions, so such a read fails the step on
    // what it names rather than on the count.
    const namesP = () =>
      idsOf(reads.sent(STATES, moved))
        .flat()
        .some((id) => pSessions.includes(id));
    const statesOnQ = await moveClockUntil(
      page,
      reads,
      {
        failure: () => {
          const seen = reads.sent(STATES, moved);
          return seen.length === 0
            ? "UNKNOWN: step 4: no states read on issue page Q"
            : `step 4: ${seen.length} of 2 states reads on issue page Q:\n${describeReads(seen)}`;
        },
        pathnames: [STATES, AGENTS],
        stepMs: POLL_MS,
        withinMs: 2 * POLL_MS,
      },
      () => reads.sent(STATES, moved).length >= 2 || namesP()
    ).then(
      () => undefined,
      (error: unknown) => error
    );
    const onQ = reads.sent(STATES, moved);
    console.log(`c-read-switch step 4:\n${describeReads(family(moved))}`);
    expect(
      idsOf(onQ)
        .flat()
        .filter((id) => pSessions.includes(id)),
      `step 4: issue page Q's states reads name P's sessions:\n${describeReads(onQ)}`
    ).toEqual([]);
    if (statesOnQ !== undefined) throw statesOnQ;
    expect(
      [...new Set(idsOf(onQ).flat())].sort(),
      `step 4: issue page Q's states reads:\n${describeReads(onQ)}`
    ).toEqual(qSessions.sort());
    expect(reads.sent(AGENTS, moved), `step 4: ${describeReads(family(moved))}`).toEqual([]);

    // (5) The shell stays mounted while its active view closes. The next route must not retain
    // the closed session through the shell's former title.
    const a = { id: workspaceA.session_id, name: workspaceA.title };
    const b = { id: workspaceB.session_id, name: workspaceB.title };
    await navigateInApp(page, `/agents/${b.id}/live`);
    await expectPane(pane(page, "left"), b);
    const viewingA = reads.mark();
    await navigateInApp(page, `/agents/${a.id}/live`);
    await expectPane(pane(page, "left"), a);
    await expect(pane(page, "left")).toHaveAttribute("data-active-pane", "true");
    await moveClockUntil(
      page,
      reads,
      {
        failure: () =>
          `UNKNOWN: step 5: no states read names the active workspace session A:\n${describeReads(family(viewingA))}`,
        pathnames: [STATES, AGENTS],
        stepMs: POLL_MS,
        withinMs: 2 * POLL_MS,
      },
      () => idsOf(reads.sent(STATES, viewingA)).flat().includes(a.id)
    );
    console.log(`c-read-switch step 5, active A:\n${describeReads(family(viewingA))}`);
    await openRow(openColumn(page), a)
      .getByRole("button", { exact: true, name: `Close ${a.name}` })
      .click();
    await expect(openRow(openColumn(page), a)).toHaveCount(0);
    await expectPane(pane(page, "left"), b);
    await expect(pane(page, "left")).toHaveAttribute("data-active-pane", "true");
    const returned = reads.mark();
    await navigateInApp(page, threadsPath(p.key));
    await expect(threadRow(page, pMessage.id)).toBeVisible();
    await moveClockUntil(
      page,
      reads,
      {
        failure: () =>
          `UNKNOWN: step 5: fewer than two states reads after returning to P:\n${describeReads(family(returned))}`,
        pathnames: [STATES, AGENTS],
        stepMs: POLL_MS,
        withinMs: 2 * POLL_MS,
      },
      () => reads.sent(STATES, returned).length >= 2
    );
    const afterReturn = reads.sent(STATES, returned);
    console.log(`c-read-switch step 5, returned to P:\n${describeReads(family(returned))}`);
    expect(
      idsOf(afterReturn)
        .flat()
        .filter((id) => id === a.id),
      `step 5: states reads still name closed workspace session A:\n${describeReads(afterReturn)}`
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});
