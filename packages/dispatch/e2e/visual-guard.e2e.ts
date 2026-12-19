/** The visual review's write guard (`e2e/visual-guard.ts`) on pages of a real stack.
 *  The visual rows draw a shared corpus and pass only when the guard stops no writes.
 *  Those rows alone would also pass if the guard let every write through.
 *
 *  The first row plants an API POST, a read mark the seed never wrote, and a typed Yjs update.
 *  It checks that the guard stops and records each write and that a second page reads the
 *  spec unchanged. The server accepts the repeated read mark the row seeded first.
 *  The guard drops the editor's heading-id stamp and counts it as derived, not as a write.
 *
 *  The second row plants an unsupported frame on the live socket and a POST to `/auth/logout`.
 *  It checks that the guard stops and records both. The server does not answer the planted
 *  frame or revoke the session.
 *
 *  These rows run on the full lane: in the merge queue, and on pull requests that select it
 *  under `lane:dispatch_browser`.
 *  They carry no `@pr` tag because the pull-request lane's real-stack budget is already full
 *  (`e2e/__tests__/pull-request-lane.test.ts`).
 *
 *  @stack real the writes the guard must stop go to the real API and the live document room, and a
 *  second page reads the server back */
import { LIVE_SOCKET_WEB_BUILD_PARAM } from "@legion/contracts/dispatch-api-limits";

import {
  baseUrl,
  createIssue,
  createProject,
  getArtifact,
  putDocumentRead,
  sessionCookieName,
} from "./api";
import { documentEditor, typeAtEnd } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";
import { guardSharedCorpus } from "./visual-guard";

const SEEDED_LINE = "The corpus stays as it was seeded.";
const PLANTED_WORDS = "planted words the guard must stop";

// SLOW(>=2s): a sign-in, a document that connects and syncs, a typed edit, and a second page that reads the document back.
test("the visual review's guard lets the seeded read mark through and stops a planted POST, a moved-back read mark and a typed Yjs update, naming each", async ({
  browser,
}) => {
  await createProject({ key: "GUARD", name: "Guard" });
  const issue = await createIssue({
    project: "GUARD",
    spec: `## Guarded\n\n${SEEDED_LINE}\n`,
    title: "Guarded spec",
  });
  const spec = issue.primary_artifact_id ?? "";
  const readMark = `/api/v1/me/documents/${spec}/read`;
  // The spec's read at the version its tab shows, written before the page opens, as the visual
  // seed writes its own spec's (markWhatTheShotPagesRead): the one mark the guard lets through.
  const version = Math.max(...((await getArtifact(spec)).versions ?? []).map((v) => v.number));
  await putDocumentRead(spec, version);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const writes = await guardSharedCorpus(page, { agents: {}, documents: { [spec]: version } });
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText(SEEDED_LINE);
    // The passes: the Spec tab sees its stored read version equals the version it shows and sends
    // no mark of its own, and the editor stamps the heading's id as it loads the spec, which the
    // guard drops as derived rather than naming. Sending the seeded read mark explicitly still
    // passes the guard and the server takes it.
    await expect.poll(() => writes.derived).toBeGreaterThan(0);
    const seededMark = await page.evaluate(
      async ({ target, version: seededVersion }) => {
        try {
          const response = await fetch(target, {
            body: JSON.stringify({ version: seededVersion }),
            headers: { "Content-Type": "application/json" },
            method: "PUT",
          });
          return response.status;
        } catch {
          return "stopped";
        }
      },
      { target: readMark, version }
    );
    expect(seededMark).toBe(200);
    expect(writes.stopped).toEqual([]);

    // A planted POST, as a page that wrote as it drew would send it: stopped before it leaves the
    // browser, and named.
    const planted = await page.evaluate(async (key) => {
      try {
        const response = await fetch(`/api/v1/issues/${key}/comments`, {
          body: JSON.stringify({ body: "planted" }),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        });
        return `answered ${response.status}`;
      } catch {
        return "stopped";
      }
    }, issue.key);
    expect(planted).toBe("stopped");
    expect(writes.stopped).toEqual([
      expect.stringMatching(new RegExp(`^POST /api/v1/issues/${issue.key}/comments `, "u")),
    ]);

    // A read mark the seed never wrote, on the route a seeded one takes: the spec's read moved
    // back to version 0, which the server would take (putDocumentRead). Stopped, and named.
    const movedBack = await page.evaluate(async (target) => {
      try {
        const response = await fetch(target, {
          body: JSON.stringify({ version: 0 }),
          headers: { "Content-Type": "application/json" },
          method: "PUT",
        });
        return `answered ${response.status}`;
      } catch {
        return "stopped";
      }
    }, readMark);
    expect(movedBack).toBe("stopped");
    expect(writes.stopped.slice(1)).toEqual([`PUT ${readMark} {"version":0}`]);

    // A typed edit: the editor's Yjs update is stopped on the document socket, and named.
    await typeAtEnd(page, PLANTED_WORDS);
    await expect(documentEditor(page)).toContainText(PLANTED_WORDS);
    await expect
      .poll(() => writes.stopped.filter((write) => write.startsWith("a Yjs update to document")))
      .not.toEqual([]);
  } finally {
    await alice.close();
  }

  // Bob opens the spec without the guard to check that the server's document has no typed edit.
  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText(SEEDED_LINE);
    await expect(documentEditor(page)).not.toContainText(PLANTED_WORDS);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): A signed-in page opens a live socket and reads a reply from the real server.
test("the visual review's guard stops a planted live-socket frame and a planted sign-in write, naming each", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const writes = await guardSharedCorpus(page, { agents: {}, documents: {} });
    const session = (await alice.cookies()).find((cookie) => cookie.name === sessionCookieName);
    if (session === undefined) throw new Error(`no ${sessionCookieName} cookie after sign-in`);
    const whoami = new URL("/auth/whoami", baseUrl);
    const headers = { Cookie: `${sessionCookieName}=${session.value}` };
    expect((await fetch(whoami, { headers })).status).toBe(200);
    await page.goto("/");

    const frame = JSON.stringify({ sub: "planted-visual-frame", type: "planted-write" });
    const unsubscribeRefusal = "an unsubscribe frame names its sub";
    // The server refuses an unsubscribe with no sub after it reads all earlier frames on this
    // socket. That reply lets the row check for a refusal of the planted frame without a timer.
    const refusals = await page.evaluate(
      async ({ frame, unsubscribeRefusal, webBuildParam }) => {
        const url = new URL("/ws/live", location.href);
        url.searchParams.set(webBuildParam, "dev");
        const socket = new WebSocket(url);
        try {
          const { promise, resolve, reject } = Promise.withResolvers<string[]>();
          const refusals: string[] = [];
          socket.addEventListener("error", () => reject(new Error("the probe socket failed")));
          socket.addEventListener("close", () =>
            reject(new Error("the probe socket closed before the unsubscribe reply"))
          );
          socket.addEventListener("message", ({ data }) => {
            const reply = JSON.parse(String(data)) as { type: string; message?: string };
            if (reply.type !== "error" || reply.message === undefined) return;
            refusals.push(reply.message);
            if (reply.message === unsubscribeRefusal) resolve(refusals);
          });
          socket.addEventListener("open", () => {
            socket.send(frame);
            socket.send(JSON.stringify({ type: "unsubscribe" }));
          });
          return await promise;
        } finally {
          socket.close();
        }
      },
      { frame, unsubscribeRefusal, webBuildParam: LIVE_SOCKET_WEB_BUILD_PARAM }
    );
    const logout = await page.evaluate(async () => {
      try {
        return (await fetch("/auth/logout", { method: "POST" })).status;
      } catch {
        return "stopped";
      }
    });

    // Replay the original cookie so the check reads the server's session, not the page's jar.
    expect((await fetch(whoami, { headers })).status).toBe(200);
    expect(logout).toBe("stopped");
    expect({ refusals, stopped: writes.stopped }).toEqual({
      refusals: [unsubscribeRefusal],
      stopped: [
        `a live socket frame that is no subscribe or unsubscribe: ${frame}`,
        "POST /auth/logout",
      ],
    });
  } finally {
    await alice.close();
  }
});
