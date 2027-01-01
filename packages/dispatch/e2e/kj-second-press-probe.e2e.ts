/** @stack real a probe of the second click on Answer with a reply typed on the next item. */
import { setTimeout as sleep } from "node:timers/promises";

import type { Locator, Page } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { selectRow } from "./inbox-pane";
import { asSession, openThread, seedAskThread } from "./inbox-threads";
import { expect, test } from "./test";

const PROJECT = "TWICE";
const LATE_MS = 4_000;
const WAIT_MS = 9_000;

async function question(title: string): Promise<string> {
  const issue = await createIssue({ assignee: "alice", force: true, project: PROJECT, title });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship the ${title}?` },
    asSession()
  );
  return ask.id;
}

async function boxOf(control: Locator) {
  await expect(control).toBeVisible();
  const box = await control.boundingBox();
  if (box === null) throw new Error("the control has no box");
  return box;
}

function recorder() {
  const w = window as unknown as Record<string, unknown>;
  const ids = new WeakMap<Element, number>();
  let count = 0;
  const idOf = (element: Element) => {
    const known = ids.get(element);
    if (known !== undefined) return known;
    count += 1;
    ids.set(element, count);
    return count;
  };
  const log: Record<string, unknown>[] = [];
  let last = "";
  let spot: { x: number; y: number } | null = null;
  let frame = 0;
  let watched: Element | null = null;
  const push = (entry: Record<string, unknown>) => {
    if (log.length < 600) log.push({ t: Math.round(performance.now()), ...entry });
  };
  const original = window.fetch.bind(window);
  const wrapped = async (input: RequestInfo | URL, init?: RequestInit) => {
    const href = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const method = (
      init?.method ?? (input instanceof Request ? input.method : "GET")
    ).toUpperCase();
    const url = new URL(href, location.href);
    const path = `${url.pathname}${url.search.length > 60 ? `${url.search.slice(0, 60)}…` : url.search}`;
    if (spot !== null) push({ ev: "req", m: method, p: path });
    try {
      const response = await original(input, init);
      if (spot !== null) push({ ev: "res", m: method, p: path, s: response.status });
      return response;
    } catch (error) {
      if (spot !== null) push({ ev: "fail", m: method, p: path, e: String(error) });
      throw error;
    }
  };
  window.fetch = Object.assign(wrapped, { preconnect: window.fetch.preconnect });
  const describe = (element: Element | null) => {
    if (element === null) return null;
    const reply = [...document.querySelectorAll("button")].find(
      (button) => button.contains(element) && /Repl/.test(button.textContent ?? "")
    );
    return {
      card: element.closest("[data-ask-card]")?.getAttribute("data-ask-card")?.slice(0, 8) ?? null,
      cls: (element.getAttribute("class") ?? "").slice(0, 60),
      foot: element.closest("[data-held-foot]") !== null,
      reply: reply === undefined ? null : idOf(reply),
      tag: element.tagName,
      testid: element.closest("[data-testid]")?.getAttribute("data-testid") ?? null,
      text: (element.textContent ?? "").trim().slice(0, 40),
    };
  };
  const sample = () => {
    if (spot === null) return;
    const pane = document.querySelector('[data-testid="inbox-pane"]');
    const buttons = pane
      ? [...pane.querySelectorAll("button")].filter((button) =>
          /^Repl/.test((button.textContent ?? "").trim())
        )
      : [];
    const round = (n: number) => Math.round(n * 10) / 10;
    const state = {
      buttons: buttons.map((button) => {
        const rect = button.getBoundingClientRect();
        return {
          card:
            button.closest("[data-ask-card]")?.getAttribute("data-ask-card")?.slice(0, 8) ?? null,
          dis: button.getAttribute("aria-disabled"),
          foot: button.closest("[data-held-foot]") !== null,
          h: round(rect.height),
          id: idOf(button),
          text: (button.textContent ?? "").trim(),
          w: round(rect.width),
          x: round(rect.x),
          y: round(rect.y),
        };
      }),
      cards: [...document.querySelectorAll("[data-inbox-pane-content] [data-ask-card]")].map(
        (card) => card.getAttribute("data-ask-card")?.slice(0, 8)
      ),
      hit: describe(document.elementFromPoint(spot.x, spot.y)),
      selected:
        document
          .querySelector('[data-inbox-selected="true"]')
          ?.getAttribute("data-inbox-row")
          ?.slice(0, 14) ?? null,
      slot: (() => {
        const slot = document.querySelector("[data-held-foot-slot]");
        if (slot === null) return null;
        const rect = slot.getBoundingClientRect();
        return { h: round(rect.height), y: round(rect.y) };
      })(),
      watched:
        watched === null
          ? null
          : {
              connected: watched.isConnected,
              dis: watched.getAttribute("aria-disabled"),
              id: idOf(watched),
              y: round(watched.getBoundingClientRect().y),
            },
    };
    const signature = JSON.stringify(state);
    if (signature !== last) {
      last = signature;
      push({ ev: "frame", ...state });
    }
  };
  const tick = () => {
    sample();
    frame = requestAnimationFrame(tick);
  };
  w.__kjStart = (at: { x: number; y: number }) => {
    spot = at;
    push({ ev: "start", spot: at });
    frame = requestAnimationFrame(tick);
  };
  w.__kjWatch = (element: Element) => {
    watched = element;
    push({ ev: "handle", id: idOf(element), connected: element.isConnected });
  };
  w.__kjNote = (what: string) => push({ ev: "note", what });
  w.__kjStop = () => {
    sample();
    cancelAnimationFrame(frame);
    spot = null;
    return log;
  };
}

type Variant = "inbox" | "scoped" | "asked" | "replies" | "pinned";

async function lateAfterPress(page: Page, variant: Variant, first: string): Promise<void> {
  await page.route(
    (url) =>
      url.pathname.startsWith("/api/") &&
      (((variant === "inbox" || variant === "scoped") && url.pathname === "/api/v2/me/inbox") ||
        (variant === "asked" && url.pathname === `/api/v1/asks/${first}`) ||
        (variant === "replies" && url.pathname === "/api/v1/me/replies") ||
        (variant === "pinned" && url.pathname === "/api/v1/issues")),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      await sleep(LATE_MS);
      await route.fallback();
    }
  );
}

test.use({ hasTouch: true });

for (const variant of ["inbox", "scoped", "asked", "replies", "pinned"] as const) {
  // SLOW(>=2s): seeds a question and an answered one, answers the first, and records the pane.
  test(`probe ${variant}: the second click on Answer and the Reply button under it`, async ({
    page,
  }, testInfo) => {
    test.setTimeout(90_000);
    const words = "Not meant to go yet.";
    await page.setViewportSize({ width: 1280, height: 900 });
    await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
    const first = await question("ledger");
    const issue = await createIssue({
      assignee: "alice",
      force: true,
      project: PROJECT,
      title: "mirror",
    });
    const next = await seedAskThread(issue.key, "Ship the mirror?", "Which window do you mean?");
    await page.addInitScript(recorder);

    const pane = await openThread(page, next);
    await pane.getByRole("textbox", { name: "Reply" }).fill(words);
    const reply = (
      variant === "scoped" ? pane.locator(`[data-ask-card="${next}"]`) : pane
    ).getByRole("button", { exact: true, name: "Reply" });
    const replyBox = await boxOf(reply);
    await selectRow(page, first);
    const card = pane.locator(`[data-ask-card="${first}"]`);
    await card.getByRole("radio", { name: "Ship" }).check();
    const answerBox = await boxOf(card.getByRole("button", { exact: true, name: "Answer" }));

    const left = Math.max(answerBox.x, replyBox.x);
    const right = Math.min(answerBox.x + answerBox.width, replyBox.x + replyBox.width);
    const drop = replyBox.y - answerBox.y;
    const [higher, by] = drop > 0 ? [first, drop] : [next, -drop];
    await page.addStyleTag({ content: `[data-ask-card="${higher}"] { margin-top: ${by}px; }` });
    const spot = {
      x: (left + right) / 2,
      y: Math.max(answerBox.y, replyBox.y) + answerBox.height / 2,
    };
    await lateAfterPress(page, variant, first);
    await page.evaluate(
      (at) => (window as unknown as { __kjStart: (s: unknown) => void }).__kjStart(at),
      spot
    );

    const started = Date.now();
    await page.mouse.click(spot.x, spot.y);
    await reply.waitFor({ state: "visible" });
    const handle = await reply.elementHandle();
    if (handle === null) throw new Error("no handle");
    await page.evaluate(
      (element) => (window as unknown as { __kjWatch: (e: Element) => void }).__kjWatch(element),
      handle
    );
    let outcome = "free";
    let message = "";
    try {
      await page.waitForFunction(
        ({ control, spot: { x, y } }) =>
          control.getAttribute("aria-disabled") !== "true" &&
          control.contains(document.elementFromPoint(x, y)),
        { control: handle, spot },
        { polling: "raf", timeout: WAIT_MS }
      );
    } catch (error) {
      outcome = "timeout";
      message = String(error).split("\n")[0] ?? "";
    }
    const waited = Date.now() - started;
    const live = await page.evaluate(({ x, y }) => {
      const buttons = [
        ...(document.querySelector('[data-testid="inbox-pane"]')?.querySelectorAll("button") ?? []),
      ].filter((button) => (button.textContent ?? "").trim() === "Reply");
      return buttons.map((button) => ({
        dis: button.getAttribute("aria-disabled"),
        under: button.contains(document.elementFromPoint(x, y)),
        y: button.getBoundingClientRect().y,
      }));
    }, spot);
    const log = await page.evaluate(() =>
      (window as unknown as { __kjStop: () => unknown[] }).__kjStop()
    );
    const row = {
      answerBox,
      by,
      first: first.slice(0, 8),
      higher: higher === first ? "first" : "next",
      live,
      message,
      next: next.slice(0, 8),
      outcome,
      repeat: testInfo.repeatEachIndex,
      replyBox,
      spot,
      variant,
      waited,
    };
    console.log(`KJSP ${JSON.stringify(row)}`);
    for (const entry of log)
      console.log(`KJSL ${variant} ${testInfo.repeatEachIndex} ${JSON.stringify(entry)}`);
  });
}
