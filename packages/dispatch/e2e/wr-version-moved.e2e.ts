/** @stack real version-moved probe: a send refused because the document moved from version 4 to 5, then a second press at set times; the page logs on one clock what the card drew at each press and write, and Dispatch's database says which version each stored review names */
import type { CDPSession, Locator, Page } from "@playwright/test";

import {
  createIssue,
  createProject,
  editArtifact,
  getAsk,
  latestVersion,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { selectRow } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { sql } from "./psql";
import { expect, test } from "./test";

const PROJECT = "WR";
const WORDS = "The clock section is wrong.";
const WIDTHS = [1440, 390] as const;
type Width = (typeof WIDTHS)[number];
const RAPID_REPEATS = 20;
const SLOW_REPEATS = 5;

interface Spot {
  readonly x: number;
  readonly y: number;
}

/** What the page keeps; every time in it is the page's own performance.now(). */
interface WrState {
  answered: number;
  readonly askId: string;
  readonly button: string;
  readonly drawn: Record<"head" | "picker" | "question", Record<string, number>>;
  readonly events: Record<string, unknown>[];
  oldSpot?: Spot;
}

declare global {
  interface Window {
    __wr?: WrState;
  }
}

const ACTIONS = {
  approve: {
    button: "Approve",
    prepare: async (_page: Page, _card: Locator): Promise<void> => undefined,
  },
  changes: {
    button: "Send request for changes",
    prepare: async (page: Page, card: Locator): Promise<void> => {
      await card.getByRole("button", { exact: true, name: "Request changes" }).click();
      await card.getByRole("textbox", { name: "Reason (required)" }).click();
      await page.keyboard.type(WORDS);
    },
  },
} as const;
type Action = keyof typeof ACTIONS;

type Timing =
  | { readonly kind: "at-409"; readonly name: string; readonly repeats: number }
  | { readonly kind: "after-drawn"; readonly ms: number; readonly name: string; readonly repeats: number }
  | { readonly kind: "down-v4-up-v5"; readonly name: string; readonly repeats: number };

const TIMINGS: readonly Timing[] = [
  { kind: "at-409", name: "at-409", repeats: RAPID_REPEATS },
  ...[50, 150, 300, 600].map((ms) => ({ kind: "after-drawn" as const, ms, name: `v5+${ms}ms`, repeats: RAPID_REPEATS })),
  ...[1300, 3000].map((ms) => ({ kind: "after-drawn" as const, ms, name: `v5+${ms}ms`, repeats: SLOW_REPEATS })),
  { kind: "down-v4-up-v5", name: "down-v4-up-v5", repeats: RAPID_REPEATS },
];
const INPUTS = ["old-place", "new-place", "enter"] as const;
type Input = (typeof INPUTS)[number];

/** Runs in the page before the app: capture listeners, a wrapped fetch and a frame loop, all on performance.now(). */
function instrument({ askId, button }: { askId: string; button: string }): void {
  if (window.__wr !== undefined) return;
  const state: WrState = {
    answered: 0,
    askId,
    button,
    drawn: { head: {}, picker: {}, question: {} },
    events: [],
  };
  window.__wr = state;
  const now = () => Math.round(performance.now() * 10) / 10;
  const visibleCard = (): HTMLElement | null => {
    for (const element of Array.from(document.querySelectorAll<HTMLElement>(`[data-ask-card="${askId}"]`))) {
      if (element.getClientRects().length > 0) return element;
    }
    return null;
  };
  const pickerOf = (card: HTMLElement): string => {
    for (const element of Array.from(card.querySelectorAll<HTMLElement>("[role=combobox], select"))) {
      const label = element.getAttribute("aria-label") ?? "";
      const text =
        element instanceof HTMLSelectElement ? (element.selectedOptions[0]?.text ?? "") : element.innerText;
      const both = `${label} ${text}`.replace(/\s+/g, " ").trim();
      if (/Version/.test(both)) return both.slice(0, 60);
    }
    return "-";
  };
  const read = () => {
    const card = visibleCard();
    if (card === null) return { head: "-", picker: "-", question: "-", refusal: "" };
    const text = card.innerText;
    return {
      head: /spec\.md v\d+/.exec(text)?.[0] ?? "-",
      picker: pickerOf(card),
      question: /\(version \d+\)/.exec(text)?.[0] ?? "-",
      refusal:
        /(This question changed|Your answer was not saved|Nothing was approved|was not approved|not sent)[^.\n]*\.?/.exec(
          text
        )?.[0] ?? "",
    };
  };
  const describe = (node: EventTarget | null): string => {
    if (node === null) return "null";
    if (!(node instanceof Element)) return node === window ? "window" : node === document ? "document" : "other";
    const control =
      node.closest(
        "button, a, input, textarea, select, [role=button], [role=radio], [role=combobox], [role=menuitem], [role=tab]"
      ) ?? node;
    const name = (control.getAttribute("aria-label") ?? control.textContent ?? "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 40);
    const off =
      control.getAttribute("aria-disabled") === "true" || (control instanceof HTMLButtonElement && control.disabled)
        ? " off"
        : "";
    const inCard = node.closest(`[data-ask-card="${askId}"]`) !== null ? " in card" : "";
    return `${control.tagName.toLowerCase()} "${name}"${off}${inCard}`;
  };
  const buttonState = (card: HTMLElement | null): string => {
    if (card === null) return "-";
    const found = Array.from(card.querySelectorAll<HTMLElement>("button, [role=button]")).find(
      (element) => (element.getAttribute("aria-label") ?? element.textContent ?? "").trim() === button
    );
    if (found === undefined) return "-";
    const box = found.getBoundingClientRect();
    const off =
      found.getAttribute("aria-disabled") === "true" || (found instanceof HTMLButtonElement && found.disabled);
    return `${Math.round(box.x + box.width / 2)},${Math.round(box.y + box.height / 2)}${off ? " off" : ""}`;
  };
  const note = (part: "head" | "picker" | "question", text: string, pattern: RegExp, t: number) => {
    const found = pattern.exec(text);
    if (found !== null) state.drawn[part][found[1]] ??= t;
  };
  for (const type of ["pointerdown", "pointerup", "pointercancel", "click", "submit", "keydown", "contextmenu"]) {
    window.addEventListener(
      type,
      (event) => {
        const key = event instanceof KeyboardEvent ? event.key : "";
        if (type === "keydown" && !["Enter", " ", "Tab", "Escape"].includes(key)) return;
        state.events.push({
          focus: describe(document.activeElement),
          k: type,
          t: now(),
          target: describe(event.target),
          ts: Math.round(event.timeStamp * 10) / 10,
          ...(event instanceof MouseEvent ? { x: Math.round(event.clientX), y: Math.round(event.clientY) } : {}),
          ...(event instanceof PointerEvent ? { pt: event.pointerType } : {}),
          ...(event instanceof KeyboardEvent ? { key, repeat: event.repeat } : {}),
          ...(event instanceof SubmitEvent ? { submitter: describe(event.submitter) } : {}),
          ...read(),
        });
      },
      true
    );
  }
  const answerPath = new RegExp(`/api/v1/asks/${askId}/answer$`);
  const original = window.fetch.bind(window);
  let sequence = 0;
  window.fetch = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.href : input.url, location.href);
    const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
    const answer = method === "POST" && answerPath.test(url.pathname);
    const listRead =
      method === "GET" &&
      (/\/api\/(v1\/inbox|v2\/me\/inbox)$/.test(url.pathname) || url.pathname.includes(askId));
    if (!url.pathname.startsWith("/api/") || (method === "GET" && !listRead)) return original(input, init);
    sequence += 1;
    const id = sequence;
    state.events.push({
      answer,
      body: typeof init?.body === "string" ? init.body.slice(0, 600) : init?.body === undefined ? "" : "(not text)",
      id,
      k: method === "GET" ? "read" : "write",
      method,
      path: `${url.pathname}${url.search}`.slice(0, 120),
      t: now(),
      ...read(),
    });
    const sent = original(input, init);
    sent.then(
      (response) => {
        if (answer) state.answered += 1;
        state.events.push({ id, k: "answer", status: response.status, t: now(), ...read() });
        if (method !== "GET") {
          response
            .clone()
            .text()
            .then(
              (text) => state.events.push({ body: text.slice(0, 1500), id, k: "answer-body", t: now() }),
              () => undefined
            );
        }
      },
      (error: unknown) => {
        if (answer) state.answered += 1;
        state.events.push({ error: String(error).slice(0, 200), id, k: "fetch-error", t: now() });
      }
    );
    return sent;
  };
  let last = "";
  const frame = () => {
    const t = now();
    const drawn = read();
    note("head", drawn.head, /v(\d+)/, t);
    note("picker", drawn.picker, /Version\D*(\d+)/, t);
    note("question", drawn.question, /version (\d+)/, t);
    const atOld =
      state.oldSpot === undefined ? "" : describe(document.elementFromPoint(state.oldSpot.x, state.oldSpot.y));
    const buttonAt = buttonState(visibleCard());
    const key = JSON.stringify([drawn, buttonAt, atOld]);
    if (key !== last) {
      last = key;
      state.events.push({ atOld, button: buttonAt, k: "draw", t, ...drawn });
    }
    requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);
}

async function versionFour(): Promise<{ artifact: string; askId: string; startVersion: number }> {
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Writes" });
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "The plan.\n",
    title: "Versions",
  });
  const artifact = issue.primary_artifact_id;
  for (const n of [2, 3, 4]) {
    await editArtifact(artifact, { ops: [{ find: "plan", op: "replace", with: `plan ${n}` }] });
  }
  const startVersion = await latestVersion(artifact);
  const opened = withOpenedAsk(await requestApproval(artifact, {}, asSession()));
  return { artifact, askId: opened.ask.id, startVersion };
}

async function versionFive(artifact: string, askId: string): Promise<string | null> {
  await editArtifact(artifact, { ops: [{ find: "plan", op: "replace", with: "plan 5" }] }, asSession());
  await expect
    .poll(async () => (await getAsk(askId)).ask.approval?.documents?.map(({ version }) => version))
    .toEqual([5]);
  return (await getAsk(askId)).ask.edited_at ?? null;
}

async function centreOf(control: Locator, timeout: number): Promise<Spot | null> {
  const box = await control.boundingBox({ timeout }).catch(() => null);
  return box === null ? null : { x: box.x + box.width / 2, y: box.y + box.height / 2 };
}

async function tabTo(page: Page, name: string): Promise<number> {
  for (let step = 0; step < 40; step += 1) {
    const now = await page.evaluate(() => {
      const active = document.activeElement;
      return (active?.getAttribute("aria-label") ?? active?.textContent ?? "").trim();
    });
    if (now === name) return step;
    await page.keyboard.press("Tab");
  }
  return -1;
}

async function pressAt(page: Page, width: Width, spot: Spot): Promise<void> {
  if (width === 390) await page.touchscreen.tap(spot.x, spot.y);
  else await page.mouse.click(spot.x, spot.y);
}

/** The pointer goes down now; `up` lifts it. At 390 px this is a CDP Input.dispatchTouchEvent touchStart and touchEnd, the calls page.touchscreen.tap makes, split in two. */
async function pointerDown(page: Page, width: Width, cdp: CDPSession | null, spot: Spot): Promise<() => Promise<void>> {
  if (width === 390 && cdp !== null) {
    await cdp.send("Input.dispatchTouchEvent", { touchPoints: [{ x: spot.x, y: spot.y }], type: "touchStart" });
    return async () => {
      await cdp.send("Input.dispatchTouchEvent", { touchPoints: [], type: "touchEnd" });
    };
  }
  await page.mouse.move(spot.x, spot.y);
  await page.mouse.down();
  return () => page.mouse.up();
}

async function mark(page: Page, label: string, extra: Record<string, unknown> = {}): Promise<void> {
  await page.evaluate(
    ({ label, extra }) => {
      window.__wr?.events.push({ k: "mark", label, t: performance.now(), ...extra });
    },
    { extra, label }
  );
}

function waitIn(page: Page, check: string, timeout: number): Promise<boolean> {
  return page
    .waitForFunction(check, null, { polling: "raf", timeout })
    .then(() => true)
    .catch(() => false);
}

for (const width of WIDTHS) {
  // SLOW(>=2s): each case makes its requests, presses real controls at set times after version 5 is drawn and reads the database back.
  test.describe(`at ${width} px`, () => {
    test.use(
      width === 390
        ? { hasTouch: true, isMobile: true, viewport: { height: 664, width: 390 } }
        : { hasTouch: true, viewport: { height: 900, width: 1440 } }
    );

    for (const action of Object.keys(ACTIONS) as Action[]) {
      for (const input of INPUTS) {
        for (const timing of TIMINGS) {
          if (input === "enter" && timing.kind === "down-v4-up-v5") continue;
          for (let rep = 1; rep <= timing.repeats; rep += 1) {
            const nn = String(rep).padStart(2, "0");
            test(`vm w${width} ${action} ${input} ${timing.name} #${nn}`, async ({ page }) => {
              test.setTimeout(90_000);
              await run(page, width, action, input, timing, rep);
            });
          }
        }
      }
    }
  });
}

async function run(page: Page, width: Width, action: Action, input: Input, timing: Timing, rep: number): Promise<void> {
  const notes: string[] = [];
  const { artifact, askId, startVersion } = await versionFour();
  const name = ACTIONS[action].button;
  const answerPath = `/api/v1/asks/${askId}/answer`;
  let nodeAnswerPosts = 0;
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === answerPath) nodeAnswerPosts += 1;
  });
  const cdp = width === 390 && timing.kind === "down-v4-up-v5" ? await page.context().newCDPSession(page) : null;
  await page.addInitScript(instrument, { askId, button: name });
  await page.goto("/");
  await selectRow(page, askId);
  const card = page.locator(`[data-ask-card="${askId}"]`).first();
  if (!(await waitIn(page, "window.__wr?.drawn.head['4'] !== undefined", 10_000))) notes.push("the head never drew v4");
  await ACTIONS[action].prepare(page, card);
  const button = card.getByRole("button", { exact: true, name });
  // A programmatic scroll so the button is on screen before the first press; no other input is programmatic.
  await button.scrollIntoViewIfNeeded();
  const firstSpot = await centreOf(button, 5_000);
  if (firstSpot === null) throw new Error(`no ${name} button before the first press`);
  await page.evaluate((spot) => {
    if (window.__wr !== undefined) window.__wr.oldSpot = spot;
  }, firstSpot);
  const tabs = input === "enter" ? await tabTo(page, name) : -1;
  if (input === "enter" && tabs < 0) throw new Error(`Tab never reached ${name}`);
  const stamp5 = await versionFive(artifact, askId);
  await mark(page, "first press", { stamp5 });
  if (input === "enter") await page.keyboard.press("Enter");
  else await pressAt(page, width, firstSpot);
  if (!(await waitIn(page, "(window.__wr?.answered ?? 0) >= 1", 10_000))) notes.push("the first press got no answer in 10 s");

  const drawnFive = () => waitIn(page, "window.__wr?.drawn.head['5'] !== undefined", 10_000);
  let secondSpot: Spot | null = null;
  const placeNow = async (): Promise<Spot | null> =>
    input === "old-place" ? firstSpot : await centreOf(button, 300);
  if (timing.kind === "after-drawn") {
    if (!(await drawnFive())) notes.push("v5 not drawn in 10 s; pressed anyway");
    const left = await page.evaluate(
      (ms) => {
        const at = window.__wr?.drawn.head["5"];
        return at === undefined ? 0 : at + ms - performance.now();
      },
      timing.ms
    );
    if (left > 40) await page.waitForTimeout(left - 30);
    await page
      .waitForFunction(
        (ms) => {
          const at = window.__wr?.drawn.head["5"];
          return at === undefined || performance.now() >= at + ms - 6;
        },
        timing.ms,
        { polling: 2, timeout: 10_000 }
      )
      .catch(() => notes.push("the wait for the press time ran out"));
  }
  if (timing.kind === "down-v4-up-v5") {
    secondSpot = await placeNow();
    if (secondSpot === null) {
      notes.push(`no ${name} button to press after the 409`);
    } else {
      const up = await pointerDown(page, width, cdp, secondSpot);
      if (!(await drawnFive())) notes.push("v5 not drawn in 10 s; pointer lifted anyway");
      await up();
    }
  } else if (input === "enter") {
    await page.keyboard.press("Enter");
  } else {
    secondSpot = await placeNow();
    if (secondSpot === null) notes.push(`no ${name} button where it then stands; no second press`);
    else await pressAt(page, width, secondSpot);
  }
  const posted = await page.evaluate(
    () => window.__wr?.events.filter((event) => event.k === "write" && event.answer === true).length ?? 0
  );
  if (posted >= 2) await waitIn(page, "(window.__wr?.answered ?? 0) >= 2", 10_000);
  else await page.waitForTimeout(2_500);
  await page.waitForTimeout(1_200);
  const reviews = JSON.parse(
    (
      await sql(
        `select coalesce(json_agg(json_build_object('id', id, 'version', version, 'state', state, 'created_at', created_at) order by created_at)::text, '[]') from artifact_reviews where ask_id = '${askId}'`
      )
    ).trim()
  ) as unknown[];
  const answeredEvents = Number(
    (
      await sql(`select count(*) from events where type = 'ask.answered' and payload::text like '%${askId}%'`)
    ).trim()
  );
  const ask = (await getAsk(askId)).ask;
  const wr = await page.evaluate(() => ({
    drawn: window.__wr?.drawn ?? null,
    end: performance.now(),
    events: window.__wr?.events ?? [],
  }));
  console.log(
    `WR66 ${JSON.stringify({
      action,
      askEditedAt: ask.edited_at ?? null,
      askId,
      askState: ask.state,
      answeredEvents,
      artifact,
      drawn: wr.drawn,
      end: wr.end,
      events: wr.events,
      firstSpot,
      input,
      nodeAnswerPosts,
      notes,
      probe: "version-moved",
      rep,
      reviews,
      secondSpot,
      stamp5,
      startVersion,
      tabs,
      timing: timing.name,
      timingMs: timing.kind === "after-drawn" ? timing.ms : null,
      width,
    })}`
  );
}
