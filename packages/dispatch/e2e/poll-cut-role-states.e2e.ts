/** @stack real a role's holder is the fake listener's registration, and each change reaches the
 *  open page through the scoped agents view that names that role alone */
import { boxSession, setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { atLeastOne, byDeadline, listFrames } from "./list-views";
import { rosterBody, rosterSubscribes } from "./poll-cut-views";
import { expandedComment, RENDERED_BODY } from "./reference-surfaces";
import { settledState } from "./settled";
import { expect, test } from "./test";
import { asUser } from "./users";

const ROLE = "e2e-on-call-reviewer";
const DEADLINE_MS = 25_000;
const holderA = boxSession("role-holder-a", "First holder", { roles: [ROLE] });
const holderB = boxSession("role-holder-b", "Second holder", { roles: [ROLE] });

// SLOW(>=2s): three real listener refreshes move the role from none to A to B and back to none.
test("a role reference reads its holder by role through a scoped view, and follows the holder from none to A, to B and back to none", async ({
  browser,
}) => {
  test.setTimeout(90_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Who reviews on call" });
  const comment = await createComment(issue.key, { body: `Ask dispatch://role/${ROLE} to look.` });
  await setLiveSessions([]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const frames = listFrames(page);
    const requests: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (/^\/api\/v[12]\/agents(?:\/states)?$/.test(url.pathname)) requests.push(url.pathname);
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const body = (await expandedComment(page, comment.id)).locator(RENDERED_BODY).first();
    const held = body.getByRole("link", { exact: true, name: ROLE });
    const unheld = body.locator(`a[data-dispatch-missing="dispatch://role/${ROLE}"]`);
    const drawing = () =>
      settledState(`the dispatch://role/${ROLE} reference`, [
        ["held", held],
        ["no holder", unheld],
      ]);
    await byDeadline(
      "UNKNOWN: the role's initial view snapshot",
      Date.now(),
      30_000,
      () => frames.of("agents").filter(({ frame }) => frame.type === "snapshot").length,
      (count) => count > 0
    );
    expect(await drawing()).toBe("no holder");
    await expect(unheld).toHaveText(`dispatch://role/${ROLE}`);
    atLeastOne(rosterSubscribes(frames).length, "role-scoped subscribes");
    for (const subscription of rosterSubscribes(frames)) {
      if (!("query" in subscription.view))
        throw new Error("the role reader subscribed every session");
      const query = new URLSearchParams(subscription.view.query);
      expect(query.getAll("role")).toEqual([ROLE]);
      expect(query.getAll("id")).toEqual([]);
    }

    for (const holder of [holderA, holderB, undefined]) {
      const changed = Date.now();
      await setLiveSessions(holder === undefined ? [] : [holder]);
      await byDeadline(
        `the role's view lists ${holder?.title ?? "no holder"}`,
        changed,
        DEADLINE_MS,
        () =>
          rosterBody(frames)
            .agents.filter((row) => row.roles?.includes(ROLE))
            .map((row) => row.session_id),
        (sessions) => sessions.join() === (holder?.session_id ?? "")
      );
      await byDeadline(
        "the reference draws the view's role state",
        changed,
        DEADLINE_MS,
        drawing,
        (state) => state === (holder === undefined ? "no holder" : "held")
      );
      if (holder !== undefined) {
        await expect(held).toHaveAttribute("href", `/agents?role=${ROLE}`);
      } else {
        await expect(unheld).toHaveText(`dispatch://role/${ROLE}`);
        await expect(held).toHaveCount(0);
      }
    }
    expect(requests).toEqual([]);
    expect(frames.faults).toEqual([]);
  } finally {
    await alice.close();
  }
});
