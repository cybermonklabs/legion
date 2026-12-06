/** @stack real the sessions are the fake Envoy's registrations, which Dispatch's states read and
 *  agents list answer from; which of the two the page polls follows what the page mounts and its
 *  route, on the page's own clock */
import { writer } from "./agent-name";
import { type FakeSession, setLiveSessions } from "./agents";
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
import { expect, test } from "./test";
import { asUser } from "./users";
import {
  describeReads,
  moveClockUntil,
  moveClockUntilAnswers,
  recordWireReads,
  type WireRead,
} from "./wire-reads";

// c-read-switch (dispatch://INFRA-8052, the Verification document): a page reads the full agents
// list (`GET /api/v1/agents`) only while a reader of every session is open - here New thread's
// mention options, on the Threads view of the issue page - and never beside the states read
// (`GET /api/v1/agents/states`), which it reads for the sessions it draws the rest of the time; and
// a route change starts the page's set of ids again, so the next issue's reads name its own
// sessions and none of the last one's. The polls run on the page's clock (`moveClockUntil`), and
// each step names the requests it saw; a step that sees none fails with UNKNOWN.

const STATES = "/api/v1/agents/states";
const AGENTS = "/api/v1/agents";
/** The shell's poll, which each step moves the page's clock by. */
const POLL_MS = 15_000;

const session = (id: string, title: string): FakeSession => ({
  capabilities: ["aside", "btw"],
  dir: `/srv/${id}`,
  machine_id: "box-1",
  roles: [],
  session_id: id,
  title,
});
const pHolder = session("switch-p-holder", "P holder");
const pWriter = session("switch-p-writer", "P writer");
const qHolder = session("switch-q-holder", "Q holder");
const qWriter = session("switch-q-writer", "Q writer");

/** Each read's `id` values, one line per read, for a step's message. */
function idsOf(reads: readonly WireRead[]): string[][] {
  return reads.map((read) => read.url.searchParams.getAll("id"));
}

// SLOW(>=2s): two issues seeded with four sessions' writes, and seven polls moved on the page's
// clock across New thread opened and closed and a move to the second issue.
test("a page reads the full agents list only while New thread's mention options are open, the states of the sessions it draws otherwise, and a route change starts its set of ids again", async ({
  browser,
}) => {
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

    // (2) New thread's mention options open: the full list is read, and from its first answer on
    // the page polls it alone - no states read.
    const opened = reads.mark();
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    await expect(
      newThreadPanel(page).getByRole("listbox", { exact: true, name: CHOOSER }).getByRole("option")
    ).toHaveCount(4);
    const [firstList] = await reads.waitForAnswers(
      AGENTS,
      1,
      opened,
      "step 2: the full list read as the mention options open"
    );
    const listed = firstList?.seq ?? opened;
    await moveClockUntil(
      page,
      reads,
      {
        failure: () => {
          const seen = family(listed);
          return seen.length === 0
            ? "UNKNOWN: step 2: no request of the agents family after the full list's first answer"
            : `step 2: ${seen.length} of 2 requests of the agents family after the full list's first answer:\n${describeReads(seen)}`;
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
    expect(reads.sent(AGENTS, listed).length).toBeGreaterThanOrEqual(2);

    // (3) The mention options close, as a record the reader opens takes the main column from New
    // thread: two states reads within 40 s, and no full list from the close on.
    const closed = reads.mark();
    await threadRow(page, pMessage.id).getByRole("link").click();
    await expect(newThreadPanel(page)).toHaveCount(0);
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
    expect(reads.sent(STATES, closed).length).toBeGreaterThanOrEqual(2);

    // (4) Issue page Q, reached inside the app, draws its own sessions: two states reads, whose
    // ids name Q's sessions and none of P's, and no full list.
    const moved = reads.mark();
    await page.evaluate((to) => {
      window.history.pushState(null, "", to);
      window.dispatchEvent(new PopStateEvent("popstate"));
    }, threadsPath(q.key));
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
  } finally {
    await alice.close();
  }
});
