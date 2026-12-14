/** @stack real the sessions are the fake Envoy's registrations, which Dispatch's scoped agents
 *  views answer from over the live socket; the issue pages, the Threads view and the agent
 *  workspace are the SPA's own, walked while the page keeps a record of what it draws */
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
import {
  byDeadline,
  type ListFrames,
  listFrames,
  listRequests,
  quietFor,
  untilFrame,
} from "./list-views";
import { type AgentsSubscribe, activeRosterViews, rosterSubscribes } from "./poll-cut-views";
import { navigateInApp } from "./sends";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** The check's deadline for the page's agents views to follow a step, from the end of the step's
 *  action: c-read-switch's bound for the scoped views to follow a route change. */
const FOLLOW_MS = 10_000;
/** How long the page's agents views must go on following a step before it is judged, so a view
 *  that a later effect of the step subscribes, as a scoped view resumes once the view of every
 *  session is let go, is judged too. The page sends such a view from the effects of the step's
 *  last commit, so 1 s holds it and its way to the socket. */
const HOLD_MS = 1_000;
/** The check's deadline for a renamed title to show: c-fresh's 25 s. */
const RENAME_MS = 25_000;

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

/** The mention options' candidates. The options hold the view of every session, which names
 *  every session, so a title drawn among them draws no session (the check's clause (b), as
 *  c-read-switch step 3 says). */
const CANDIDATES = `${SELECTORS.newThread} [role="listbox"]`;

/**
 * Keeps, in the page, what it draws of `seeded` from its first load on: at every change of the
 * DOM, each session whose title stands in the page's text or in an `aria-label` or `title`
 * attribute, or for which the page draws a state mark, outside the mention options' candidates.
 * A hidden element counts, since the page holds it and names what it holds: a live view lingers
 * hidden beside the routes after its route is left. What the page drew since its pathname last
 * changed is the set its scoped agents views may name, so `since` starts again where the
 * pathname changes, as `AgentRegistryViews` starts the page's set again. The record is kept at
 * every change rather than read at a step's end, so a session drawn for a moment between two
 * looks of the row counts as drawn.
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

/** What the page asks for after a step: the agents views it holds and subscribes on `/ws/live`. */
interface Asked {
  /** The scoped agents views the page holds now. */
  readonly held: readonly AgentsSubscribe[];
  /** The scoped agents views the page subscribed after the step's action ended, held or not. */
  readonly sent: readonly AgentsSubscribe[];
  /** The views of every session the page holds now or subscribed from the step's start on. */
  readonly full: readonly AgentsSubscribe[];
}

/** What the page asks for now (`Asked`) after a step whose frames start at `begun` and whose
 *  action ended at `acted`, each a place among the frames the page sent. */
function askedNow(frames: ListFrames, begun: number, acted: number): Asked {
  const held = activeRosterViews(frames);
  const scoped = ({ view }: AgentsSubscribe) => "query" in view;
  const since = new Set([...held, ...rosterSubscribes(frames, begun)]);
  return {
    full: [...since].filter((frame) => !scoped(frame)),
    held: held.filter(scoped),
    sent: rosterSubscribes(frames, acted).filter(scoped),
  };
}

/** The session ids `views` name, their `id` params, in the order the page sent them. */
function idsOf(views: readonly AgentsSubscribe[]): string[] {
  return views.flatMap(({ view }) =>
    "query" in view ? new URLSearchParams(view.query).getAll("id") : []
  );
}

/** `views`, for a step's message: each one's sub and query, `all` for the view of every session,
 *  and `seen` where it asks for seen times; `none` where there are none. */
function describeViews(views: readonly AgentsSubscribe[]): string {
  if (views.length === 0) return "none";
  return views
    .map(({ sub, view }) => {
      const scope = "query" in view ? view.query : "all";
      return `${sub} ${scope}${view.seen ? " seen" : ""}`;
    })
    .join("; ");
}

/** One look at the page after a step: what it draws, what it asks for, and each clause it breaks
 *  (`clauses`). */
interface Judged {
  readonly asked: Asked;
  readonly drawn: Drawn;
  readonly failures: readonly string[];
}

/**
 * The check's three clauses after step `step`, over what the page asks for then (`asked`): (a)
 * the scoped agents views the page holds name every seeded session it draws now (`drawn.now`);
 * (b) neither those views nor any scoped view it subscribed after the step's action names a
 * seeded session the page has not drawn since its last route change (`drawn.since`); (c) the page
 * holds no view of every session and subscribed none from the step on. One line per failure, each
 * naming the step, the clause and the session, so a control can match `step N (x) for <session>`.
 */
function clauses(step: number, drawn: Drawn, asked: Asked): string[] {
  const held = new Set(idsOf(asked.held));
  const named = new Set([...held, ...idsOf(asked.sent)]);
  const failures: string[] = [];
  for (const { name, session } of SEEDED) {
    const id = session.session_id;
    const shown = drawn.now[id];
    if (shown !== undefined && !held.has(id)) {
      failures.push(
        `step ${step} (a) for ${name} (${id}): the page draws it (${shown}), and no scoped agents view the page holds names it`
      );
    }
    if (named.has(id) && drawn.since[id] === undefined) {
      failures.push(
        `step ${step} (b) for ${name} (${id}): a scoped agents view of the page names it, and the page has not drawn it since its last route change`
      );
    }
  }
  if (asked.full.length > 0) {
    failures.push(
      `step ${step} (c): the page held or subscribed the view of every session after the step began: ${describeViews(asked.full)}`
    );
  }
  return failures;
}

/** `judged`'s failures, then the sessions the page draws, those it drew since its last route
 *  change, and the agents views it asks for: a step's message, and its evidence line. */
function judgement({ asked, drawn, failures }: Judged): string {
  return [
    ...failures,
    `shown now: ${sessionsOf(drawn.now)}`,
    `drawn since the last route change, at ${drawn.pathname}: ${sessionsOf(drawn.since)}`,
    `ids the held scoped views name: ${idsOf(asked.held).join(", ") || "none"}`,
    `scoped views held: ${describeViews(asked.held)}`,
    `scoped views subscribed after the step's action: ${describeViews(asked.sent)}`,
    `views of every session from the step on: ${describeViews(asked.full)}`,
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

// The page's set of session ids, which its scoped agents views name, grows while the page stays at
// its route and starts again at a route change, so each step is judged on what the page drew since
// its last route change. The steps change which reader names a session: a fold and an unfold with
// no route change, a move inside one issue page, the mention options opened and closed with no
// move, the active one of two workspace views closed while their host stays mounted, and moves
// between issue pages.
// SLOW(>=2s): seeds three issues and seven sessions, then walks ten steps, nine of them judged once
// the page's agents views have followed them for 1 s, and waits for a rename to reach the page
// through a real read of the listener.
test("the scoped agents views after each step name every session the page draws and none it has not drawn since its last route change", async ({
  browser,
}) => {
  // Nine judged steps, each with up to 10 s for the page's agents views to follow it and 1 s that
  // they must go on doing so, step 5's waits and the rename's 25 s: more than the suite's 60 s
  // budget holds.
  test.setTimeout(180_000);
  const seeded = await seedWalk();
  const alice = await asUser(browser, "alice");
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    // 1440 px, where the issue page draws its Contents pane beside the outline.
    await page.setViewportSize(viewportAt(1440));
    const frames = listFrames(page);
    const requests = listRequests(page);
    await watchDrawn(page, SEEDED);
    const conversation = (key: string) => `/issues/${key}/conversation`;
    const entry = (id: string) => contentsPane(page).locator(`[data-contents-entry="${id}"]`);
    const citingLine = (id: string) => entry(id).locator("[data-contents-line]");
    const citation = (title: string) => `${seeded.citedKey} · comment by ${title}`;

    /** Makes step `step` with `act`, which returns once the page shows what the step changed,
     *  waits until the page's agents views follow it (`clauses`) and then that they go on doing
     *  so for `HOLD_MS`, and judges the last look. */
    const judgedStep = async (step: number, act: () => Promise<void>): Promise<void> => {
      const begun = frames.sockets.sent.length;
      await act();
      const acted = frames.sockets.sent.length;
      const actedAt = Date.now();
      // Each look reads the page's record again, so clause (a) is what the page draws at that
      // look, and the record keeps every earlier drawing for clause (b).
      const look = async (): Promise<Judged> => {
        const drawn = await drawnNow(page);
        const asked = askedNow(frames, begun, acted);
        return { asked, drawn, failures: clauses(step, drawn, asked) };
      };
      const holds = ({ failures }: Judged) => failures.length === 0;
      let judged = await look();
      const lookAgain = async (): Promise<Judged> => {
        judged = await look();
        return judged;
      };
      try {
        await byDeadline(
          `step ${step}: the page's agents views follow the step`,
          actedAt,
          FOLLOW_MS,
          lookAgain,
          holds
        );
        await quietFor(
          `step ${step}: the page's agents views go on following the step`,
          HOLD_MS,
          lookAgain,
          holds
        );
      } catch (error) {
        // A wait that ended on a look that breaks a clause is judged on that look, below.
        if (holds(judged)) throw error;
      }
      const said = judgement(judged);
      console.log(`c-drawn-read step ${step}:\n${said}`);
      // Soft: each control names the step it must fail at, and an earlier failure must not hide it.
      expect.soft(judged.failures, said).toEqual([]);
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
    // S renamed once the page's views have followed step 4: the new title reaches the line only
    // through the scoped view's delta, which follows the server's next read of the listener.
    const renamedAt = Date.now();
    await setLiveSessions(live(RENAMED));
    const renamedFrame = await untilFrame(
      frames,
      "agents",
      "step 4, rename: no agents view of the page carries S's new title",
      renamedAt,
      RENAME_MS,
      (body) =>
        "agents" in body &&
        body.agents.some((row) => row.session_id === s.session_id && row.title === RENAMED)
    );
    await expect(
      citingLine(seeded.sLine),
      "step 4, rename: entry E's line does not show S's new title"
    ).toContainText(citation(RENAMED), {
      timeout: Math.max(1, RENAME_MS - (Date.now() - renamedAt)),
    });
    console.log(
      `c-drawn-read step 4, rename: shown ${Date.now() - renamedAt} ms after the rename, the view's ${renamedFrame.frame.type} heard ${renamedFrame.at - renamedAt} ms after it`
    );

    // (5) New thread's mention options, on P's Threads view. They hold the view of every session,
    // so the page lets its scoped views go while they are open, as c-read-switch step 2 says.
    await navigateInApp(page, threadsPath(seeded.p));
    const newThread = threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD });
    await expect(newThread, "step 5: P's Threads view draws no New thread").toBeVisible();
    // The Threads view's own scoped views answer before the options open, so a scoped view held
    // or subscribed after the view of every session is one the page asks for beside the options.
    await byDeadline(
      "UNKNOWN: step 5: no scoped agents view of P's Threads view answered",
      Date.now(),
      FOLLOW_MS,
      () => activeRosterViews(frames).filter(({ view }) => "query" in view),
      (held) =>
        held.length > 0 &&
        held.every(({ sub }) =>
          frames.of("agents").some(({ frame }) => frame.type !== "error" && frame.sub === sub)
        )
    );
    const opened = frames.sockets.sent.length;
    const openedAt = Date.now();
    await newThread.click();
    await expect(
      newThreadPanel(page).getByRole("listbox", { exact: true, name: CHOOSER }).getByRole("option"),
      "step 5: the mention options do not list every session"
    ).toHaveCount(live(RENAMED).length);
    await expect(
      newThreadPanel(page).locator(`[data-thread-party="session:${u.session_id}"]`),
      "step 5: U is no candidate of the mention options"
    ).toHaveCount(1);
    const [full] = await byDeadline(
      "step 5: the view of every session alone, answered as the mention options open",
      openedAt,
      FOLLOW_MS,
      () => activeRosterViews(frames),
      (held) => {
        const [only] = held;
        return (
          held.length === 1 &&
          "all" in only.view &&
          only.view.seen === true &&
          rosterSubscribes(frames, opened).includes(only) &&
          frames.of("agents").some(({ frame }) => frame.type !== "error" && frame.sub === only.sub)
        );
      }
    );
    const listed = frames.sockets.sent.indexOf(full) + 1;
    await quietFor(
      "step 5: a scoped agents view while the mention options hold the view of every session",
      HOLD_MS,
      () => {
        const beside = new Set([...activeRosterViews(frames), ...rosterSubscribes(frames, listed)]);
        return describeViews([...beside].filter(({ view }) => "query" in view));
      },
      (scoped) => scoped === "none"
    );
    console.log(`c-drawn-read step 5:\n${describeViews(rosterSubscribes(frames, opened))}`);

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
    expect(requests, "a list read over HTTP in place of the page's live views").toEqual([]);
    expect(frames.faults).toEqual([]);
  } finally {
    await alice.close();
  }
});
