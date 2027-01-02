/** @stack real the sessions are the fake Envoy's registrations, which Dispatch's states read
 *  answers from; the issue pages, the Threads tab and the agent workspace are the SPA's own,
 *  walked on the page's own clock while the page keeps a record of what it draws */
import { agentIn, writer } from "./agent-name";
import { expectPane, openColumn, openRow, pane } from "./agent-workspace";
import { boxSession, type FakeSession, setLiveSessions } from "./agents";
import {
  claimIssue,
  createComment,
  createIssue,
  createProject,
  mintAgentToken,
  patchIssue,
} from "./api";
import { viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { threadsPath } from "./issue-page-threads";
import { navigateInApp } from "./sends";
import { settledState } from "./settled";
import { expect, type Page, test } from "./test";
import { ask, comment } from "./tree-arrivals";
import { asUser } from "./users";
import {
  AGENTS,
  describeReads,
  failureSince,
  moveClockUntil,
  moveClockUntilAnswers,
  recordWireReads,
  STATES,
  type WireRead,
} from "./wire-reads";

const READS_MS = 40_000;
const RENAME_MS = 25_000;
const STEP_MS = 5_000;

const TREE_ALONE = 900;

const s = boxSession("drawn-s", "Ochre");
const t = boxSession("drawn-t", "Onyx");
const u = boxSession("drawn-u", "Juniper");
const w1 = boxSession("drawn-w1", "Larch");
const w2 = boxSession("drawn-w2", "Marlin");
const pHolder = boxSession("drawn-p-holder", "Cobalt");
const qHolder = boxSession("drawn-q-holder", "Garnet");
const RENAMED = "Flint";

interface Seeded {
  readonly name: string;
  readonly session: FakeSession;
  readonly titles: readonly string[];
}

const SEEDED: readonly Seeded[] = [
  { name: "S", session: s, titles: [s.title, RENAMED] },
  { name: "T", session: t, titles: [t.title] },
  { name: "U", session: u, titles: [u.title] },
  { name: "W1", session: w1, titles: [w1.title] },
  { name: "W2", session: w2, titles: [w2.title] },
  { name: "P's holder", session: pHolder, titles: [pHolder.title] },
  { name: "Q's holder", session: qHolder, titles: [qHolder.title] },
];

function live(sTitle: string): FakeSession[] {
  return [{ ...s, title: sTitle }, t, u, w1, w2, pHolder, qHolder];
}

interface Drawn {
  readonly pathname: string;
  readonly now: Readonly<Record<string, string>>;
  readonly since: Readonly<Record<string, string>>;
}

declare global {
  interface Window {
    __drawnRead?: () => Drawn;
  }
}

const NEW_THREAD_PANE = "[data-issue-threads-new]";

const CANDIDATES = `${NEW_THREAD_PANE} [role="listbox"]`;

async function watchDrawn(page: Page, seeded: readonly Seeded[]): Promise<void> {
  await page.addInitScript(
    ({ candidates, sessions }) => {
      let last: Drawn = { now: {}, pathname: location.pathname, since: {} };
      const read = (): Drawn => {
        const body = document.body;
        if (body === null) return last;
        const skipped = [...body.querySelectorAll(candidates)];
        const counted = (node: Node) => !skipped.some((root) => root.contains(node));
        let text = "";
        const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          if (counted(node)) text += node.nodeValue ?? "";
        }
        const labels = [...body.querySelectorAll("[aria-label], [title]")]
          .filter(counted)
          .map(
            (element) =>
              `${element.getAttribute("aria-label") ?? ""}\n${element.getAttribute("title") ?? ""}`
          )
          .join("\n");
        const now: Record<string, string> = {};
        for (const { id, titles } of sessions) {
          const how = [
            titles.some((title) => text.includes(title)) ? "text" : "",
            titles.some((title) => labels.includes(title)) ? "label" : "",
            [...body.querySelectorAll(`[data-agent-name="${CSS.escape(id)}"]`)].some(counted)
              ? "mark"
              : "",
          ]
            .filter((way) => way !== "")
            .join("+");
          if (how !== "") now[id] = how;
        }
        const { pathname } = location;
        last = {
          now,
          pathname,
          since: pathname === last.pathname ? { ...last.since, ...now } : now,
        };
        return last;
      };
      window.__drawnRead = read;
      new MutationObserver(() => {
        read();
      }).observe(document, {
        attributeFilter: ["aria-label", "data-agent-name", "title"],
        characterData: true,
        childList: true,
        subtree: true,
      });
    },
    {
      candidates: CANDIDATES,
      sessions: seeded.map(({ session, titles }) => ({ id: session.session_id, titles })),
    }
  );
}

function drawnNow(page: Page): Promise<Drawn> {
  return page.evaluate(() => {
    const read = window.__drawnRead;
    if (read === undefined) throw new Error("the page keeps no record of what it drew");
    return read();
  });
}

function sessionsOf(byId: Readonly<Record<string, string>>): string {
  const named = SEEDED.filter(({ session }) => byId[session.session_id] !== undefined).map(
    ({ name, session }) => `${name} (${session.session_id}) by ${byId[session.session_id]}`
  );
  return named.length === 0 ? "none" : named.join(", ");
}

function clauses(
  step: number,
  drawn: Drawn,
  judged: WireRead,
  listed: readonly WireRead[]
): string[] {
  const ids = new Set(judged.url.searchParams.getAll("id"));
  const failures: string[] = [];
  for (const { name, session } of SEEDED) {
    const id = session.session_id;
    const shown = drawn.now[id];
    if (shown !== undefined && !ids.has(id)) {
      failures.push(
        `step ${step} (a) for ${name} (${id}): the page draws it (${shown}), and the second states read after the step does not name it`
      );
    }
    if (ids.has(id) && drawn.since[id] === undefined) {
      failures.push(
        `step ${step} (b) for ${name} (${id}): the second states read after the step names it, and the page has not drawn it since its last route change`
      );
    }
  }
  if (listed.length > 0) {
    failures.push(
      `step ${step} (c): the full list was read between the step and the second states read after it:\n${describeReads(listed)}`
    );
  }
  return failures;
}

function judgement(failures: readonly string[], drawn: Drawn, judged: WireRead): string {
  return [
    ...failures,
    `shown now: ${sessionsOf(drawn.now)}`,
    `drawn since the last route change, at ${drawn.pathname}: ${sessionsOf(drawn.since)}`,
    `ids read: ${judged.url.searchParams.getAll("id").join(", ") || "none"}`,
    `the read judged: ${describeReads([judged])}`,
  ].join("\n");
}

async function seedWalk() {
  await createProject({ key: "DR", name: "Drawn" });
  await setLiveSessions(live(s.title));
  const cited = await createIssue({ project: "DR", title: "Cited review" });
  const sPost = await createComment(
    cited.key,
    { body: "The rollout review is done." },
    writer(s.session_id, s.title)
  );
  const tPost = await createComment(
    cited.key,
    { body: "The ledger review is done." },
    writer(t.session_id, t.title)
  );
  const p = await createIssue({ project: "DR", title: "Drawn sessions" });
  const q = await createIssue({ project: "DR", title: "Another issue" });
  await Promise.all([patchIssue(p.key, { status: "todo" }), patchIssue(q.key, { status: "todo" })]);
  const token = await mintAgentToken("poll-cut-drawn-read", "alice");
  await Promise.all([
    claimIssue(p.key, { ...writer(pHolder.session_id, pHolder.title), token }),
    claimIssue(q.key, { ...writer(qHolder.session_id, qHolder.title), token }),
  ]);
  const holder = writer(pHolder.session_id, pHolder.title).actor;
  const top = `dispatch://${p.key}`;
  const askE = await ask(p.key, top, "Which rollout goes first?", holder);
  const askF = await ask(p.key, top, "Which ledger goes next?", holder);
  const citing = (under: string, post: string) =>
    comment(p.key, `${top}/ask/${under}`, `dispatch://${cited.key}/comment/${post}`, false);
  const sLine = await citing(askE, sPost.id);
  const tLine = await citing(askF, tPost.id);
  const moveTo = await comment(p.key, top, "Picking this up.", true, holder);
  return {
    askE,
    askF,
    citedKey: cited.key,
    moveTo,
    p: p.key,
    q: q.key,
    sLine,
    tLine,
  };
}

// SLOW(>=2s): seeds three issues and seven sessions, then walks ten steps, each followed by up to
test("each states read after a step names every session the page draws and none it has not drawn since its last route change", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  const seeded = await seedWalk();
  const alice = await asUser(browser, "alice");
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(viewportAt(TREE_ALONE));
    await page.clock.install();
    const reads = await recordWireReads(page);
    await watchDrawn(page, SEEDED);
    const family = (after: number) =>
      [...reads.sent(STATES, after), ...reads.sent(AGENTS, after)].sort(
        (left, right) => left.seq - right.seq
      );
    const conversation = (key: string) => `/issues/${key}/conversation?conversation=tree`;
    const question = (id: string) => page.locator(`[data-tree-row="ask/${id}"]`);
    const fold = (id: string) => page.locator(`[data-fold-mark="ask/${id}"]`);
    const citingLine = (id: string) =>
      page.locator(`[data-tree-row="comment/${id}"] [data-tree-words]`);
    const citation = (title: string) => `${seeded.citedKey} · comment by ${title}`;

    const judgedStep = async (step: number, act: () => Promise<void>): Promise<void> => {
      const begun = reads.mark();
      await act();
      const after = reads.mark();
      await moveClockUntil(
        page,
        reads,
        {
          failure: () => {
            const got = reads.answers(STATES, after);
            return got.length === 0
              ? `UNKNOWN: step ${step}: no states read answered after the step`
              : `step ${step}: ${got.length} of 2 states reads answered after the step:\n${describeReads(got)}`;
          },
          pathnames: [STATES, AGENTS],
          stepMs: STEP_MS,
          withinMs: READS_MS,
        },
        () => reads.answers(STATES, after).length >= 2
      );
      const judged = reads.answers(STATES, after)[1];
      const drawn = await drawnNow(page);
      const failures = clauses(
        step,
        drawn,
        judged,
        reads.sent(AGENTS, begun).filter((read) => read.seq < judged.seq)
      );
      const said = judgement(failures, drawn, judged);
      console.log(`c-drawn-read step ${step}:\n${said}\n${describeReads(family(begun))}`);
      expect.soft(failures, said).toEqual([]);
    };

    await judgedStep(1, async () => {
      await page.goto(conversation(seeded.p));
      await expect(
        citingLine(seeded.sLine),
        "step 1: question E's line does not cite S by its title"
      ).toContainText(citation(s.title));
      await expect(
        citingLine(seeded.tLine),
        "step 1: question F's line does not cite T by its title"
      ).toContainText(citation(t.title));
      await expect(question(seeded.askF), "step 1: question F is folded").toHaveAttribute(
        "aria-expanded",
        "true"
      );
      for (const one of [s, t]) {
        await expect(
          page.getByText(one.title),
          `step 1: the page draws ${one.title} outside its citing line`
        ).toHaveCount(1);
        await expect(
          agentIn(page.locator("body"), one.session_id),
          `step 1: the page draws ${one.title} as an agent`
        ).toHaveCount(0);
      }
      await expect(page.getByText(u.title), "step 1: the page draws U").toHaveCount(0);
    });

    await judgedStep(2, async () => {
      await fold(seeded.askE).click();
      await expect(question(seeded.askE), "step 2: question E did not fold").toHaveAttribute(
        "aria-expanded",
        "false"
      );
      await expect(
        page.getByText(s.title),
        "step 2: the fold of question E leaves S's title drawn"
      ).toHaveCount(0);
      await expect(citingLine(seeded.tLine), "step 2: question F's line went").toContainText(
        citation(t.title)
      );
    });

    await judgedStep(3, async () => {
      await navigateInApp(page, `/issues/${seeded.p}/comments/${seeded.moveTo}?conversation=tree`);
      await expect
        .poll(() => new URL(page.url()).pathname, {
          message: "step 3: the comment's address does not open its thread in Threads",
        })
        .toBe(threadsPath(seeded.p, seeded.moveTo));
      const opened = page.getByRole("region", { exact: true, name: "Selected thread" });
      await expect(
        opened.getByText("Picking this up.", { exact: true }),
        "step 3: Threads does not draw the comment"
      ).toBeVisible();
      await expect(
        agentIn(opened, pHolder.session_id),
        "step 3: Threads does not draw the comment's writer"
      ).toBeVisible();
      await expect(page.getByText(s.title), "step 3: the page draws S after the move").toHaveCount(
        0
      );
    });

    await judgedStep(4, async () => {
      await page.goBack();
      await expect
        .poll(() => new URL(page.url()).pathname, {
          message: "step 4: Back does not return to the conversation",
        })
        .toBe(`/issues/${seeded.p}/conversation`);
      await expect(
        citingLine(seeded.tLine),
        "step 4: on the way back question F's line does not cite T by its title"
      ).toContainText(citation(t.title));
      await expect(
        question(seeded.askE),
        "step 4: the way to Threads and back unfolded question E"
      ).toHaveAttribute("aria-expanded", "false");
      await fold(seeded.askE).click();
      await expect(
        citingLine(seeded.sLine),
        "step 4: unfolding question E does not draw S's line"
      ).toContainText(citation(s.title));
    });
    const change = reads.mark();
    await setLiveSessions(live(RENAMED));
    const took = await moveClockUntil(
      page,
      reads,
      {
        failure: failureSince(reads, {
          change,
          pathname: STATES,
          step: "step 4, rename: question E's line does not show S's new title",
          withinMs: RENAME_MS,
        }),
        pathnames: [STATES],
        stepMs: STEP_MS,
        withinMs: RENAME_MS,
      },
      async () =>
        (await settledState("question E's line", [
          ["renamed", citingLine(seeded.sLine).filter({ hasText: citation(RENAMED) })],
          ["before", citingLine(seeded.sLine).filter({ hasText: citation(s.title) })],
        ])) === "renamed"
    );
    console.log(
      `c-drawn-read step 4, rename: shown ${took} ms after the rename\n${describeReads(reads.answers(STATES, change))}`
    );

    const toThreads = reads.mark();
    await navigateInApp(page, threadsPath(seeded.p));
    const newThread = page
      .locator("[data-issue-threads-head]")
      .getByRole("button", { exact: true, name: "New thread" });
    const newThreadPane = page.locator(NEW_THREAD_PANE);
    await expect(newThread, "step 5: P's Threads tab draws no New thread").toBeVisible();
    await moveClockUntilAnswers(page, reads, {
      after: toThreads,
      count: 1,
      pathname: STATES,
      stepMs: STEP_MS,
      what: "step 5: a states read on P's Threads tab",
      withinMs: READS_MS,
    });
    const opened = reads.mark();
    await newThread.click();
    await newThreadPane.getByRole("button", { exact: true, name: "Message" }).click();
    await expect(
      newThreadPane.getByRole("listbox", { exact: true, name: "Agent" }).getByRole("option"),
      "step 5: the mention options do not list every session"
    ).toHaveCount(live(RENAMED).length);
    await expect(
      newThreadPane.locator(`[data-thread-party="session:${u.session_id}"]`),
      "step 5: U is no candidate of the mention options"
    ).toHaveCount(1);
    const [{ seq: listed }] = await reads.waitForAnswers(
      AGENTS,
      1,
      opened,
      "step 5: the full list read as the mention options open"
    );
    await moveClockUntil(
      page,
      reads,
      {
        failure: () =>
          `step 5: ${reads.sent(AGENTS, opened).length} of 2 requests on ${AGENTS} after the mention options opened:\n${describeReads(family(opened))}`,
        pathnames: [STATES, AGENTS],
        stepMs: STEP_MS,
        withinMs: READS_MS,
      },
      () => reads.sent(AGENTS, opened).length >= 2 || reads.sent(STATES, listed).length > 0
    );
    console.log(`c-drawn-read step 5:\n${describeReads(family(opened))}`);
    expect(
      describeReads(reads.sent(STATES, listed)),
      `step 5: a states read while the full list is read:\n${describeReads(family(opened))}`
    ).toBe("none");

    await judgedStep(6, async () => {
      await newThreadPane.getByRole("button", { exact: true, name: "Close" }).click();
      await expect(newThreadPane, "step 6: New thread stays open").toHaveCount(0);
      await expect(page).toHaveURL(new RegExp(`${threadsPath(seeded.p)}$`));
      await expect(page.getByText(u.title), "step 6: U stays drawn").toHaveCount(0);
    });

    const view1 = { id: w1.session_id, name: w1.title };
    const view2 = { id: w2.session_id, name: w2.title };
    await judgedStep(7, async () => {
      await page.setViewportSize(viewportAt(1440));
      await navigateInApp(page, `/agents/${view2.id}/live`);
      await expectPane(pane(page, "left"), view2);
      const host = page.getByTestId("agent-pane-area");
      await host.evaluate((element) => element.setAttribute("data-drawn-read-host", "kept"));
      await navigateInApp(page, `/agents/${view1.id}/live`);
      await expectPane(pane(page, "left"), view1);
      await expect(pane(page, "left"), "step 7: W1 is not the active view").toHaveAttribute(
        "data-active-pane",
        "true"
      );
      await openRow(openColumn(page), view1)
        .getByRole("button", { exact: true, name: `Close ${view1.name}` })
        .click();
      await expect(openRow(openColumn(page), view1), "step 7: W1's view stays open").toHaveCount(0);
      await expectPane(pane(page, "left"), view2);
      await expect(pane(page, "left"), "step 7: W2 is not the active view").toHaveAttribute(
        "data-active-pane",
        "true"
      );
      await expect(host, "step 7: the views' host was mounted again").toHaveAttribute(
        "data-drawn-read-host",
        "kept"
      );
    });

    await judgedStep(8, async () => {
      await page.setViewportSize(viewportAt(TREE_ALONE));
      await navigateInApp(page, conversation(seeded.p));
      await expect(
        citingLine(seeded.sLine),
        "step 8: question E's line does not cite S by its new title"
      ).toContainText(citation(RENAMED));
      await expect(
        citingLine(seeded.tLine),
        "step 8: question F's line does not cite T by its title"
      ).toContainText(citation(t.title));
    });

    await judgedStep(9, async () => {
      await navigateInApp(page, conversation(seeded.q));
      await expect
        .poll(async () => Object.keys((await drawnNow(page)).now), {
          message: "step 9: issue page Q does not draw Q's holder",
        })
        .toContain(qHolder.session_id);
    });

    await judgedStep(10, async () => {
      await navigateInApp(page, conversation(seeded.p));
      await expect(
        citingLine(seeded.sLine),
        "step 10: question E's line does not cite S by its new title"
      ).toContainText(citation(RENAMED));
      await expect(
        citingLine(seeded.tLine),
        "step 10: question F's line does not cite T by its title"
      ).toContainText(citation(t.title));
    });
  } finally {
    await alice.close();
  }
});
