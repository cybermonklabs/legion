/** @stack real a production-sized listener roster changes outside the two sessions drawn by
 *  the page, while live views must send no unchanged list body and no list HTTP read */
import { randomUUID } from "node:crypto";

import { agentIn, messageTurn, writer } from "./agent-name";
import { boxSession, type FakeSession, setLiveSessions } from "./agents";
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
import { atLeastOne, byDeadline, listFrames, quietFor } from "./list-views";
import { tmuxPlace } from "./machines";
import { activeRosterViews, nextRosterRead, rosterBody, rosterReads } from "./poll-cut-views";
import { setHidden } from "./shell";
import { expect, test } from "./test";
import { asUser } from "./users";
import {
  AGENTS,
  CREDENTIALS,
  describeReads,
  INBOX,
  recordWireReads,
  STATES,
  WAITING_COUNT,
} from "./wire-reads";

const LIST_READS = [AGENTS, STATES, INBOX, CREDENTIALS];
const HIDDEN_MS = 31_000;
const ROSTER_SIZE = 1_565;
const session = (number: number, title: string): FakeSession =>
  boxSession(`00000000-0000-4000-8000-00000000000${number}`, title, {
    dir: `/srv/quiet-${number}`,
  });
const builder = session(1, "Builder");
const reviewer = session(2, "Reviewer");
const leaving = session(3, "Leaves unseen");
const joining = session(4, "Joins unseen");

/** Every undrawn row still carries the fields a production listener would have returned. */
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

// SLOW(>=2s): three real listener refreshes over a production-sized roster, each with an observed
// quiet frame window, followed by the page-clock hide and the views' resume deltas.
test("a quiet issue page sends zero list HTTP reads and receives no unchanged list frame across heartbeats, unseen joins and leaves, and resumes on show", async ({
  browser,
}) => {
  test.setTimeout(90_000);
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
    const frames = listFrames(page);
    const reads = await recordWireReads(page);
    await page.goto(`/issues/${issue.key}/conversation`);
    for (const agent of [
      agentIn(page.getByTestId("issue-claim"), builder.session_id),
      agentIn(messageTurn(page, reviewed.id), reviewer.session_id),
    ])
      await expect(agent).toHaveAttribute("data-agent-state", "running");
    await byDeadline(
      "UNKNOWN: the scoped view names the two drawn sessions",
      Date.now(),
      30_000,
      () => activeRosterViews(frames),
      (views) =>
        views.length === 1 &&
        "query" in views[0].view &&
        new URLSearchParams(views[0].view.query).getAll("id").sort().join() === drawn.join()
    );
    expect(
      rosterBody(frames)
        .agents.map((row) => row.session_id)
        .sort()
    ).toEqual(drawn);
    await expect(sidebarInbox(page)).toHaveText(/^Inbox\s*1$/);
    atLeastOne(frames.of("credential_requests").length, "the initial credential view's frames");
    const loaded = reads.mark();
    const baseline = {
      agents: frames.of("agents").length,
      credentials: frames.of("credential_requests").length,
    };

    for (let round = 1; round <= 3; round += 1) {
      const source = await rosterReads();
      const changed = Date.now();
      await setLiveSessions([builder, reviewer, round % 2 === 1 ? joining : leaving, ...roster]);
      await nextRosterRead(source, changed);
      // A view the refresher's read moved reads again once no mark has come for 250 ms, and sends
      // its delta then: 1 s holds that wait, the read and the frame's way to the tab.
      await quietFor(
        `round ${round}: heartbeats and undrawn sessions send no list delta`,
        1_000,
        () => ({
          agents: frames.of("agents").length,
          credentials: frames.of("credential_requests").length,
        }),
        (counts) => counts.agents === baseline.agents && counts.credentials === baseline.credentials
      );
    }
    const hiddenAt = frames.sockets.sent.length;
    const oldSubs = activeRosterViews(frames).map((frame) => frame.sub);
    atLeastOne(oldSubs.length, "the roster views the page holds before it hides");
    await setHidden(page, true);
    await page.clock.fastForward(HIDDEN_MS);
    await page.clock.runFor(1);
    await byDeadline(
      "the hidden page releases its roster view",
      Date.now(),
      5_000,
      () =>
        oldSubs.every((sub) =>
          frames.sockets.sent
            .slice(hiddenAt)
            .some((frame) => frame.type === "unsubscribe" && frame.sub === sub)
        ),
      Boolean
    );
    const shown = reads.mark();
    const shownAt = Date.now();
    await setHidden(page, false);
    await page.clock.runFor(1);
    for (const kind of ["agents", "credential_requests"] as const) {
      await byDeadline(
        `UNKNOWN: the shown ${kind} view answers its resume`,
        shownAt,
        5_000,
        () => frames.of(kind).filter((frame) => frame.at >= shownAt),
        (taken) => taken.length === 1 && taken[0]?.frame.type === "delta"
      );
    }
    await reads.waitForAnswers(
      WAITING_COUNT,
      1,
      shown,
      "the shown count read's conditional answer"
    );
    await reads.settle([WAITING_COUNT]);
    const counted = reads.answers(WAITING_COUNT, loaded);
    atLeastOne(counted.length, "conditional count answers after load");
    for (const answer of counted) {
      expect(answer.status, describeReads([answer])).toBe(304);
      expect(answer.bytes, describeReads([answer])).toBeLessThan(1024);
    }
    for (const pathname of LIST_READS) expect(reads.sent(pathname), pathname).toEqual([]);
    await expect(sidebarInbox(page)).toHaveText(/^Inbox\s*1$/);
    expect(frames.faults).toEqual([]);
    console.log(
      JSON.stringify({
        check: "c-quiet-tab",
        listHttp: 0,
        quietListDeltas: 0,
        resumeFrames: {
          agents: frames.of("agents").length - baseline.agents,
          credentials: frames.of("credential_requests").length - baseline.credentials,
        },
        countReads: counted.map(({ status, bytes }) => ({ status, bytes })),
      })
    );
  } finally {
    await alice.close();
  }
});
