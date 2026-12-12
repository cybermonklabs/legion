/** @stack real boots the base build and this build over a database of their own and compares the
 *  pages both serve over the same rows */
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import { setLiveSessions } from "./agents";
import {
  type ApprovalRequested,
  devSignInPath,
  e2eAgentToken,
  sessionCookieFrom,
  withOpenedAsk,
} from "./api";
import { type BaseServer, baseBuild, baseWebBuild, bootBuild, stackBinary } from "./base-build";
import { openFilterFields } from "./inbox-filter";
import { inboxList, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { decisionBlock } from "./inbox-reading-pane";
import { agentRowId, holdReadMarks, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { sqlAt } from "./psql";
import { type Browser, expect, type Page, test } from "./test";

/**
 * The check c-inbox-unchanged: the Inbox renders the same page before and after this
 * work, except for the four-entry Type consolidation.
 *
 * The base build (the commit `BASELINE_SHA` names, its server and its dashboard) and this
 * checkout's own build each boot over `ISSUE_UNCHANGED_DATABASE_URL`, a database no other check
 * writes, which this row empties first. This build boots first, so the database holds its schema
 * and the corpus is written through its own writers; the base then serves the same rows over it,
 * as an older build serves a newer schema during a roll. One database gives both pages the same
 * rows, the same ids and the same moments.
 *
 * The corpus holds only rows both builds answer: open asks waiting on the reader, replies in
 * threads they wrote in that somebody else wrote in, an agent's reply to their message, and one
 * open ask waiting on somebody else, which the reader's own list draws nothing of. An answered
 * Question, Decision and Approval each have the reader's write followed by the session's reply.
 * Each row's moment is a minute after the one before, so no two rows tie and no order is the
 * renderer's choice. The row signs the reader in on each build, opens the Inbox at `/` with the
 * default in force, and captures every row's identity, source kind, icon, shape, content, links
 * and `datetime`, the reading pane's structure, the Type entries and counts, the Type bands and
 * their ordered row ids, and every control by its accessible name.
 *
 * The base's six Type entries become four: Comment, Message and Agent message fold into Threads
 * in the filter, the row icons' accessible names and one Type band. Only those fields fold;
 * source kinds, glyphs, row ids, content and controls compare unchanged. Open and answered asks
 * keep their root types. Each saved reply, comment, message and agent Type address must select
 * Threads and exactly the three non-ask conversations, with the Agent conversation intact.
 *
 * The read the Inbox's assignee filter moves to is compared beside the page: for the reader and
 * for the other person, each read as themselves, this head's `GET /api/v1/asks/open?waiting_on=`
 * answers the ask rows the base's `GET /api/v1/inbox?assignee=` answers - the reader two, the
 * other person one - by id both ways, with every field the base answers equal.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The person who reads both pages, and somebody else who writes in their threads. */
const reader = "alice";
const other = "bob";

/** Where the base's dashboard is built. The base's server goes where `baseBuild` builds it. */
const baseWebDirectory = join(tmpdir(), "base-inbox-unchanged");

/** This checkout's own dashboard, which `bun run build:web` builds before the run. */
const headWebDist = fileURLToPath(new URL("../web/dist", import.meta.url));

/** How far apart the corpus's rows are written, so each carries a moment of its own. */
const ROW_GAP_MS = 60_000;

/** Empties `url`, the row's own database, so the build that boots over it first installs its
 *  schema from nothing: every object its own role owns goes, and what the deployment's bootstrap
 *  installed as another role stays - the `vector` extension migration 0072 needs and that role
 *  cannot create. The URL carries a credential, so psql gets it as `sqlAt` passes one, and a
 *  refusal says what psql said and never the command it ran. */
async function emptyDatabase(url: string): Promise<void> {
  try {
    await sqlAt(url, ["drop owned by current_user cascade"]);
  } catch (error) {
    const stderr =
      error instanceof Error && "stderr" in error && typeof error.stderr === "string"
        ? error.stderr
        : "";
    throw new Error(`could not empty ISSUE_UNCHANGED_DATABASE_URL: ${stderr.trim()}`);
  }
}

/** A person, by the session cookie a dev sign-in on a server gave them. */
type Person = { readonly cookie: string };

/** Who writes one call of the seed: a person, or the thread's session, by the agent bearer every
 *  build of the harness takes. */
type Writer = Person | "session";

/** A person's session cookie from `server`'s own dev sign-in. */
async function signedIn(server: BaseServer, login: string): Promise<Person> {
  const response = await fetch(new URL(devSignInPath(login), server.url), { redirect: "manual" });
  const cookie = sessionCookieFrom(response);
  if (response.status !== 302 || cookie === undefined) {
    throw new Error(`the dev sign-in of ${login} answered ${response.status}`);
  }
  return { cookie };
}

/** One write of the seed against `server`, answering its body. */
async function write<T>(
  server: BaseServer,
  writer: Writer,
  method: string,
  path: string,
  body: Record<string, unknown>
): Promise<T> {
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  let payload = body;
  if (writer === "session") {
    headers.Authorization = `Bearer ${e2eAgentToken}`;
    payload = { ...body, actor: { id: THREAD_SESSION.session_id, kind: "session" } };
  } else {
    headers.Cookie = writer.cookie;
    headers.Origin = new URL(server.url).origin;
  }
  const response = await fetch(new URL(path, server.url), {
    body: JSON.stringify(payload),
    headers,
    method,
  });
  if (!response.ok) {
    throw new Error(`${method} ${path} answered ${response.status}: ${await response.text()}`);
  }
  return (response.status === 204 ? undefined : await response.json()) as T;
}

/** One read of `path` from `server` as `person`, answering its body. */
async function read<T>(server: BaseServer, person: Person, path: string): Promise<T> {
  const response = await fetch(new URL(path, server.url), { headers: { Cookie: person.cookie } });
  if (!response.ok) {
    throw new Error(`GET ${path} answered ${response.status}: ${await response.text()}`);
  }
  return (await response.json()) as T;
}

/** The moment the next row is written at: a minute after the one before. */
async function nextRow(): Promise<void> {
  // The corpus gives every row a moment of its own a minute after the last, which the check
  // states, so the order of the rows is the moments' and never a tie the renderer breaks.
  await sleep(ROW_GAP_MS);
}

interface AskRow {
  readonly id: string;
  readonly rootId: string;
  readonly type: "Question" | "Decision" | "Approval";
}

interface Corpus {
  readonly asks: readonly AskRow[];
  readonly threads: readonly string[];
  readonly agent: string;
}

/** Two open asks for the reader, three answered ask threads, three non-ask conversations and
 *  one open ask for the other person. Each page row's newest write is a minute after the last. */
async function seedCorpus(server: BaseServer): Promise<Corpus> {
  await setLiveSessions([THREAD_SESSION]);
  const alice = await signedIn(server, reader);
  const bob = await signedIn(server, other);
  await write(server, alice, "POST", "/api/v1/projects", { key: "CORE", name: "Core" });
  const issue = (title: string) =>
    write<{ key: string; primary_artifact_id: string }>(server, alice, "POST", "/api/v1/issues", {
      project: "CORE",
      title,
    });
  const checklist = await issue("Release checklist");
  const rollout = await issue("Rollout plan");
  for (const { key } of [checklist, rollout]) {
    await write(server, alice, "PATCH", `/api/v1/issues/${key}`, { assignee: reader });
  }

  const checklistAsk = await write<{ id: string }>(
    server,
    "session",
    "POST",
    `/api/v1/issues/${checklist.key}/asks`,
    {
      question: "Approve the release window?",
    }
  );
  await nextRow();
  const comment = await write<{ id: string }>(
    server,
    alice,
    "POST",
    `/api/v1/issues/${checklist.key}/comments`,
    { body: "Is the checklist complete?" }
  );
  await write(server, "session", "POST", `/api/v1/issues/${checklist.key}/comments`, {
    body: "Two items are still open.",
    reply_to: comment.id,
  });
  await nextRow();
  const rolloutAsk = await write<{ id: string }>(
    server,
    "session",
    "POST",
    `/api/v1/issues/${rollout.key}/asks`,
    {
      question: "Roll out region by region?",
    }
  );
  await nextRow();
  const message = await write<{ id: string }>(
    server,
    alice,
    "POST",
    `/api/v1/issues/${rollout.key}/messages`,
    { body: "Who owns the rollback step?" }
  );
  await write(server, bob, "POST", `/api/v1/issues/${rollout.key}/messages`, {
    body: "I own the rollback step.",
    in_reply_to: message.id,
  });
  await nextRow();
  const direct = await write<{ id: string }>(
    server,
    alice,
    "POST",
    `/api/v1/agents/${THREAD_SESSION.session_id}/messages`,
    { body: "Please check the staging gate.", delivery: "btw" }
  );
  await write(server, "session", "POST", `/api/v1/messages/${direct.id}/reply`, {
    attempt: 1,
    body: "The staging gate is open.",
  });
  await nextRow();
  const capacity = await issue("Capacity review");
  await write(server, alice, "PATCH", `/api/v1/issues/${capacity.key}`, { assignee: other });
  await write(server, "session", "POST", `/api/v1/issues/${capacity.key}/asks`, {
    question: "Add a second runner?",
  });

  await nextRow();
  const questionIssue = await issue("Mirror window");
  const question = await write<{ id: string }>(
    server,
    "session",
    "POST",
    `/api/v1/issues/${questionIssue.key}/asks`,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Which window does the mirror replay?",
    }
  );
  await write(server, alice, "POST", `/api/v1/asks/${question.id}/answer`, {
    expected_edited_at: null,
    selected: ["Ship"],
  });
  await write(server, alice, "POST", `/api/v1/issues/${questionIssue.key}/comments`, {
    ask_id: question.id,
    body: "Use the shipping window.",
  });
  await write(server, "session", "POST", `/api/v1/issues/${questionIssue.key}/comments`, {
    ask_id: question.id,
    body: "Noted.",
  });

  await nextRow();
  const decisionIssue = await issue("Mirror order");
  await write(server, alice, "POST", `/api/v1/issues/${decisionIssue.key}/artifacts`, {
    content: decisionBlock("mirror-order", "Which mirror ships first?", ["East", "West"]).join(
      "\n"
    ),
    name: "order.md",
  });
  let decisionId: string | undefined;
  await expect
    .poll(
      async () => {
        const open = await read<{ asks: { id: string; block_id: string | null }[] | null }>(
          server,
          alice,
          `/api/v1/asks/open?waiting_on=${reader}&thread=1`
        );
        decisionId = (open.asks ?? []).find((ask) => ask.block_id === "mirror-order")?.id;
        return decisionId !== undefined;
      },
      { intervals: [50, 100, 200, 500] }
    )
    .toBe(true);
  if (decisionId === undefined) throw new Error("the decision block opened no ask");
  await write(server, alice, "POST", `/api/v1/asks/${decisionId}/answer`, {
    expected_edited_at: null,
    selected: ["East"],
  });
  await write(server, alice, "POST", `/api/v1/issues/${decisionIssue.key}/comments`, {
    ask_id: decisionId,
    body: "Start with the eastern mirror.",
  });
  await write(server, "session", "POST", `/api/v1/issues/${decisionIssue.key}/comments`, {
    ask_id: decisionId,
    body: "East first, then.",
  });

  await nextRow();
  const approvalIssue = await issue("Window spec");
  const { ask: approval } = withOpenedAsk(
    await write<ApprovalRequested>(
      server,
      "session",
      "POST",
      `/api/v1/artifacts/${approvalIssue.primary_artifact_id}/approval-requests`,
      { summary: "The window draft." }
    )
  );
  await write(
    server,
    alice,
    "POST",
    `/api/v1/artifacts/${approvalIssue.primary_artifact_id}/reviews`,
    { state: "approved" }
  );
  await write(server, alice, "POST", `/api/v1/issues/${approvalIssue.key}/comments`, {
    ask_id: approval.id,
    body: "The window is approved.",
  });
  await write(server, "session", "POST", `/api/v1/issues/${approvalIssue.key}/comments`, {
    ask_id: approval.id,
    body: "Shipping the window.",
  });

  const agent = agentRowId(direct.id);
  return {
    agent,
    asks: [
      { id: checklistAsk.id, rootId: checklistAsk.id, type: "Question" },
      { id: rolloutAsk.id, rootId: rolloutAsk.id, type: "Question" },
      { id: replyRowId(question.id), rootId: question.id, type: "Question" },
      { id: replyRowId(decisionId), rootId: decisionId, type: "Decision" },
      { id: replyRowId(approval.id), rootId: approval.id, type: "Approval" },
    ],
    threads: [replyRowId(comment.id), replyRowId(message.id), agent],
  };
}

interface DrawnRow {
  readonly id: string;
  readonly kind: string;
  readonly icon: string;
  readonly glyph: string;
  readonly moment: string;
  readonly text: string;
  readonly links: readonly string[];
  readonly shape: readonly string[];
}

interface DrawnBand {
  readonly heading: string;
  readonly rows: readonly string[];
}

/** What one build's Inbox draws, in the parts the check compares. */
interface Drawn {
  /** Each row's identity, source kind, icon, moment, text, links and shape, top to bottom. */
  readonly rows: readonly DrawnRow[];
  /** The reading pane of the row the page opens with, as its elements nest: each element's tag,
   *  role and test id, indented by its depth. */
  readonly pane: readonly string[];
  /** The Type filter's entries, in order, by their accessible names. */
  readonly typeEntries: readonly string[];
  /** The Type bands' headings and each band's row ids, top to bottom. */
  readonly bands: readonly DrawnBand[];
  /** Every control of the page by its accessible name, in document order. */
  readonly controls: readonly string[];
}

const CONTROLS = [
  "a[href]",
  "button",
  "input",
  "select",
  "textarea",
  "summary",
  '[role="button"]',
  '[role="link"]',
  '[role="checkbox"]',
  '[role="switch"]',
  '[role="tab"]',
  '[role="menuitem"]',
  '[role="combobox"]',
].join(", ");

/** The reading pane's structure, as `Drawn.pane` holds it. */
function paneStructure(page: Page): Promise<string[]> {
  return page.getByTestId("inbox-pane").evaluate((pane) => {
    const lines: string[] = [];
    const walk = (element: Element, depth: number) => {
      const role = element.getAttribute("role");
      const testId = element.getAttribute("data-testid");
      lines.push(
        `${"  ".repeat(depth)}${element.tagName.toLowerCase()}` +
          `${role === null ? "" : ` role=${role}`}${testId === null ? "" : ` testid=${testId}`}`
      );
      for (const child of element.children) walk(child, depth + 1);
    };
    walk(pane, 0);
    return lines;
  });
}

/** The row snapshot keeps raw kinds and content separate from the icon label that may fold. */
async function drawnRows(page: Page): Promise<DrawnRow[]> {
  return page.locator("[data-inbox-row]").evaluateAll((nodes) =>
    nodes.map((row) => {
      const icon = row.querySelector("[data-inbox-kind]");
      const text = row.cloneNode(true) as Element;
      // The rendered age is the clock's, not the row's: the moment is its `datetime`.
      for (const time of text.querySelectorAll("time")) time.textContent = "";
      const shape: string[] = [];
      const walk = (element: Element, depth: number) => {
        const role = element.getAttribute("role");
        const testId = element.getAttribute("data-testid");
        shape.push(
          `${"  ".repeat(depth)}${element.tagName.toLowerCase()}` +
            `${role === null ? "" : ` role=${role}`}${testId === null ? "" : ` testid=${testId}`}`
        );
        for (const child of element.children) walk(child, depth + 1);
      };
      walk(row, 0);
      return {
        glyph: icon?.textContent ?? "",
        icon: icon?.getAttribute("aria-label") ?? "",
        id: row.getAttribute("data-inbox-row") ?? "",
        kind: icon?.getAttribute("data-inbox-kind") ?? "",
        links: [...row.querySelectorAll("a[href]")].map((link) => link.getAttribute("href") ?? ""),
        moment: row.querySelector("time")?.getAttribute("datetime") ?? "",
        shape,
        text: (text.textContent ?? "").replace(/\s+/g, " ").trim(),
      };
    })
  );
}

/** Signs the reader in on `server` and captures its Inbox as `Drawn` holds it. */
async function capture(
  browser: Browser,
  server: BaseServer,
  corpus: Corpus,
  side: string
): Promise<Drawn> {
  const context = await browser.newContext();
  try {
    const signIn = await context.request.get(new URL(devSignInPath(reader), server.url).href, {
      maxRedirects: 0,
    });
    expect(signIn.status(), `the dev sign-in on ${server.url}`).toBe(302);
    const page = await context.newPage();
    // The page marks read what the reader is shown, which would change what the other build then
    // draws of the same rows: every mark is held, so both draw the corpus as it was written.
    await holdReadMarks(page);
    await page.goto(new URL("/", server.url).href);
    const rows = page.locator("[data-inbox-row]");
    const ids = [...corpus.asks.map((ask) => ask.id), ...corpus.threads].sort();
    await expect
      .poll(async () => (await drawnIds(page)).sort(), {
        message: `${side}: every seeded row by id`,
      })
      .toEqual(ids);
    await expect(page.locator('[data-inbox-selected="true"]')).toHaveCount(1);
    // The page selects its first row as its reads land, and the asks' read and the threads' read
    // land in either order, so the row it opens with is whichever was in first. The pane captured
    // is the one of the list's top row once every row is in, the row it opens with once it has
    // them all, which each build is then shown alike.
    await selectRow(page, (await rows.first().getAttribute("data-inbox-row")) ?? "");
    // The pane draws what it reads as each read lands; it is captured once it is loading nothing
    // and two reads of it a second apart agree.
    await expect(page.getByTestId("inbox-pane").locator('[aria-busy="true"]')).toHaveCount(0);
    let last = "";
    await expect
      .poll(
        async () => {
          const now = (await paneStructure(page)).join("\n");
          const settled = now === last;
          last = now;
          return settled;
        },
        { intervals: [1000], timeout: 30_000 }
      )
      .toBe(true);
    const pane = last.split("\n");
    const capturedRows = await drawnRows(page);
    const controls = await page.locator(CONTROLS).evaluateAll((nodes) =>
      nodes.map((node) => {
        const element = node as HTMLElement;
        const labelledBy = (element.getAttribute("aria-labelledby") ?? "")
          .split(/\s+/)
          .map((id) => (id === "" ? "" : (document.getElementById(id)?.textContent ?? "")))
          .join(" ");
        const own =
          element.getAttribute("aria-label") ??
          (labelledBy.trim() !== ""
            ? labelledBy
            : element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement
              ? (element.labels?.[0]?.textContent ?? element.placeholder)
              : (element.textContent ?? ""));
        const name = (own.trim() === "" ? (element.getAttribute("title") ?? "") : own)
          .replace(/\s+/g, " ")
          .trim();
        return `${element.getAttribute("role") ?? element.tagName.toLowerCase()}: ${name}`;
      })
    );
    await openFilterFields(page);
    await page.getByRole("button", { name: "Filter by type" }).click();
    const options = page.getByRole("listbox", { name: "Type options" }).getByRole("option");
    await expect(options).not.toHaveCount(0);
    const typeEntries = await options.evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("aria-label") ?? "")
    );
    await page.keyboard.press("Escape");
    await page.goto(new URL("/?group=type", server.url).href);
    await expect
      .poll(async () => (await drawnIds(page)).sort(), { message: `${side}: Type bands' row ids` })
      .toEqual(ids);
    const bands = await inboxList(page)
      .locator("h2 button")
      .evaluateAll((headings) =>
        headings.map((heading) => {
          const ids: string[] = [];
          let sibling = heading.closest("li")?.nextElementSibling;
          while (
            sibling !== null &&
            sibling !== undefined &&
            sibling.querySelector("h2") === null
          ) {
            const id = sibling.getAttribute("data-inbox-row");
            if (id !== null) ids.push(id);
            sibling = sibling.nextElementSibling;
          }
          return { heading: (heading.textContent ?? "").trim(), rows: ids };
        })
      );
    return { bands, controls, pane, rows: capturedRows, typeEntries };
  } finally {
    await context.close();
  }
}

/** Folds only the three Type labels, filter counts and band membership the contract names.
 *  The merged band's order comes from the base page's ungrouped row order, not its band order. */
function consolidated(base: Drawn): Drawn {
  const threadIds = new Set(base.bands.slice(3).flatMap((band) => band.rows));
  const threads = base.rows.filter((row) => threadIds.has(row.id));
  return {
    ...base,
    bands: [
      ...base.bands.slice(0, 3),
      { heading: `Threads (${threads.length})`, rows: threads.map((row) => row.id) },
    ],
    rows: base.rows.map((row) =>
      row.kind === "comment" || row.kind === "message" || row.kind === "agent"
        ? { ...row, icon: "Threads" }
        : row
    ),
    typeEntries: [...base.typeEntries.slice(0, 3), `Threads, ${threads.length} rows`],
  };
}

/** Each historical Type address selects the same three conversations, not any ask thread. */
async function expectThreadAliases(
  browser: Browser,
  server: BaseServer,
  corpus: Corpus,
  unfiltered: readonly DrawnRow[]
): Promise<void> {
  const context = await browser.newContext();
  try {
    const signIn = await context.request.get(new URL(devSignInPath(reader), server.url).href, {
      maxRedirects: 0,
    });
    expect(signIn.status(), `the alias reader's dev sign-in on ${server.url}`).toBe(302);
    const page = await context.newPage();
    await holdReadMarks(page);
    const expected = unfiltered.filter((row) => corpus.threads.includes(row.id));
    for (const type of ["reply", "comment", "message", "agent"]) {
      const address = `/?type=${type}`;
      await page.goto(new URL(address, server.url).href);
      await expect
        .poll(() => drawnIds(page), { message: `${address}: exactly the three non-ask row ids` })
        .toEqual(expected.map((row) => row.id));
      await expect
        .poll(() => drawnRows(page), {
          message: `${address}: content, kinds, glyphs, links and attribution`,
        })
        .toEqual(expected);
      await openFilterFields(page);
      await page.getByRole("button", { name: "Filter by type" }).click();
      const selected = page
        .getByRole("listbox", { name: "Type options" })
        .getByRole("option", { selected: true });
      await expect(selected, `${address}: only canonical Threads is selected`).toHaveCount(1);
      await expect(selected, `${address}: the selected Type`).toHaveAttribute(
        "aria-label",
        "Threads, 3 rows"
      );
      await page.keyboard.press("Escape");
      await page.keyboard.press("Escape");
      const agent = inboxRow(page, corpus.agent);
      await expect(agent, `${address}: the Agent conversation's content`).toContainText(
        "Please check the staging gate."
      );
      await expect(agent, `${address}: the Agent conversation's session`).toContainText(
        THREAD_SESSION.session_id
      );
      await expect(
        agent.locator("[data-inbox-owner]").first(),
        `${address}: the Agent conversation's destination`
      ).toHaveAttribute("href", `/agents/${THREAD_SESSION.session_id}/live`);
      await selectRow(page, corpus.agent);
      await expect(
        inboxPane(page),
        `${address}: selecting the Agent row opens its conversation`
      ).toContainText("The staging gate is open.");
      await expect(
        inboxPane(page),
        `${address}: the reply keeps its session attribution`
      ).toContainText(THREAD_SESSION.title);
    }
  } finally {
    await context.close();
  }
}

/** Every way `head` differs from `expected`, each printed with the side it came from: an entry one
 *  side draws more often than the other, then the first place the two orders part, with both
 *  orders. A structure (`ordered`) is told apart by the first place it parts alone, since one
 *  element of it repeats as often as the tree holds one. */
function differences(
  part: string,
  expected: readonly string[],
  head: readonly string[],
  { ordered = false }: { readonly ordered?: boolean } = {}
): string[] {
  const found: string[] = [];
  if (!ordered) {
    const counted = (values: readonly string[], value: string) =>
      values.filter((candidate) => candidate === value).length;
    for (const entry of new Set([...expected, ...head])) {
      const onHead = counted(head, entry);
      const onBase = counted(expected, entry);
      if (onHead > onBase) {
        found.push(
          `${part}: ${JSON.stringify(entry)} is present on this head and absent on the base`
        );
      } else if (onBase > onHead) {
        found.push(
          `${part}: ${JSON.stringify(entry)} is present on the base and absent on this head`
        );
      }
    }
  }
  const at = expected.findIndex((value, index) => value !== head[index]);
  if (found.length === 0 && (at !== -1 || expected.length !== head.length)) {
    const index = at === -1 ? expected.length : at;
    found.push(
      `${part}: the orders part at ${index + 1}, the base build (with the Type fold) drawing ` +
        `${JSON.stringify(expected[index])} and this head ${JSON.stringify(head[index])}` +
        `\n  base build (with the Type fold):\n    ${expected.join("\n    ")}` +
        `\n  this head:\n    ${head.join("\n    ")}`
    );
  }
  return found;
}

// SLOW(>=2s): builds and boots both releases, then seeds each row a minute after the last.
test("the inbox renders the same page before and after the one read, but for the four-entry Type consolidation", async ({
  browser,
}) => {
  // The base build and its dashboard are built once per commit, which the first run pays for,
  // and the corpus is written a minute a row.
  test.setTimeout(3_600_000);
  const build = await baseBuild();
  if ("skip" in build) {
    test.skip(true, build.skip);
    return;
  }
  const web = await baseWebBuild(baseWebDirectory);
  if ("skip" in web) {
    test.skip(true, web.skip);
    return;
  }
  const databaseUrl = (process.env.ISSUE_UNCHANGED_DATABASE_URL ?? "").trim();
  if (databaseUrl === "") {
    throw new Error(
      "ISSUE_UNCHANGED_DATABASE_URL names no database: this row boots both builds over a " +
        "database of its own, which no other check writes"
    );
  }
  await emptyDatabase(databaseUrl);

  let head: BaseServer | undefined;
  let base: BaseServer | undefined;
  try {
    head = await bootBuild(stackBinary(), { databaseUrl, webDist: headWebDist });
    const corpus = await seedCorpus(head);
    base = await bootBuild(build.binary, { databaseUrl, webDist: web.webDist });
    const before = await capture(browser, base, corpus, "the base build");
    const after = await capture(browser, head, corpus, "this head");
    for (const [name, drawn] of [
      ["the base build", before],
      ["this head", after],
    ] as const) {
      await test.info().attach(`what ${name} draws`, {
        body: JSON.stringify(drawn, null, 2),
        contentType: "application/json",
      });
    }
    // Capture required every ask row by id on BOTH builds before any type comparison.
    for (const [side, drawn] of [
      ["the base build", before],
      ["this head", after],
    ] as const) {
      for (const ask of corpus.asks) {
        const row = drawn.rows.find((candidate) => candidate.id === ask.id);
        expect(
          row,
          `${side}: root ${ask.type} ${ask.rootId}, required row ${ask.id}`
        ).toBeDefined();
        expect(row?.icon, `${side}: root ${ask.type} ${ask.rootId}, row ${ask.id}'s Type`).toBe(
          ask.type
        );
        expect(
          row?.kind,
          `${side}: root ${ask.type} ${ask.rootId}, row ${ask.id}'s source kind`
        ).toBe(ask.type.toLowerCase());
      }
    }

    // Both complete inventories are required, in their exact order and with their counts.
    expect(before.typeEntries, "the base's exact six Type entries and counts").toEqual([
      "Question, 3 rows",
      "Decision, 1 rows",
      "Approval, 1 rows",
      "Comment, 1 rows",
      "Message, 1 rows",
      "Agent message, 1 rows",
    ]);
    expect(after.typeEntries, "this head's exact four Type entries and counts").toEqual([
      "Question, 3 rows",
      "Decision, 1 rows",
      "Approval, 1 rows",
      "Threads, 3 rows",
    ]);
    expect(
      before.bands.map((band) => band.heading),
      "the base's six Type bands"
    ).toEqual([
      "Questions (3)",
      "Decisions (1)",
      "Approvals (1)",
      "Comments (1)",
      "Messages (1)",
      "Agent messages (1)",
    ]);
    expect(
      after.bands.map((band) => band.heading),
      "this head's four Type bands"
    ).toEqual(["Questions (3)", "Decisions (1)", "Approvals (1)", "Threads (3)"]);
    for (const [kind, label, glyph] of [
      ["comment", "Comment", "❝"],
      ["message", "Message", "✉\uFE0E"],
      ["agent", "Agent message", "✦"],
    ]) {
      const onBase = before.rows.filter((row) => row.kind === kind);
      const onHead = after.rows.filter((row) => row.kind === kind);
      expect(onBase, `the base's ${kind} row`).toHaveLength(1);
      expect(onHead, `this head's distinct ${kind} row`).toHaveLength(1);
      expect(onBase[0]?.icon, `the base's ${kind} icon`).toBe(label);
      expect(onHead[0]?.icon, `this head's ${kind} icon`).toBe("Threads");
      expect(onBase[0]?.glyph, `the base's ${kind} glyph`).toBe(glyph);
      expect(onHead[0]?.glyph, `this head's ${kind} glyph`).toBe(glyph);
    }
    const baseThreads = before.bands.slice(3).flatMap((band) => band.rows);
    expect(baseThreads.slice().sort(), "the base's three non-ask bands, each row once").toEqual(
      corpus.threads.slice().sort()
    );
    // Every other difference fails the run.
    const expected = consolidated(before);
    const found = [
      ...differences(
        "row",
        expected.rows.map((row) => JSON.stringify(row)),
        after.rows.map((row) => JSON.stringify(row))
      ),
      ...differences("reading pane", expected.pane, after.pane, { ordered: true }),
      ...differences("Type entry", expected.typeEntries, after.typeEntries),
      ...differences(
        "Type band",
        expected.bands.map((band) => JSON.stringify(band)),
        after.bands.map((band) => JSON.stringify(band))
      ),
      ...differences("control", expected.controls, after.controls),
    ];
    expect(found, found.join("\n")).toEqual([]);
    await expectThreadAliases(browser, head, corpus, after.rows);

    // The read the Inbox's assignee filter moves to: `GET /api/v1/asks/open?waiting_on=` on this
    // head answers each seeded person, read as that person, the ask rows the base's
    // `GET /api/v1/inbox?assignee=` answers them - the same rows by id both ways, and every field
    // the base answers equal on this head's row.
    for (const [login, count] of [
      [reader, 2],
      [other, 1],
    ] as const) {
      const onBase = await read<Record<string, unknown>[]>(
        base,
        await signedIn(base, login),
        `/api/v1/inbox?assignee=${login}`
      );
      const onHead =
        (
          await read<{ asks: Record<string, unknown>[] | null }>(
            head,
            await signedIn(head, login),
            `/api/v1/asks/open?waiting_on=${login}&thread=1`
          )
        ).asks ?? [];
      const ids = (rows: readonly Record<string, unknown>[]) =>
        rows.map((row) => String(row.id)).sort();
      expect(ids(onBase), `${login}'s asks on the base build`).toHaveLength(count);
      expect(ids(onHead), `${login}'s asks on this head, by id`).toEqual(ids(onBase));
      for (const row of onBase) {
        const answered = onHead.find((candidate) => candidate.id === row.id) ?? {};
        const shared = Object.fromEntries(Object.keys(row).map((key) => [key, answered[key]]));
        expect(shared, `${login}'s ask ${String(row.id)}, every field the base answers`).toEqual(
          row
        );
      }
    }
  } finally {
    await base?.stop();
    await head?.stop();
  }
});
