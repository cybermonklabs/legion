/** @stack real a pinned question, comment and message are seeded, a project is shared in the server, and the case cuts the live socket and answers the pins' own reads. */
import type { Page, WebSocketRoute } from "@playwright/test";

import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  putIssueState,
  putProjectAccessPerson,
} from "./api";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { type Browser, expect, test } from "./test";
import { asUser } from "./users";

const WORDS = {
  ask: "Does the harbour lantern hang",
  comment: "The painter keeps the ladder",
  message: "Bring the brass hooks along",
} as const;
type Kind = keyof typeof WORDS;
type Answer = "answers" | 403 | 503;

const focusOf = (page: Page) =>
  page.evaluate(() => {
    const { activeElement: on } = document;
    return on === null || on === document.body
      ? "BODY"
      : `${on.tagName} ${on.getAttribute("aria-label") ?? on.textContent?.slice(0, 40)}`;
  });

async function open(browser: Browser, tab: "Comments" | "Pinned") {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  const issue = await createIssue({ project: "CORE", title: "Hang the lantern" });
  const ids = {
    ask: (await createAsk(issue.key, { question: WORDS.ask })).id,
    comment: (await createComment(issue.key, { body: WORDS.comment })).id,
    message: (await createMessage(issue.key, { body: WORDS.message })).id,
  };
  await sql(
    "update projects set owner = 'alice', visibility = 'private' where key in ('CORE', 'OTHER')"
  );
  await putIssueState(issue.key, {
    dismissed: Object.entries(ids).map(([kind, id]) => `pinned_items:${kind}:${id}`),
  });
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  const page = await alice.newPage();
  const state = {
    answer: undefined as Answer | undefined,
    asked: [] as string[],
    feed: [] as unknown[],
    incomplete: false,
    of: "ask" as Kind,
  };
  const sockets = new Set<WebSocketRoute>();
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    sockets.add(route);
    const upstream = route.connectToServer();
    route.onMessage((message) => upstream.send(message));
    upstream.onMessage((message) => {
      const text = String(message);
      if (text.includes('"events_start"')) {
        const frame = JSON.parse(text) as { replay_complete?: boolean };
        if (state.incomplete) frame.replay_complete = false;
        state.feed.push(frame.replay_complete);
        route.send(JSON.stringify(frame));
        return;
      }
      const change = /"(project\.access_changed|access_group\.changed)"/u.exec(text);
      if (change !== null) state.feed.push(change[1]);
      route.send(message);
    });
  });
  const reads = {
    ask: /\/issues\/[^/]+\/asks$/u,
    comment: new RegExp(`/comments/${ids.comment}$`, "u"),
    message: new RegExp(`/messages/${ids.message}$`, "u"),
  };
  await page.route("**/api/**", async (route) => {
    const { pathname } = new URL(route.request().url());
    const kind = (Object.keys(reads) as Kind[]).find((each) => reads[each].test(pathname));
    if (route.request().method() !== "GET" || kind === undefined || state.answer === undefined) {
      return route.fallback();
    }
    const answer = kind === state.of ? state.answer : "answers";
    state.asked.push(`${kind} ${answer}`);
    if (answer === "answers") {
      const response = await route.fetch();
      const body = (await response.text()).replaceAll(WORDS[kind], `${WORDS[kind]} anew`);
      return route.fulfill({ body, response });
    }
    return route.fulfill({
      json: { code: answer === 403 ? "FORBIDDEN" : "UNAVAILABLE", error: "no" },
      status: answer,
    });
  });
  await page.goto(`/issues/${issue.key}/activity`);
  const margin = page.getByTestId("margin-sheet");
  await margin.getByRole("tab", { exact: true, name: tab }).click();
  const card = (kind: Kind) => margin.getByRole("article").filter({ hasText: WORDS[kind] });
  if (tab === "Pinned") {
    for (const kind of Object.keys(WORDS) as Kind[]) await expect(card(kind)).toHaveCount(1);
  }
  await expect
    .poll(() => state.feed.filter((each) => typeof each === "boolean").length, {
      message: "STEP the live feed runs",
      timeout: 20_000,
    })
    .toBeGreaterThan(0);
  await page.waitForTimeout(3000);
  const cut = async () => {
    const lost = [...sockets];
    sockets.clear();
    for (const route of lost) await route.close({ code: 1012 });
  };
  const happens = {
    "a change of access": async () => {
      await putProjectAccessPerson("OTHER", "mallory@example.com", { login: "alice" });
      await expect
        .poll(() => state.feed.some((each) => typeof each === "string"), {
          message: "STEP the page got the change of access",
          timeout: 20_000,
        })
        .toBe(true);
    },
    "a gap": async () => {
      state.incomplete = true;
      await cut();
      await expect
        .poll(() => state.feed.includes(false), { message: "STEP the gap", timeout: 20_000 })
        .toBe(true);
      state.incomplete = false;
    },
  } as const;
  return { alice, card, cut, happens, page, state };
}

const KINDS = ["ask", "comment", "message"] as const;
const HAPPENS = ["a change of access", "a gap"] as const;

for (const kind of KINDS) {
  for (const what of HAPPENS) {
    for (const answer of [403, "answers", 503] as const) {
      const ends = {
        403: "goes when its read is refused",
        503: "stays through a 503 and is read again once Dispatch answers",
        answers: "shows its newer words and keeps the focus",
      }[answer];
      // SLOW(>=2s): a page load, a change in the server and a read that fails with its tries.
      test(`pinned again: after ${what}, a pinned ${kind} ${ends}`, async ({ browser }) => {
        test.setTimeout(120_000);
        const { alice, card, cut, happens, page, state } = await open(browser, "Pinned");
        try {
          const own = card(kind);
          const unpin = own.getByRole("button", { name: "Unpin" });
          await unpin.focus();
          state.of = kind;
          state.answer = answer;
          await happens[what]();
          const newer = own.filter({ hasText: `${WORDS[kind]} anew` });
          const drawn = async () =>
            (await own.count()) === 0 ? "gone" : (await newer.count()) === 0 ? "old" : "newer";
          await page.waitForTimeout(6000);
          const first = `${await drawn()}, focus ${await focusOf(page)}, asked ${state.asked.join(",")}`;
          if (answer === 503) {
            state.answer = "answers";
            await cut();
            await page.waitForTimeout(8000);
          }
          console.log(
            `SAID pinned-${kind}-${what.replaceAll(" ", "-")}-${answer} ${first} | end ${await drawn()}, focus ${await focusOf(page)}, asked ${state.asked.join(",")}`
          );
          if (answer === 403) {
            await expect(own).toHaveCount(0);
            for (const other of KINDS) if (other !== kind) await expect(card(other)).toHaveCount(1);
          } else {
            if (answer === 503) expect(first, "the words stay through a 503").toMatch(/^old/u);
            await expect(newer).toHaveCount(1);
            await expect(unpin).toBeFocused();
          }
        } finally {
          await alice.close();
        }
      });
    }
  }
}

for (const what of HAPPENS) {
  // SLOW(>=2s): a page load and a change in the server.
  test(`pinned again: after ${what}, no pinned comment or message is read while Pinned is closed`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const { alice, happens, page, state } = await open(browser, "Comments");
    try {
      state.answer = "answers";
      await happens[what]();
      await page.waitForTimeout(6000);
      console.log(`SAID pinned-closed-${what.replaceAll(" ", "-")} asked ${state.asked.join(",")}`);
      expect(state.asked.filter((each) => !each.startsWith("ask"))).toEqual([]);
    } finally {
      await alice.close();
    }
  });
}
