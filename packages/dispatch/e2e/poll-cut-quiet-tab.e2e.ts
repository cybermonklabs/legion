/** @stack real the sessions are the fake Envoy's registrations, which stamp a new heartbeat on each
 *  read and change while the tab waits, the credential request is the fake broker's pending one,
 *  and every unchanged read must reach the open tab as a 304 through the browser's cache */
import { randomUUID } from "node:crypto";

import { agentIn, messageTurn, writer } from "./agent-name";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createMessage,
  createProject,
  mintAgentToken,
  patchIssue,
} from "./api";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { sidebarInbox } from "./inbox-threads";
import { tmuxPlace } from "./machines";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";
import { describeReads, pageNow, recordWireReads, someAnswers, type WireReads } from "./wire-reads";

// c-quiet-tab (dispatch://INFRA-8052, the Verification document): a quiet tab costs almost no
// bytes. An issue page draws two sessions, which the fake listener stamps with a new heartbeat on
// every read, beside a registry as large as production's that the page draws none of. After the
// first load, while one session the page does not draw joins and another leaves before each poll,
// the row waits for three answers of the agents reads and three of the credential list on the
// page's clock, then hides the tab past TanStack's 30 s `staleTime` and shows it again, which
// refetches every stale read. It prints one JSON line of the answers and wire bytes of each read
// it records - the agents reads, the Inbox, the credential list and the count read - before it
// judges them: at least two answers each on the agents reads and the credential list, and every
// answer a 304 of under 1 KB.
//
// At the base the page polls the whole agents list, a 200 of every session's row each time, which
// a heartbeat changes even where nobody joins or leaves.

const AGENTS = "/api/v1/agents";
const STATES = "/api/v1/agents/states";
const INBOX = "/api/v1/inbox";
const CREDENTIALS = "/api/v1/credential-requests";
const WAITING_COUNT = "/api/v1/me/asks/waiting-count";
/** Every read the check records after the first load. */
const RECORDED = [AGENTS, STATES, INBOX, CREDENTIALS, WAITING_COUNT];
/** The shell's poll of the agents reads and the credential list. */
const POLL_MS = 15_000;
/** How far the page's clock may move while the row waits for its answers: the check's 60 s. */
const WAIT_MS = 60_000;
/** How long the tab stays hidden on the page's clock: past the default `staleTime` of 30 s
 *  (`api/query-client.ts`), since TanStack refetches only a stale read on focus. */
const HIDDEN_MS = 31_000;
/** The undrawn sessions: as many as production's registry listed (1,565 and 1,568 sessions in two
 *  reads of 2026-12-05, the spec's Problem). */
const ROSTER_SIZE = 1_565;

/** A session with no `last_seen`, so the fake listener stamps each read's own time on it
 *  (`asSeen`, `fake-envoy.ts`): a heartbeat on every read. Its id sorts before every id of the
 *  roster (random UUIDs), so with the states read changed to answer every session, the check's
 *  negative control, its first page of 100, in id order, still holds the four sessions below: the
 *  page still draws the drawn ones, and a join or a leave changes that page. */
const session = (number: number, title: string): FakeSession => ({
  capabilities: ["aside", "btw"],
  dir: `/srv/quiet-${number}`,
  machine_id: "box-1",
  roles: [],
  session_id: `00000000-0000-4000-8000-00000000000${number}`,
  title,
});
/** Drawn: the claim's holder and a message's writer. */
const builder = session(1, "Builder");
/** Drawn: a message's writer. */
const reviewer = session(2, "Reviewer");
/** Not drawn: listed when the page loads, and gone and back on alternate polls. */
const leaving = session(3, "Leaves unseen");
/** Not drawn: joins and leaves on alternate polls. */
const joining = session(4, "Joins unseen");

/** `ROSTER_SIZE` sessions the page does not draw, each with the fields a production row carries -
 *  a title, a directory, a machine and a tmux pane - so the base's whole list is about as long on
 *  the wire as production's. */
function undrawnRoster(): FakeSession[] {
  return Array.from({ length: ROSTER_SIZE }, (_, index) => {
    const issue = `INFRA-${4000 + index}`;
    return {
      capabilities: ["aside", "btw", "steer"],
      dir: `/workspaces/cybermonklabs/legion/${issue.toLowerCase()}`,
      machine_id: `legion-pod-${(index * 7919) % 211}`,
      roles: [],
      session_id: randomUUID(),
      title: `${issue} ${["planner", "implementer", "tester", "reviewer"][index % 4]} for ${["the Inbox count", "the agents roster", "a stale credential", "the margin's asks", "the project pill"][index % 5]}`,
      tmux_place: tmuxPlace({
        pane_id: `%${index}`,
        pane_index: index % 4,
        session_name: `legion-${index % 13}`,
        window_id: `@${index}`,
        window_index: index % 9,
        window_name: issue.toLowerCase(),
      }),
    };
  });
}

/** Hides or shows the tab as a reader's switch of tabs does: `document.visibilityState` and the
 *  `visibilitychange` event TanStack's focus manager reads, as `question-map-load.e2e.ts` does. */
async function setHidden(page: Page, hidden: boolean): Promise<void> {
  await page.evaluate((hide) => {
    if (hide) {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    } else {
      Reflect.deleteProperty(document, "visibilityState");
    }
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  }, hidden);
}

/** The answers of the agents reads after `after`: the states read's, or the whole list's. */
function agentsAnswers(reads: WireReads, after: number) {
  return [...reads.answers(STATES, after), ...reads.answers(AGENTS, after)];
}

// SLOW(>=2s): a registry of production's size seeded, the issue's Conversation loaded, three polls
// moved on the page's clock, and the tab hidden and shown.
test("a quiet issue page receives no body: every agents, credential and count read after its first load answers 304 under 1 KB, across heartbeats, joins, leaves and a hide", async ({
  browser,
}) => {
  const roster = undrawnRoster();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Quiet tab" });
  await patchIssue(issue.key, { status: "todo" });
  await setLiveSessions([builder, reviewer, leaving, ...roster]);
  const token = await mintAgentToken("poll-cut-quiet-tab", "alice");
  await claimIssue(issue.key, { ...writer(builder.session_id, builder.title), token });
  await createMessage(
    issue.key,
    { body: "The builder's note." },
    writer(builder.session_id, builder.title)
  );
  const reviewed = await createMessage(
    issue.key,
    { body: "The reviewer's note." },
    writer(reviewer.session_id, reviewer.title)
  );
  await setPendingCredentialRequests([
    {
      approve_url: "https://secrets.internal.example/approve/record-quiet",
      approver: "alice",
      dispatch_scopes: null,
      identifiers: ["QUIET_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-quiet",
      requested_at: new Date().toISOString(),
      session: { enrollment: null, request: null },
    },
  ]);
  const drawn = [builder.session_id, reviewer.session_id].sort();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const reads = await recordWireReads(page);
    await page.goto(`/issues/${issue.key}/conversation`);

    // The first load: both sessions drawn running, the newest agents read naming both of them
    // (the base's names none: it reads the whole list), and the sidebar's number, which waits on
    // the credential list and the count read (the base's, on the Inbox), drawn.
    for (const agent of [
      agentIn(page.getByTestId("issue-claim"), builder.session_id),
      agentIn(messageTurn(page, reviewed.id), reviewer.session_id),
    ]) {
      await expect(agent).toHaveAttribute("data-agent-state", "running");
    }
    await expect
      .poll(
        () => {
          const newest = [...reads.sent(STATES), ...reads.sent(AGENTS)]
            .sort((left, right) => left.seq - right.seq)
            .at(-1);
          return newest?.url.pathname === AGENTS
            ? drawn
            : newest?.url.searchParams.getAll("id").sort();
        },
        { message: "the first load: the newest agents read names the two drawn sessions" }
      )
      .toEqual(drawn);
    await expect(sidebarInbox(page), "the first load: the sidebar's number").toHaveText(
      /^Inbox\s*1$/
    );
    await reads.settle(RECORDED);
    const loaded = reads.mark();

    // Polls on the page's clock until three answers of each are in, or 60 s. Before each, one
    // session the page does not draw joins and another leaves, and the drawn ones' heartbeats move
    // on every read of the listener.
    const from = await pageNow(page);
    for (
      let round = 1;
      (agentsAnswers(reads, loaded).length < 3 || reads.answers(CREDENTIALS, loaded).length < 3) &&
      (await pageNow(page)) - from < WAIT_MS;
      round += 1
    ) {
      await setLiveSessions([builder, reviewer, round % 2 === 1 ? joining : leaving, ...roster]);
      await page.clock.fastForward(POLL_MS);
      // TanStack's notifyManager batches its delivery on a zero-delay page timer.
      await page.clock.runFor(1);
      await reads.settle(RECORDED);
    }

    // Hidden past the stale time, then shown, which refetches each stale read.
    await setHidden(page, true);
    await page.clock.fastForward(HIDDEN_MS);
    await page.clock.runFor(1);
    await reads.settle(RECORDED);
    const shown = reads.mark();
    await setHidden(page, false);
    await expect
      .poll(() => agentsAnswers(reads, shown).length)
      .toBeGreaterThan(0)
      .catch(() => undefined);
    await reads.settle(RECORDED);

    // The figures, printed before any judgement, so a failing run still reports them.
    const recorded = RECORDED.flatMap((pathname) => reads.answers(pathname, loaded)).sort(
      (left, right) => left.seq - right.seq
    );
    const figures = Object.fromEntries(
      RECORDED.map((pathname) => {
        const answers = reads.answers(pathname, loaded);
        const statuses: Record<string, number> = {};
        for (const read of answers) {
          const status = String(read.status);
          statuses[status] = (statuses[status] ?? 0) + 1;
        }
        const bytes = answers.reduce((sum, read) => sum + (read.bytes ?? 0), 0);
        return [pathname, { answers: answers.length, bytes, statuses }];
      })
    );
    console.log(JSON.stringify({ check: "c-quiet-tab", routes: figures }));
    console.log(`c-quiet-tab: every answer after the first load\n${describeReads(recorded)}`);

    const polled = someAnswers(
      agentsAnswers(reads, loaded),
      "the agents reads after the first load"
    );
    expect(
      polled.length,
      "the answers of the agents reads after the first load"
    ).toBeGreaterThanOrEqual(2);
    const credentials = someAnswers(
      reads.answers(CREDENTIALS, loaded),
      "the credential list after the first load"
    );
    expect(
      credentials.length,
      "the answers of the credential list after the first load"
    ).toBeGreaterThanOrEqual(2);
    expect(
      describeReads(recorded.filter((read) => read.status !== 304 || (read.bytes ?? 0) >= 1024)),
      "the answers after the first load that are not a 304 of under 1 KB"
    ).toBe("none");
    someAnswers(agentsAnswers(reads, shown), "the agents reads the show started");
  } finally {
    await alice.close();
  }
});
