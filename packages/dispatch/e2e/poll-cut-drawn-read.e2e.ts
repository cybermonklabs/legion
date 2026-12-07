/** @stack real the sessions are the fake Envoy's registrations, which Dispatch's states read
 *  answers from; the issue pages, the Threads view and the agent workspace are the SPA's own,
 *  walked on the page's own clock while the page keeps a record of what it draws */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { agentIn, writer } from "./agent-name";
import { expectPane, openColumn, openRow, pane } from "./agent-workspace";
import { boxSession, type FakeSession, setLiveSessions } from "./agents";
import {
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createProject,
  mintAgentToken,
  patchIssue,
} from "./api";
import { contentsPane, viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import {
  backToList,
  CHOOSER,
  NEW_THREAD,
  newThreadPanel,
  SELECTORS,
  threadsList,
  threadsPath,
} from "./issue-page-threads";
import { navigateInApp } from "./sends";
import { settledState } from "./settled";
import { expect, type Page, test } from "./test";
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

/** The check's deadline for the two states reads after a step, on the page's clock: two of the
 *  shell's 15 s polls and a third of one more. */
const READS_MS = 40_000;
/** The check's deadline for a renamed title to show, on the page's clock: c-fresh's 25 s. */
const RENAME_MS = 25_000;
/** How far the row moves the page's clock between two looks: a third of the shell's 15 s poll. */
const STEP_MS = 5_000;

// Each title is one word that no other text of the page holds, so a title found in the page's
// text is that session drawn. A title is short because a Contents entry draws its line on one
// row of the 260 px pane, cut at a word where it is longer.
const s = boxSession("drawn-s", "Ochre");
const t = boxSession("drawn-t", "Onyx");
const u = boxSession("drawn-u", "Juniper");
const w1 = boxSession("drawn-w1", "Larch");
const w2 = boxSession("drawn-w2", "Marlin");
const pHolder = boxSession("drawn-p-holder", "Cobalt");
const qHolder = boxSession("drawn-q-holder", "Garnet");
/** S's title from the rename after step 4 on. */
const RENAMED = "Flint";

/** One seeded session, by the name a failure gives it and every title it has had in the walk: a
 *  page that still draws S's first title after the rename draws S. */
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

/** The fake Envoy's sessions, S titled `sTitle`. */
function live(sTitle: string): FakeSession[] {
  return [{ ...s, title: sTitle }, t, u, w1, w2, pHolder, qHolder];
}

/** What the page drew of the seeded sessions, as `watchDrawn` keeps it in the page, each by id
 *  with how it was drawn: `text`, `label` (an `aria-label` or `title` attribute) or `mark` (its
 *  state mark, `[data-agent-name]`), joined by `+`. */
interface Drawn {
  /** The page's pathname when it was last read. */
  readonly pathname: string;
  /** Each seeded session the page draws now. */
  readonly now: Readonly<Record<string, string>>;
  /** Each seeded session the page drew at any moment since its pathname last changed. */
  readonly since: Readonly<Record<string, string>>;
}

declare global {
  interface Window {
    /** Reads the page again and answers what it drew (`watchDrawn`). */
    __drawnRead?: () => Drawn;
  }
}

/** The mention options' candidates. The options read the full list, which names every session,
 *  so a title drawn among them draws no session (the check's clause (b), as c-read-switch step 3
 *  says). */
const CANDIDATES = `${SELECTORS.newThread} [role="listbox"]`;

/**
 * Keeps, in the page, what it draws of `seeded` from its first load on: at every change of the
 * DOM, each session whose title stands in the page's text or in an `aria-label` or `title`
 * attribute, or for which the page draws a state mark, outside the mention options' candidates.
 * A hidden element counts, since the page holds it and names what it holds: a live view lingers
 * hidden beside the routes after its route is left. What the page drew since its pathname last
 * changed is the set its states read may keep (spec v9, Agent states), so `since` starts again
 * where the pathname changes, as `AgentRegistryPoller` starts the page's set again. The record is
 * kept at every change rather than read at a step's end, so a session drawn for a moment between
 * two reads of the row counts as drawn.
 */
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

/** What the page drew of the seeded sessions (`watchDrawn`), read again now. */
function drawnNow(page: Page): Promise<Drawn> {
  return page.evaluate(() => {
    const read = window.__drawnRead;
    if (read === undefined) throw new Error("the page keeps no record of what it drew");
    return read();
  });
}

/** The seeded sessions of `byId`, as a failure names them: `S (drawn-s) by text`, or `none`. */
function sessionsOf(byId: Readonly<Record<string, string>>): string {
  const named = SEEDED.filter(({ session }) => byId[session.session_id] !== undefined).map(
    ({ name, session }) => `${name} (${session.session_id}) by ${byId[session.session_id]}`
  );
  return named.length === 0 ? "none" : named.join(", ");
}

/**
 * The check's three clauses over `judged`, the second states read sent after step `step`: (a) it
 * names every seeded session the page draws now (`drawn.now`); (b) it names no seeded session
 * the page has not drawn since its last route change (`drawn.since`); (c) `listed`, the requests
 * on the full list between the step and `judged`, is empty. One line per failure, each naming the
 * step, the clause and the session, so a control can match `step N (x) for <session>`.
 */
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

/** `failures`, then the sessions the page draws, those it drew since its last route change, the
 *  ids `judged` read and `judged` itself: a step's message, and its evidence line. */
function judgement(failures: readonly string[], drawn: Drawn, judged: WireRead): string {
  return [
    ...failures,
    `shown now: ${sessionsOf(drawn.now)}`,
    `drawn since the last route change, at ${drawn.pathname}: ${sessionsOf(drawn.since)}`,
    `ids read: ${judged.url.searchParams.getAll("id").join(", ") || "none"}`,
    `the read judged: ${describeReads([judged])}`,
  ].join("\n");
}

/**
 * The issues the walk reads. P holds two asks of its holder's, E and F, and under each a comment
 * of the reader's that cites a comment S or T wrote on a third issue. Such a comment is an entry
 * of P's Contents list nested in its ask's entry (`contentsOf`), and the outline draws an ask's
 * branch folded (`tree-fold.ts`), so the entry's line is all of the page that draws S or T. P
 * also holds a comment of its holder's, tied to no text, whose address is the route step 3 moves
 * to: it is no entry of the list, so the move leaves the list's current entry, and with it what
 * the list draws, as it was, and only the move's new naming generation names T again. Q, the
 * other issue page, is claimed by a holder of its own. U, W1 and W2 write nothing: the mention
 * options list U, and the agent workspace opens W1 and W2.
 */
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
  const askE = await createAsk(
    p.key,
    { question: "Which rollout goes first?" },
    writer(pHolder.session_id, pHolder.title)
  );
  const askF = await createAsk(
    p.key,
    { question: "Which ledger goes next?" },
    writer(pHolder.session_id, pHolder.title)
  );
  const sLine = await createComment(p.key, {
    ask_id: askE.id,
    body: `dispatch://${cited.key}/comment/${sPost.id}`,
  });
  const tLine = await createComment(p.key, {
    ask_id: askF.id,
    body: `dispatch://${cited.key}/comment/${tPost.id}`,
  });
  const moveTo = await createComment(
    p.key,
    { body: "Picking this up." },
    writer(pHolder.session_id, pHolder.title)
  );
  return {
    askE: askE.id,
    askF: askF.id,
    citedKey: cited.key,
    moveTo: moveTo.id,
    p: p.key,
    q: q.key,
    sLine: sLine.id,
    tLine: tLine.id,
  };
}

// The page's set of session ids grows while the page stays at its route and starts again at a
// route change (spec v9, Agent states), so each step is judged on what the page drew since its
// last route change. The steps change which reader names a session: a fold and an unfold with no
// route change, a move inside one issue page, the mention options opened and closed with no
// move, the active one of two workspace views closed while their host stays mounted, and moves
// between issue pages.
// SLOW(>=2s): seeds three issues and seven sessions, then walks ten steps, each followed by up to
// two of the shell's 15 s polls moved on the page's clock.
test("each states read after a step names every session the page draws and none it has not drawn since its last route change", async ({
  browser,
}) => {
  // Ten steps, each followed by up to two polls moved on the page's clock, take a few seconds of
  // wall time each: more than the suite's 60 s budget holds.
  test.setTimeout(150_000);
  const seeded = await seedWalk();
  const alice = await asUser(browser, "alice");
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    // 1440 px, where the issue page draws its Contents pane beside the outline.
    await page.setViewportSize(viewportAt(1440));
    await page.clock.install();
    const reads = await recordWireReads(page);
    await watchDrawn(page, SEEDED);
    const family = (after: number) =>
      [...reads.sent(STATES, after), ...reads.sent(AGENTS, after)].sort(
        (left, right) => left.seq - right.seq
      );
    const conversation = (key: string) => `/issues/${key}/conversation`;
    const entry = (id: string) => contentsPane(page).locator(`[data-contents-entry="${id}"]`);
    const citingLine = (id: string) => entry(id).locator("[data-contents-line]");
    const citation = (title: string) => `${seeded.citedKey} · comment by ${title}`;

    /** Makes step `step` with `act`, which returns once the page shows what the step changed,
     *  waits for two states reads sent after it to answer, and judges the second (`clauses`). */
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
      // One read of the page as the judged read has answered, on purpose: clause (a) is what the
      // page draws then, and the page's own record keeps every earlier drawing for clause (b).
      const drawn = await drawnNow(page);
      const failures = clauses(
        step,
        drawn,
        judged,
        reads.sent(AGENTS, begun).filter((read) => read.seq < judged.seq)
      );
      const said = judgement(failures, drawn, judged);
      console.log(`c-drawn-read step ${step}:\n${said}\n${describeReads(family(begun))}`);
      // Soft: each control names the step it must fail at, and an earlier failure must not hide it.
      expect.soft(failures, said).toEqual([]);
    };

    // (1) The issue page: entry E's line cites S, entry F's cites T, and nothing else draws them.
    await judgedStep(1, async () => {
      await page.goto(conversation(seeded.p));
      await expect(
        citingLine(seeded.sLine),
        "step 1: entry E's line does not cite S by its title"
      ).toContainText(citation(s.title));
      await expect(
        citingLine(seeded.tLine),
        "step 1: entry F's line does not cite T by its title"
      ).toContainText(citation(t.title));
      await expect(entry(seeded.askF), "step 1: entry F is folded").toHaveAttribute(
        "aria-expanded",
        "true"
      );
      for (const one of [s, t]) {
        await expect(
          page.getByText(one.title),
          `step 1: the page draws ${one.title} outside its Contents line`
        ).toHaveCount(1);
        await expect(
          agentIn(page.locator("body"), one.session_id),
          `step 1: the page draws ${one.title} as an agent`
        ).toHaveCount(0);
      }
      await expect(page.getByText(u.title), "step 1: the page draws U").toHaveCount(0);
    });

    // (2) Entry E folded, with no route change: S's line goes, and nothing else draws S.
    await judgedStep(2, async () => {
      await entry(seeded.askE)
        .getByRole("button", { exact: true, name: CONTROL_LABELS.fold })
        .click();
      await expect(entry(seeded.askE), "step 2: entry E did not fold").toHaveAttribute(
        "aria-expanded",
        "false"
      );
      await expect(
        page.getByText(s.title),
        "step 2: the fold of entry E leaves S's title drawn"
      ).toHaveCount(0);
      await expect(citingLine(seeded.tLine), "step 2: entry F's line went").toContainText(
        citation(t.title)
      );
    });

    // (3) A move to one of P's comments, which keeps the Contents pane mounted: entry E stays
    // folded and entry F drawn.
    await judgedStep(3, async () => {
      const comment = `/issues/${seeded.p}/comments/${seeded.moveTo}`;
      await navigateInApp(page, comment);
      await expect(page).toHaveURL(new RegExp(`${comment}$`));
      await expect(
        citingLine(seeded.tLine),
        "step 3: the move took entry F's line off the page"
      ).toContainText(citation(t.title));
      await expect(entry(seeded.askE), "step 3: the move unfolded entry E").toHaveAttribute(
        "aria-expanded",
        "false"
      );
      await expect(page.getByText(s.title), "step 3: the page draws S after the move").toHaveCount(
        0
      );
    });

    // (4) Entry E unfolded, with no route change: S's line comes back.
    await judgedStep(4, async () => {
      await entry(seeded.askE)
        .getByRole("button", { exact: true, name: CONTROL_LABELS.unfold })
        .click();
      await expect(
        citingLine(seeded.sLine),
        "step 4: unfolding entry E does not draw S's line"
      ).toContainText(citation(s.title));
    });
    // S renamed right after the judged read answered: the next poll is a whole cadence away,
    // the worst case for the line to show the new title.
    const change = reads.mark();
    await setLiveSessions(live(RENAMED));
    const took = await moveClockUntil(
      page,
      reads,
      {
        failure: failureSince(reads, {
          change,
          pathname: STATES,
          step: "step 4, rename: entry E's line does not show S's new title",
          withinMs: RENAME_MS,
        }),
        pathnames: [STATES],
        stepMs: STEP_MS,
        withinMs: RENAME_MS,
      },
      async () =>
        (await settledState("entry E's line", [
          ["renamed", citingLine(seeded.sLine).filter({ hasText: citation(RENAMED) })],
          ["before", citingLine(seeded.sLine).filter({ hasText: citation(s.title) })],
        ])) === "renamed"
    );
    console.log(
      `c-drawn-read step 4, rename: shown ${took} ms after the rename\n${describeReads(reads.answers(STATES, change))}`
    );

    // (5) New thread's mention options, on P's Threads view. They read the full list, so the
    // page polls it in place of the states read, as c-read-switch step 2 says.
    const toThreads = reads.mark();
    await navigateInApp(page, threadsPath(seeded.p));
    const newThread = threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD });
    await expect(newThread, "step 5: P's Threads view draws no New thread").toBeVisible();
    // The Threads view's own states read answers before the options open, so a states read sent
    // after the first full-list read is one the open options sent.
    await moveClockUntilAnswers(page, reads, {
      after: toThreads,
      count: 1,
      pathname: STATES,
      stepMs: STEP_MS,
      what: "step 5: a states read on P's Threads view",
      withinMs: READS_MS,
    });
    const opened = reads.mark();
    await newThread.click();
    await expect(
      newThreadPanel(page).getByRole("listbox", { exact: true, name: CHOOSER }).getByRole("option"),
      "step 5: the mention options do not list every session"
    ).toHaveCount(live(RENAMED).length);
    await expect(
      newThreadPanel(page).locator(`[data-thread-party="session:${u.session_id}"]`),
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

    // (6) The options closed with no pick. Below 1024 px New thread draws Back to the list, which
    // closes it in place: a move would start the page's set again and hide a candidate the
    // options kept in it.
    await judgedStep(6, async () => {
      await page.setViewportSize(viewportAt(900));
      await backToList(page).click();
      await expect(newThreadPanel(page), "step 6: New thread stays open").toHaveCount(0);
      await expect(page).toHaveURL(new RegExp(`${threadsPath(seeded.p)}$`));
      await page.setViewportSize(viewportAt(1440));
      await expect(page.getByText(u.title), "step 6: U stays drawn").toHaveCount(0);
    });

    // (7) W1's and W2's workspace views, W1 active, then W1's closed: W2 becomes active, and
    // `MountedLiveViews`, mounted beside every route, names W2 in W1's place.
    const view1 = { id: w1.session_id, name: w1.title };
    const view2 = { id: w2.session_id, name: w2.title };
    await judgedStep(7, async () => {
      await navigateInApp(page, `/agents/${view2.id}/live`);
      await expectPane(pane(page, "left"), view2);
      const host = page.getByTestId("agent-pane-area");
      // The mark goes with the element, so a host mounted again draws none.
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

    // (8) Issue page P again, a route change: both entries are drawn unfolded again.
    await judgedStep(8, async () => {
      await navigateInApp(page, conversation(seeded.p));
      await expect(
        citingLine(seeded.sLine),
        "step 8: entry E's line does not cite S by its new title"
      ).toContainText(citation(RENAMED));
      await expect(
        citingLine(seeded.tLine),
        "step 8: entry F's line does not cite T by its title"
      ).toContainText(citation(t.title));
    });

    // (9) Issue page Q.
    await judgedStep(9, async () => {
      await navigateInApp(page, conversation(seeded.q));
      await expect
        .poll(async () => Object.keys((await drawnNow(page)).now), {
          message: "step 9: issue page Q does not draw Q's holder",
        })
        .toContain(qHolder.session_id);
    });

    // (10) Back to issue page P.
    await judgedStep(10, async () => {
      await navigateInApp(page, conversation(seeded.p));
      await expect(
        citingLine(seeded.sLine),
        "step 10: entry E's line does not cite S by its new title"
      ).toContainText(citation(RENAMED));
      await expect(
        citingLine(seeded.tLine),
        "step 10: entry F's line does not cite T by its title"
      ).toContainText(citation(t.title));
    });
  } finally {
    await alice.close();
  }
});
