/** @stack real a committed ownerless access-group event reaches the open Conversation through
 *  Dispatch's event relay and live socket, then the browser rereads its source and document maps */
import { writeFileSync } from "node:fs";
import type { DispatchEvent } from "@legion/contracts";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { createComment, createIssue, createPriority, createProject, getIssue } from "./api";
import { isLiveSocket, watchLiveSockets } from "./live-socket-watch";
import { pauseClock } from "./page-clock";
import { sql } from "./psql";
import { expect, test } from "./test";
import { watchTraffic } from "./traffic";

// SLOW(>=2s): settles the corpus ask, opens the real Conversation, and awaits two committed events
// and their browser refreshes through the live socket.
test("an ownerless access-group event refreshes the open comment's source and document question maps", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: fixture("ask").markdown,
    title: "Access changes keep question references current",
  });
  await expect
    .poll(async () =>
      (await getIssue(issue.key)).open_asks?.filter((ask) => ask.block_id === "ask-1").length
    )
    .toBe(1);
  const ask = (await getIssue(issue.key)).open_asks?.find((ask) => ask.block_id === "ask-1");
  if (ask === undefined) throw new Error("The corpus question block has no settled ask");
  const comment = await createComment(
    issue.key,
    { body: "Review #ask-1 before changing access." },
    { login: "bob" }
  );
  const expectedReference = `dispatch://${issue.key}/ask/${ask.id}`;
  const wantedMaps = [`artifact:${issue.primary_artifact_id}`, `comment:${comment.id}`].sort();
  const maps: string[] = [];
  const mapResponses: { key: string; status: number }[] = [];
  const events: { id: string; event: DispatchEvent }[] = [];
  const sockets = watchLiveSockets(page);
  const traffic = watchTraffic(page);
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET" || url.pathname !== "/api/v1/references/questions") return;
    maps.push(`${url.searchParams.get("kind")}:${url.searchParams.get("id")}`);
  });
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (
      response.request().method() !== "GET" ||
      url.pathname !== "/api/v1/references/questions"
    ) {
      return;
    }
    mapResponses.push({
      key: `${url.searchParams.get("kind")}:${url.searchParams.get("id")}`,
      status: response.status(),
    });
  });
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload));
      if (frame.type === "event") events.push({ id: frame.id, event: frame.event });
    });
  });
  const settleMs = BATCH_WINDOW_MS + MIN_REFETCH_INTERVAL_MS + 1;
  const observed: Record<string, unknown> = { wantedMaps };
  try {
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turns).toBeVisible();
    const turn = turns.locator(`[data-turn="comment:${comment.id}"]`);
    await expect(turn, "the seeded comment is mounted in the Conversation").toHaveCount(1);
    await expect(turn).toContainText("Review");
    await expect(turn).toContainText("before changing access.");
    const reference = turn.locator(`a[data-dispatch-ref="${expectedReference}"]`);
    await expect(reference, "the seeded #ask-1 resolves to its corpus ask").toHaveCount(1);
    await expect(reference).toHaveAttribute("href", `/issues/${issue.key}/asks/${ask.id}`);
    await expect(reference).toBeVisible();
    await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
    await expect
      .poll(() => [...new Set(maps)].sort(), "both question-map readers are mounted")
      .toEqual(wantedMaps);
    const ready = await createComment(
      issue.key,
      { body: "The event feed has reached the open Conversation." },
      { login: "bob" }
    );
    await expect
      .poll(() =>
        events.some(
          ({ event }) => event.type === "comment.created" && event.payload.id === ready.id
        )
      )
      .toBe(true);
    await pauseClock(page);
    await page.clock.runFor(settleMs);
    await expect.poll(() => traffic.quietFor(0)).toBe(true);
    await expect(turns.locator(`[data-turn="comment:${ready.id}"]`)).toBeVisible();
    observed.initialMaps = [...maps];
    await page.screenshot({
      path: testInfo.outputPath("access-question-map-before.png"),
      fullPage: true,
    });

    const beforePriority = maps.length;
    const priority = await createPriority(
      { title: "Question-map non-access control" },
      { login: "bob" }
    );
    await expect
      .poll(() =>
        events.some(
          ({ event }) => event.type === "priority.updated" && event.payload.id === priority.id
        )
      )
      .toBe(true);
    await page.clock.runFor(settleMs);
    await expect.poll(() => traffic.quietFor(0)).toBe(true);
    expect(
      maps.slice(beforePriority),
      "an unrelated ownerless event refreshes neither map"
    ).toEqual([]);
    observed.priorityMaps = maps.slice(beforePriority);

    const beforeAccess = maps.length;
    const beforeAccessResponses = mapResponses.length;
    // Access-group writes have no HTTP route. The producer's ownerless row lets the real relay
    // deliver this input without inventing an issue owner or adding a test-only endpoint.
    const inserted = JSON.parse(
      await sql(`
        with logged as (
          insert into events (seq, type, actor, payload, notify, published_at)
          values (0, 'access_group.changed', '{"kind":"user","id":"bob"}'::jsonb,
                  '{"change":"updated","name":"browser-reviewers"}'::jsonb, false, now())
          returning id, issue_key, artifact_id, project_key, seq, type, payload, notify
        )
        select row_to_json(logged)::text from logged
      `)
    ) as {
      id: number;
      issue_key: string | null;
      artifact_id: string | null;
      project_key: string | null;
      seq: number;
      type: string;
      payload: { change: string; name: string };
      notify: boolean;
    };
    expect(inserted).toEqual({
      id: expect.any(Number),
      issue_key: null,
      artifact_id: null,
      project_key: null,
      seq: 0,
      type: "access_group.changed",
      payload: { change: "updated", name: "browser-reviewers" },
      notify: false,
    });
    await expect.poll(() => events.some(({ id }) => id === String(inserted.id))).toBe(true);
    const delivered = events.find(({ id }) => id === String(inserted.id));
    expect(delivered?.event).toMatchObject({
      id: inserted.id,
      issue_key: null,
      type: "access_group.changed",
      payload: { change: "updated", name: "browser-reviewers" },
    });
    expect(delivered?.event.artifact_id ?? null).toBeNull();
    expect(delivered?.event.project ?? "").toBe("");
    observed.inserted = inserted;
    observed.delivered = delivered;
    await page.clock.runFor(settleMs);
    await expect
      .poll(
        () => [...new Set(maps.slice(beforeAccess))].sort(),
        "the access event refreshes both mounted question maps"
      )
      .toEqual(wantedMaps);
    await expect.poll(() => traffic.quietFor(0)).toBe(true);
    observed.accessMaps = maps.slice(beforeAccess);
    expect(
      [
        ...new Set(
          mapResponses
            .slice(beforeAccessResponses)
            .filter(({ status }) => status === 200 || status === 304)
            .map(({ key }) => key)
        ),
      ].sort(),
      "both refreshed question maps receive successful answers"
    ).toEqual(wantedMaps);
    await expect(reference).toHaveCount(1);
    await expect(reference).toBeVisible();
    expect(sockets.opened, "no reconnect can supply a whole-cache refresh").toHaveLength(1);
    expect(sockets.open.size).toBe(1);
    await page.screenshot({
      path: testInfo.outputPath("access-question-map-after.png"),
      fullPage: true,
    });
  } finally {
    observed.maps = maps;
    observed.mapResponses = mapResponses;
    observed.events = events;
    const evidence = testInfo.outputPath("access-question-map.json");
    writeFileSync(evidence, `${JSON.stringify(observed, null, 2)}\n`);
    await testInfo.attach("Access-event question-map reads", {
      contentType: "application/json",
      path: evidence,
    });
  }
});
