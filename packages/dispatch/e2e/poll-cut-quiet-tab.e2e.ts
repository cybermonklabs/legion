/** @stack real the sessions are the fake Envoy's registrations, which stamp a new heartbeat on each
 *  read and change while the tab waits, the credential request is the fake broker's pending one,
 *  and every unchanged read must reach the open tab as a 304 through the browser's cache */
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
import { openedTurnThread } from "./editor";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { sidebarInbox } from "./inbox-threads";
import { tmuxPlace } from "./machines";
import { setHidden } from "./shell";
import { expect, test } from "./test";
import { asUser } from "./users";
import {
  AGENTS,
  CREDENTIALS,
  describeReads,
  INBOX,
  INBOX_COUNT,
  pageNow,
  recordWireReads,
  STATES,
  someAnswers,
  type WireReads,
} from "./wire-reads";

const RECORDED = [AGENTS, STATES, INBOX, CREDENTIALS, INBOX_COUNT];
const POLL_MS = 15_000;
const WAIT_MS = 60_000;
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

function agentsAnswers(reads: WireReads, after: number) {
  return [...reads.answers(STATES, after), ...reads.answers(AGENTS, after)];
}

// SLOW(>=2s): a registry of production's size seeded, the issue's Conversation loaded, three polls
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
    const probe = await page.context().newCDPSession(page);
    const lines: string[] = [];
    const urls = new Map<string, string>();
    const began = Date.now();
    const say = (line: string) => lines.push(`${Date.now() - began} ${line}`);
    const header = (headers: Record<string, string>, name: string) =>
      (Object.entries(headers).find(([key]) => key.toLowerCase() === name)?.[1] ?? "none").slice(0, 14);
    await probe.send("Network.enable");
    await probe.send("Runtime.enable");
    probe.on("Network.requestWillBeSent", (event) => {
      if (!/^https?:/.test(event.request.url) || urls.has(event.requestId)) return;
      urls.set(event.requestId, `#${urls.size + 1}`);
      const url = new URL(event.request.url);
      say(`${urls.get(event.requestId)} ${event.request.method} ${url.pathname}${url.search.slice(0, 40)}`);
    });
    probe.on("Network.requestWillBeSentExtraInfo", (event) => {
      if (urls.has(event.requestId)) say(`${urls.get(event.requestId)} asks ${header(event.headers, "if-none-match")}`);
    });
    probe.on("Network.responseReceivedExtraInfo", (event) => {
      if (urls.has(event.requestId)) say(`${urls.get(event.requestId)} answered ${event.statusCode} ${header(event.headers, "etag")}`);
    });
    probe.on("Network.loadingFailed", (event) => {
      if (urls.has(event.requestId)) say(`${urls.get(event.requestId)} failed ${event.errorText} canceled ${event.canceled}`);
    });
    probe.on("Network.loadingFinished", (event) => {
      if (urls.has(event.requestId)) say(`${urls.get(event.requestId)} finished ${event.encodedDataLength} B`);
    });
    probe.on("Network.webSocketClosed", () => say("socket closed"));
    probe.on("Network.webSocketCreated", () => say("socket created"));
    probe.on("Runtime.exceptionThrown", (event) => say(`exception ${event.exceptionDetails.text}`));
    const rate = [1, 2, 4, 8][test.info().repeatEachIndex % 4] ?? 1;
    await probe.send("Emulation.setCPUThrottlingRate", { rate });
    await page.goto(`/issues/${issue.key}/conversation`);

    const reviewerTurn = await openedTurnThread(page, messageTurn(page, reviewed.id));
    for (const agent of [
      agentIn(page.getByTestId("issue-claim"), builder.session_id),
      agentIn(reviewerTurn, reviewer.session_id),
    ]) {
      await expect(agent).toHaveAttribute("data-agent-state", "running");
    }
    await expect
      .poll(() => reads.sent(STATES).at(-1)?.url.searchParams.getAll("id").sort(), {
        message: "the first load: the newest states read names the two drawn sessions",
      })
      .toEqual(drawn);
    await expect(sidebarInbox(page), "the first load: the sidebar's number").toHaveText(
      /^Inbox\s*1$/
    );
    await reads.settle(RECORDED);
    const loaded = reads.mark();
    const afterLoad = lines.length;
    say(`loaded at mark ${loaded}`);

    const from = await pageNow(page);
    for (
      let round = 1;
      agentsAnswers(reads, loaded).length < 3 || reads.answers(CREDENTIALS, loaded).length < 3;
      round += 1
    ) {
      if ((await pageNow(page)) - from >= WAIT_MS) break;
      say(`round ${round} at ${(await pageNow(page)) - from}`);
      await setLiveSessions([builder, reviewer, round % 2 === 1 ? joining : leaving, ...roster]);
      await page.clock.fastForward(POLL_MS);
      await page.clock.runFor(1);
      await reads.settle(RECORDED);
    }

    say("hide");
    await setHidden(page, true);
    await page.clock.fastForward(HIDDEN_MS);
    await page.clock.runFor(1);
    await reads.settle(RECORDED);
    const shown = reads.mark();
    say("show");
    await setHidden(page, false);
    await expect
      .poll(() =>
        Math.min(agentsAnswers(reads, shown).length, reads.answers(INBOX_COUNT, shown).length)
      )
      .toBeGreaterThan(0)
      .catch(() => undefined);
    await reads.settle(RECORDED);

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
    const states = reads.answers(STATES, loaded);
    const odd = states.length !== 4 || recorded.some((read) => read.status !== 304);
    console.log(`PROBE2 rate ${rate} states ${states.map((read) => read.status).join(",")} ${odd ? "ODD" : "even"}`);
    if (odd || test.info().repeatEachIndex < 4) {
      console.log(lines.slice(Math.max(0, afterLoad - 30)).map((line) => `PROBE2 r${test.info().repeatEachIndex} ${line}`).join("\n"));
    }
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
    someAnswers(reads.answers(INBOX_COUNT, shown), "the count read the show started");
  } finally {
    await alice.close();
  }
});
