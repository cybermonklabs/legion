/** @stack real the sessions are the fake Envoy's registrations, which Dispatch's states read and
 *  agents list answer from; a heartbeat, a join, a leave and a session gone unresponsive must
 *  reach the open page on the page's own poll, as conditional reads through the browser's cache */
import {
  DASHBOARD_ENTRY_CHUNK_PATTERN,
  DISPATCH_WEB_BUILD_HEADER,
} from "@legion/contracts/dispatch-api-limits";

import { agentIn, messageTurn, writer } from "./agent-name";
import { boxSession, setLiveSessions, setSessionLastSeen, setSessionState } from "./agents";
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
  threadsList,
  threadsPath,
} from "./issue-page-threads";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";
import {
  AGENTS,
  describeReads,
  moveClockUntilAnswers,
  recordWireReads,
  STATES,
  someAnswers,
} from "./wire-reads";

// c-roster-states (dispatch://INFRA-8052, the Verification document): a page reads only the agent
// facts it shows, for the sessions it draws. The issue's Conversation draws two sessions - the
// claim's holder and the writer of a message beside it - and reads their states
// (`GET /api/v1/agents/states?id=…`), whose live rows carry no `last_seen`: a heartbeat of a
// drawn session, and a join or a leave of a session the page does not draw, change no answer, so
// the next read is a 304 of a few hundred bytes. A drawn session gone unresponsive changes the
// answer, and the page then draws it unresponsive with when it was last seen. The full list
// (`GET /api/v1/agents`) answers every field of every session, newest heartbeat first, for the
// clients already deployed and for the readers of every session, such as New thread's mention
// options.

/** The fields of each row of `GET /api/v1/agents` (`Agent` in
 *  `packages/contracts/schemas/dispatch-openapi.json`): its eleven required fields, and
 *  `tmux_place` only for a session in a pane, which this row seeds none of. */
const AGENT_LIST_FIELDS = [
  "capabilities",
  "dir",
  "host",
  "last_activity",
  "last_seen",
  "machine_id",
  "open_asks",
  "roles",
  "session_id",
  "state",
  "title",
];

/** A heartbeat that keeps a session inside the listener's live window. */
const HEARTBEAT_MS = 90_000;

/** What a session's state mark says in full: its title on the old issue page, where tooltips
 *  carry it, or its accessible name inside `NoTooltips` (`AgentStateMark`). */
async function markReading(agent: Locator): Promise<string> {
  const mark = agent.getByRole("img").first();
  // Every caller reads this inside `expect.poll`, which asks again until the mark settles.
  return (await mark.getAttribute("title")) ?? (await mark.getAttribute("aria-label")) ?? "";
}

// SLOW(>=2s): the issue's Conversation over five session writes, three polls moved on the page's
// clock, the agents list read from the page, and New thread opened on the Threads view.
test("a page reads the states of the sessions it draws: a heartbeat, a join and a leave answer 304, an unresponsive session is drawn with its seen time, and the full list answers every field of every session", async ({
  browser,
}) => {
  const seeded = Date.now();
  // Each session's heartbeat is fixed at its `last_seen`, so the fake listener answers the same
  // one on every read until a step moves it (`asSeen` stamps a read's own time only on a seed that
  // sets none).
  /** Drawn: the claim's holder and a message's writer. */
  const builder = boxSession("roster-builder", "Builder", { last_seen: seeded - 150_000 });
  /** Drawn: a message's writer. */
  const reviewer = boxSession("roster-reviewer", "Reviewer", { last_seen: seeded - 120_000 });
  /** Not drawn: listed when the page loads, gone in step 2. */
  const leaving = boxSession("roster-leaving", "Leaves unseen", { last_seen: seeded - 30_000 });
  /** Not drawn: listed from step 2. */
  const joining = boxSession("roster-joining", "Joins unseen", { last_seen: seeded - 10_000 });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Roster states" });
  await patchIssue(issue.key, { status: "todo" });
  await setLiveSessions([builder, reviewer, leaving]);
  const token = await mintAgentToken("poll-cut-roster", "alice");
  await claimIssue(issue.key, { ...writer(builder.session_id, builder.title), token });
  const built = await createMessage(
    issue.key,
    { body: "The builder's note." },
    writer(builder.session_id, builder.title)
  );
  const reviewed = await createMessage(
    issue.key,
    { body: "The reviewer's note." },
    writer(reviewer.session_id, reviewer.title)
  );
  const drawn = [builder.session_id, reviewer.session_id].sort();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const reads = await recordWireReads(page);
    await page.goto(`/issues/${issue.key}/conversation`);
    const claimHolder = agentIn(page.getByTestId("issue-claim"), builder.session_id);
    const builderTurn = agentIn(messageTurn(page, built.id), builder.session_id);
    const reviewerTurn = agentIn(messageTurn(page, reviewed.id), reviewer.session_id);

    // (1) The page draws both sessions running, from states reads that name them and no other
    // session, and reads no full list.
    for (const agent of [claimHolder, builderTurn, reviewerTurn]) {
      await expect(agent).toHaveAttribute("data-agent-state", "running");
    }
    await reads.waitForAnswers(STATES, 1, 0, "step 1: the page's states reads");
    const named = () => reads.sent(STATES).at(-1)?.url.searchParams.getAll("id").sort();
    await expect
      .poll(named)
      .toEqual(drawn)
      .catch(() => undefined);
    expect(
      named(),
      `step 1: the states read names the two drawn sessions:\n${describeReads(reads.sent(STATES))}`
    ).toEqual(drawn);
    await reads.settle([STATES]);
    const loaded = someAnswers(reads.answers(STATES), "step 1: the page's states reads");
    console.log(`c-roster-states step 1:\n${describeReads(loaded)}`);
    for (const read of loaded) {
      expect(
        read.url.searchParams.getAll("id").filter((id) => !drawn.includes(id)),
        `step 1: a states read names a session the page does not draw: ${describeReads([read])}`
      ).toEqual([]);
    }
    expect(reads.sent(AGENTS), `step 1: ${describeReads(reads.sent(AGENTS))}`).toEqual([]);

    // (2) Both drawn sessions heartbeat 90 s on, still live; a session the page does not draw
    // leaves and another joins. The mark follows the last write and the end of every states read
    // sent before it, so no read it counts saw the writes half made.
    await setLiveSessions([builder, reviewer, joining]);
    await setSessionLastSeen(builder.session_id, (builder.last_seen ?? seeded) + HEARTBEAT_MS);
    await setSessionLastSeen(reviewer.session_id, (reviewer.last_seen ?? seeded) + HEARTBEAT_MS);
    await reads.settle([STATES]);
    const changed = reads.mark();

    // (3) The next read of either is a 304 of under 1 KB.
    const [next] = await moveClockUntilAnswers(page, reads, {
      after: changed,
      count: 1,
      pathname: STATES,
      stepMs: 15_000,
      what: "step 3: the next states read after the heartbeats, the join and the leave",
      withinMs: 30_000,
    });
    console.log(`c-roster-states step 3:\n${describeReads(reads.sent(STATES, changed))}`);
    expect(reads.sent(AGENTS, changed), "step 3: a read of the full list").toEqual([]);
    expect(next?.status, `step 3: ${describeReads(next === undefined ? [] : [next])}`).toBe(304);
    expect(next?.bytes, `step 3: ${describeReads(next === undefined ? [] : [next])}`).toBeLessThan(
      1024
    );
    // The running sessions are drawn with no seen time, since a live row of the states read carries
    // none (R6's one change of display).
    for (const agent of [claimHolder, reviewerTurn]) {
      await expect.poll(() => markReading(agent)).toBe("Running");
    }

    // (4) The builder goes past the live window: the listener says it is unresponsive, with its
    // last heartbeat six minutes back. The next read is a 200 that carries that heartbeat, and the
    // builder is drawn unresponsive with when it was seen, in its turn and in the claim.
    const lastSeen = Math.floor((Date.now() - 6 * 60_000) / 10) * 10;
    await setSessionLastSeen(builder.session_id, lastSeen);
    await setSessionState(builder.session_id, "unresponsive");
    await reads.settle([STATES]);
    const stalled = reads.mark();
    const [gone] = await moveClockUntilAnswers(page, reads, {
      after: stalled,
      count: 1,
      pathname: STATES,
      stepMs: 15_000,
      what: "step 4: the next states read after the builder went unresponsive",
      withinMs: 30_000,
    });
    console.log(`c-roster-states step 4:\n${describeReads(reads.sent(STATES, stalled))}`);
    if (gone === undefined) throw new Error("UNKNOWN: step 4: no states answer was recorded");
    expect(gone.status, `step 4: ${describeReads([gone])}`).toBe(200);
    const answer = (await reads.body(gone)) as {
      items: { last_seen: number | null; session_id: string; state: string }[];
    };
    expect(answer.items.find((row) => row.session_id === builder.session_id)).toMatchObject({
      last_seen: lastSeen,
      state: "unresponsive",
    });
    for (const agent of [builderTurn, claimHolder]) {
      await expect(agent).toHaveAttribute("data-agent-state", "unresponsive");
      await expect.poll(() => markReading(agent)).toMatch(/^Unresponsive · seen \d+ minutes ago/);
    }

    // (5) `GET /api/v1/agents` asked as a deployed web app asks it (`answered` in `api/client.ts`:
    // the page's credentials, `Dispatch-Trees: 1` and the page's build) answers every session with
    // every field of `Agent`, each with its heartbeat, newest heartbeat first and then by id.
    const listed = await page.evaluate(
      async ({ buildHeader, entryChunk }) => {
        const entry = new RegExp(entryChunk);
        const build =
          [...document.querySelectorAll<HTMLScriptElement>("script[src]")]
            .map((script) => new URL(script.src).pathname)
            .find((path) => entry.test(path)) ?? "";
        const headers = new Headers({ "Dispatch-Trees": "1" });
        if (build !== "") headers.set(buildHeader, build);
        const response = await fetch("/api/v1/agents", { credentials: "same-origin", headers });
        return {
          body: (await response.json()) as Record<string, unknown>[],
          status: response.status,
        };
      },
      { buildHeader: DISPATCH_WEB_BUILD_HEADER, entryChunk: DASHBOARD_ENTRY_CHUNK_PATTERN.source }
    );
    expect(listed.status, "step 5: the agents list's status").toBe(200);
    expect(listed.body.map((row) => row.session_id).sort()).toEqual(
      [builder.session_id, reviewer.session_id, joining.session_id].sort()
    );
    for (const row of listed.body) {
      expect(Object.keys(row).sort(), `step 5: the fields of ${String(row.session_id)}`).toEqual(
        AGENT_LIST_FIELDS
      );
      expect(typeof row.last_seen, `step 5: ${String(row.session_id)}'s last_seen`).toBe("number");
    }
    const ordered = [...listed.body].sort(
      (left, right) =>
        Number(right.last_seen) - Number(left.last_seen) ||
        String(left.session_id).localeCompare(String(right.session_id))
    );
    expect(
      listed.body.map((row) => row.session_id),
      "step 5: newest heartbeat first, then by id"
    ).toEqual(ordered.map((row) => row.session_id));

    // (6) New thread's mention options, a reader of every session, list the three sessions from
    // that list, newest heartbeat first, each with when it was seen.
    await withIssuePage(alice, "alice");
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsPath(issue.key));
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    const options = newThreadPanel(page)
      .getByRole("listbox", { exact: true, name: CHOOSER })
      .getByRole("option");
    const expected = [joining, reviewer, builder];
    await expect(options).toHaveCount(expected.length);
    expect(
      await options.evaluateAll((all) =>
        all.map((option) => option.getAttribute("data-thread-party"))
      ),
      "step 6: the sessions New thread offers, in their order"
    ).toEqual(expected.map((one) => `session:${one.session_id}`));
    for (const [index, one] of expected.entries()) {
      await expect(options.nth(index), `step 6: ${one.title} with its seen time`).toHaveText(
        new RegExp(`^${one.title}.*(just now|\\d+ minutes? ago)$`)
      );
    }
  } finally {
    await alice.close();
  }
});
