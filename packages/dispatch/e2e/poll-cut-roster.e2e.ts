/** @stack real listener changes reach scoped and full browser views; explicit conditional API
 *  requests still prove the supported states and full-roster HTTP contracts */
import {
  DASHBOARD_ENTRY_CHUNK_PATTERN,
  DISPATCH_WEB_BUILD_HEADER,
} from "@legion/contracts/dispatch-api-limits";

import type { AgentStateRow } from "../web/src/api/types";
import { agentIn, messageTurn, writer } from "./agent-name";
import { boxSession, setLiveSessions, setSessionLastSeen, setSessionState } from "./agents";
import {
  baseUrl,
  claimIssue,
  createIssue,
  createMessage,
  createProject,
  mintAgentToken,
  patchIssue,
  userHeaders,
} from "./api";
import { withIssuePage } from "./issue-page-option";
import {
  CHOOSER,
  NEW_THREAD,
  newThreadPanel,
  threadsList,
  threadsPath,
} from "./issue-page-threads";
import { byDeadline, listFrames, quietFor } from "./list-views";
import { activeRosterViews, nextRosterRead, rosterBody, rosterReads } from "./poll-cut-views";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";
import { AGENTS, recordWireReads, STATES } from "./wire-reads";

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
const HEARTBEAT_MS = 90_000;

async function markReading(agent: Locator): Promise<string> {
  const mark = agent.getByRole("img").first();
  // Both callers read this inside expect.poll, which asks again until the mark says what they
  // expect, so one instant's attribute decides nothing for good.
  return (await mark.getAttribute("title")) ?? (await mark.getAttribute("aria-label")) ?? "";
}

// SLOW(>=2s): real listener refreshes deliver a heartbeat and an unresponsive state, then a
// full-list reader opens; the direct API requests retain the route's ETag and ordering checks.
test("a page receives only its drawn sessions' states, ignores heartbeats and unseen joins, draws an unresponsive seen time, and the HTTP roster keeps every field", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  const seeded = Date.now();
  const builder = boxSession("roster-builder", "Builder", { last_seen: seeded - 150_000 });
  const reviewer = boxSession("roster-reviewer", "Reviewer", { last_seen: seeded - 120_000 });
  const leaving = boxSession("roster-leaving", "Leaves unseen", { last_seen: seeded - 30_000 });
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
    const frames = listFrames(page);
    const reads = await recordWireReads(page);
    await page.goto(`/issues/${issue.key}/conversation`);
    const claimHolder = agentIn(page.getByTestId("issue-claim"), builder.session_id);
    const builderTurn = agentIn(messageTurn(page, built.id), builder.session_id);
    const reviewerTurn = agentIn(messageTurn(page, reviewed.id), reviewer.session_id);
    for (const agent of [claimHolder, builderTurn, reviewerTurn])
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
    expect(reads.sent(STATES)).toEqual([]);
    expect(reads.sent(AGENTS)).toEqual([]);

    // Explicit API calls, not browser readers, retain the states route's conditional contract.
    const target = new URL(
      `/api/v1/agents/states?${drawn.map((id) => `id=${id}`).join("&")}`,
      baseUrl
    );
    const headers = await userHeaders();
    const first = await fetch(target, { headers });
    expect(first.status).toBe(200);
    const etag = first.headers.get("ETag");
    if (etag === null) throw new Error("UNKNOWN: the supported states read has no ETag");
    await first.arrayBuffer();
    const before = frames.of("agents").length;
    const source = await rosterReads();
    const changed = Date.now();
    await setLiveSessions([builder, reviewer, joining]);
    await setSessionLastSeen(builder.session_id, (builder.last_seen ?? seeded) + HEARTBEAT_MS);
    await setSessionLastSeen(reviewer.session_id, (reviewer.last_seen ?? seeded) + HEARTBEAT_MS);
    await nextRosterRead(source, changed);
    // A view the refresher's read moved reads again once no mark has come for 250 ms, and sends
    // its delta then: 1 s holds that wait, the read and the frame's way to the tab.
    await quietFor(
      "a scoped view sends no heartbeat or undrawn-session delta",
      1_000,
      () => frames.of("agents").length,
      (count) => count === before
    );
    const unchanged = await fetch(target, { headers: { ...headers, "If-None-Match": etag } });
    expect(unchanged.status).toBe(304);
    expect((await unchanged.arrayBuffer()).byteLength).toBeLessThan(1024);
    for (const agent of [claimHolder, reviewerTurn])
      await expect.poll(() => markReading(agent)).toBe("Running");

    const lastSeen = Math.floor((Date.now() - 6 * 60_000) / 10) * 10;
    const stalled = Date.now();
    await setSessionLastSeen(builder.session_id, lastSeen);
    await setSessionState(builder.session_id, "unresponsive");
    await byDeadline(
      "the view carries the builder's unresponsive state and heartbeat",
      stalled,
      10_000,
      () => rosterBody(frames).agents.find((row) => row.session_id === builder.session_id),
      (row) => row?.state === "unresponsive" && row.last_seen === lastSeen
    );
    const changedRead = await fetch(target, { headers: { ...headers, "If-None-Match": etag } });
    expect(changedRead.status).toBe(200);
    const answer = (await changedRead.json()) as { items: AgentStateRow[] };
    expect(answer.items.find((row) => row.session_id === builder.session_id)).toMatchObject({
      last_seen: lastSeen,
      state: "unresponsive",
    });
    for (const agent of [builderTurn, claimHolder]) {
      await expect(agent).toHaveAttribute("data-agent-state", "unresponsive");
      await expect.poll(() => markReading(agent)).toMatch(/^Unresponsive · seen \d+ minutes ago/);
    }
    expect(reads.sent(STATES)).toEqual([]);
    expect(reads.sent(AGENTS)).toEqual([]);

    // An explicit browser fetch retains the deployed full-list HTTP contract, including build
    // headers and ordering. This intentional request is kept separate from automatic readers.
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
    expect(listed.status).toBe(200);
    expect(listed.body.map((row) => row.session_id).sort()).toEqual(
      [builder.session_id, reviewer.session_id, joining.session_id].sort()
    );
    for (const row of listed.body) {
      expect(Object.keys(row).sort()).toEqual(AGENT_LIST_FIELDS);
      expect(typeof row.last_seen).toBe("number");
    }
    const ordered = [...listed.body].sort(
      (left, right) =>
        Number(right.last_seen) - Number(left.last_seen) ||
        String(left.session_id).localeCompare(String(right.session_id))
    );
    expect(listed.body.map((row) => row.session_id)).toEqual(ordered.map((row) => row.session_id));
    const automatic = reads.mark();
    const navigation = frames.sockets.sent.length;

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
      )
    ).toEqual(expected.map((one) => `session:${one.session_id}`));
    for (const [index, one] of expected.entries())
      await expect(options.nth(index)).toHaveText(
        new RegExp(`^${one.title}.*(just now|\\d+ minutes? ago)$`)
      );
    expect(activeRosterViews(frames, navigation).map((subscription) => subscription.view)).toEqual([
      { all: true, kind: "agents", seen: true },
    ]);
    expect(reads.sent(AGENTS, automatic)).toEqual([]);
    expect(reads.sent(STATES, automatic)).toEqual([]);
    expect(frames.faults).toEqual([]);
  } finally {
    await alice.close();
  }
});
