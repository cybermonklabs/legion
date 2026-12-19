/** @stack real an open tab of build B is told of build A once A alone serves, loads A at its
 *  next navigation, and is retired when A's retirement timer fires (INFRA-9223). */
import { writeFileSync } from "node:fs";

import { baseUrl, createIssue, createProject } from "./api";
import {
  binaryB,
  entryChunkOf,
  harnessProcessCount,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import { connect, isLiveSocket, isLiveSocketUrl } from "./live-socket-watch";
import { startProcess, stopProcess } from "./process-control";
import type { ProxiedRequest } from "./round-robin-proxy";
import { buildRetiredAfterSeconds, retireTheStoppedBuildIn } from "./seed";
import { expect, type Page, test } from "./test";
import { signIn } from "./users";

/** How long after the row brings B's retirement near (`retireTheStoppedBuildIn`) it retires: long
 *  enough that a socket closed before it was closed by something other than the watch's timer for
 *  that moment, which the row refuses. */
const retiresInSeconds = 15;

/** Why this run cannot run the row, or undefined where it can: it needs two processes and a build
 *  B of this tree's own (its page must read the frame this change adds), whose entry chunk differs
 *  from A's. A run that named the row without them fails, rather than passing on a row it skipped. */
function noTabUpdates(): string | undefined {
  if (harnessProcessCount !== 2) return "the row needs two processes (DISPATCH_E2E_PROCESSES=2)";
  if (binaryB !== undefined) {
    return "Dispatch B runs a previous release, whose page reads no update_available";
  }
  if (entryChunkOf(webDistOf("a")) === entryChunkOf(webDistOf("b"))) {
    return "B serves A's dist; name a second build of this tree in DISPATCH_E2E_WEB_DIST_B";
  }
  return undefined;
}

/** Every request the proxy relayed so far, each with the process that answered it. */
async function proxiedRequests(): Promise<ProxiedRequest[]> {
  return (await (await fetch(new URL("/_proxy/requests", baseUrl))).json()) as ProxiedRequest[];
}

/** The entry chunk the page runs, which names the build its document came from. */
function entryOf(page: Page) {
  return page.locator('head > script[type="module"][src^="/assets/"]');
}

// Two builds of this tree serve one database: A, and B, the build a deploy replaces. Two tabs of
// B's page are open, one holding typed text. Every process of B then stops, as the last step of a
// roll does: B deregisters, the registry notifies every process (migration
// 20261217022734_dashboard_builds_notify), and A tells each socket of B's page which build it serves
// (`update_available`, `api/dashboard_build_watch.go`). The tabs show the notice, and the next move
// of one of them inside the app is a full load of A's page (`DeploymentRouter`). The row then moves
// B's registry stamps back so B retires 15 s later rather than ten minutes later
// (`retireTheStoppedBuildIn`, which notifies every process again): A's build watch sets its timer
// for that moment, and when it fires A closes the other tab's socket with 4002 and answers its
// requests `410 BUILD_RETIRED`; that tab, in front of its reader and holding typed text, keeps the
// text and offers Reload rather than reloading.
// SLOW(>=2s): a real stop of Dispatch B and 15 s for A's retirement timer.
test("an open tab of the replaced build is told at once, moves at its next navigation, and is retired by the timer, keeping its typing", async ({
  browser,
}, testInfo) => {
  const refused = noTabUpdates();
  if (refused !== undefined) throw new Error(`the tab-updates row cannot run: ${refused}`);
  test.setTimeout(150_000);
  const entryA = entryChunkOf(webDistOf("a"));
  const entryB = entryChunkOf(webDistOf("b"));

  const onA = { process: "a" } as const;
  await createProject({ key: "TAB", name: "Tab updates" }, onA);
  const issue = await createIssue({ project: "TAB", title: "An open tab" }, onA);

  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: "b" }]);
  await signIn(context, "alice");
  const timeline: { at: number; what: string }[] = [];
  const note = (what: string) => timeline.push({ at: Date.now(), what });
  let stopped = false;
  try {
    // The tab that moves: B's page, its live socket's frames recorded whole.
    const moving = await context.newPage();
    const frames: { type: string; live?: string }[] = [];
    moving.on("websocket", (socket) => {
      if (!isLiveSocket(socket)) return;
      socket.on("framereceived", ({ payload }) => {
        frames.push(JSON.parse(String(payload)) as { type: string; live?: string });
      });
    });
    await moving.goto(`/issues/${issue.key}/conversation`);
    await expect(entryOf(moving), "the moving tab runs B's page").toHaveAttribute("src", entryB);
    await expect.poll(() => frames.some((frame) => frame.type === "events_start")).toBe(true);

    // The tab that is retired: B's page, a draft typed in its composer, its live socket's close
    // codes recorded.
    const typing = await context.newPage();
    const closes: (number | undefined)[] = [];
    await typing.routeWebSocket(isLiveSocketUrl, (route) => {
      const opened = closes.push(undefined) - 1;
      connect(route, (code) => {
        closes[opened] = code;
      });
    });
    await typing.goto(`/issues/${issue.key}/conversation`);
    await expect(entryOf(typing), "the typing tab runs B's page").toHaveAttribute("src", entryB);
    const composer = typing
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const draft = "A comment typed while Dispatch is replaced";
    await composer.fill(draft);
    expect(
      frames.filter((frame) => frame.type === "update_available"),
      "nothing told while B serves"
    ).toEqual([]);

    // Every process of B stops.
    stopped = true;
    note("stop B");
    await stopProcess("b");
    note("B stopped");

    // 1. The moving tab is told which build A alone serves, within seconds, and shows the notice.
    await expect
      .poll(() => frames.find((frame) => frame.type === "update_available"), { timeout: 15_000 })
      .toEqual({ live: entryA, type: "update_available" });
    note("update_available reached the moving tab");
    await expect(moving.getByRole("status", { name: "A new version is available" })).toBeVisible();
    note("the moving tab shows the notice");

    // 2. Its next move inside the app loads A's page in full: a new document, from A.
    const mark = (await proxiedRequests()).length;
    await moving
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { exact: true, name: "Settings" })
      .click();
    await expect(moving).toHaveURL(/\/settings$/);
    await expect(entryOf(moving), "the next navigation loaded A's page").toHaveAttribute(
      "src",
      entryA
    );
    note("the moving tab's next navigation loaded A's page");
    expect(
      (await proxiedRequests())
        .slice(mark)
        .filter((request) => request.method === "GET" && request.path === "/settings")
        .map((request) => request.upstream),
      "a document request for the next page, answered by A"
    ).toEqual(["a"]);

    // 3. B's retirement is brought to 15 s from now. A's watch sets its timer for that moment, and
    // when it fires A closes the typing tab's socket as retired, and answers a request that names
    // B's build 410 BUILD_RETIRED.
    await retireTheStoppedBuildIn(retiresInSeconds);
    const retiring = Date.now();
    note(
      `B's retirement brought to ${retiresInSeconds} s from now (of ${buildRetiredAfterSeconds})`
    );
    await expect
      .poll(() => closes.includes(4002), {
        intervals: [250],
        timeout: (retiresInSeconds + 30) * 1_000,
      })
      .toBe(true);
    const closedAfter = Date.now() - retiring;
    note("A closed the typing tab's live socket with 4002");
    expect(
      closedAfter,
      "the socket closed at the retirement the watch's timer waits for, not before it"
    ).toBeGreaterThanOrEqual((retiresInSeconds - 3) * 1_000);
    const refusal = await typing.evaluate(async (build) => {
      const response = await fetch("/api/v1/projects", {
        headers: { "Dispatch-Web-Build": build },
      });
      return { body: (await response.json()) as { code?: string }, status: response.status };
    }, entryB);
    expect(refusal).toMatchObject({ body: { code: "BUILD_RETIRED" }, status: 410 });
    note("a request naming B's build was answered 410 BUILD_RETIRED");

    // 4. The typing tab, in front of its reader with text in its composer, keeps the text and
    // offers Reload; it does not reload.
    const notice = typing.getByRole("status", { name: "A new version is available" });
    await expect(notice).toBeVisible();
    await expect(notice.getByRole("button", { exact: true, name: "Reload" })).toBeVisible();
    await expect(composer).toHaveValue(draft);
    await expect(entryOf(typing), "the typing tab did not reload").toHaveAttribute("src", entryB);
    note("the typing tab kept its draft and offers Reload");

    const start = timeline[0]?.at ?? 0;
    const evidence = timeline.map(({ at, what }) => ({ ms: at - start, what }));
    const record = { entryA, entryB, evidence, retiresInSeconds };
    writeFileSync(testInfo.outputPath("timeline.json"), `${JSON.stringify(record, null, 2)}\n`);
    console.log(JSON.stringify(record));
  } finally {
    await context.close();
    if (stopped) await startProcess("b");
  }
});
