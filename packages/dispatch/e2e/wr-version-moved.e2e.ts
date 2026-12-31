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
/** "card": the Inbox card of #17046 draws the version and holds the buttons. "old-head": production's reading-pane head does, and Request changes opens a dialog. */
const PROFILE: "card" | "old-head" = "card";

interface Spot {
  readonly x: number;
  readonly y: number;
}

/** What the page keeps; every time in it is the page's own performance.now(). */
interface WrState {
  answered: number;
  readonly askId: string;
  readonly button: string;
  readonly buttonScope: string;
  readonly scope: string;
  readonly drawn: Record<"all" | "head" | "picker" | "question", Record<string, number>>;
  refusalAt?: number;
  readonly events: Record<string, unknown>[];
  oldSpot?: Spot;
}

declare global {
  interface Window {
    __wr?: WrState;
  }
}

interface Profile {
  readonly button: string;
  /** Where the version is drawn; the instrument reads the first visible match. */
  readonly scope: (askId: string) => string;
  /** Where the button stands. */
  readonly buttonScope: (askId: string) => string;
  /** Real clicks and typing up to the press; returns the button to press. */
  readonly prepare: (page: Page, scope: Locator) => Promise<Locator>;
}

const CARD = (askId: string) => `[data-ask-card="${askId}"]`;
const OLD_HEAD = () => 'header:has([aria-label="Documents of this request"])';

async function openOldHead(page: Page): Promise<void> {
  const more = page.locator("[data-inbox-reading-row]").getByRole("button", { exact: true, name: "More" });
  if ((await more.count()) > 0 && (await more.isVisible()) && (await more.getAttribute("aria-expanded")) !== "true") {
    await more.click();
  }
}

const PROFILES: Record<"card" | "old-head", Record<"approve" | "changes", Profile>> = {
  card: {
    approve: {
      button: "Approve",
      buttonScope: CARD,
      prepare: async (_page, card) => card.getByRole("button", { exact: true, name: "Approve" }),
      scope: CARD,
    },
    changes: {
      button: "Send request for changes",
      buttonScope: CARD,
      prepare: async (page, card) => {
        await card.getByRole("button", { exact: true, name: "Request changes" }).click();
        await card.getByRole("textbox", { name: "Reason (required)" }).click();
        await page.keyboard.type(WORDS);
        return card.getByRole("button", { exact: true, name: "Send request for changes" });
      },
      scope: CARD,
    },
  },
  "old-head": {
    approve: {
      button: "Approve",
      buttonScope: OLD_HEAD,
      prepare: async (page, head) => {
        await openOldHead(page);
        return head.getByRole("button", { exact: true, name: "Approve" });
      },
      scope: OLD_HEAD,
    },
    changes: {
      button: "Request changes",
      buttonScope: () => "[role=dialog]",
      prepare: async (page, head) => {
        await openOldHead(page);
        await head.getByRole("button", { exact: true, name: "Request changes" }).click();
        const dialog = page.getByRole("dialog", { name: "Request changes" });
        await dialog.getByLabel("Reason").click();
        await page.keyboard.type(WORDS);
        return dialog.getByRole("button", { exact: true, name: "Request changes" });
      },
      scope: OLD_HEAD,
    },
  },
};
const ACTIONS = PROFILES[PROFILE];
type Action = keyof typeof ACTIONS;

type Timing =
  | { readonly kind: "at-409"; readonly name: string; readonly repeats: number }
  | { readonly kind: "after-drawn"; readonly ms: number; readonly name: string; readonly repeats: number }
  | { readonly kind: "down-v4-up-v5"; readonly name: string; readonly repeats: number }
  /** One press only, 1.5 s after version 5 is drawn: the control, a meant press that must be stored for version 5. */
  | { readonly kind: "meant-only"; readonly name: string; readonly repeats: number }
  /** Pointer down (Enter key down) with head, question and picker on 4; up `ms` after version 5 is wholly drawn. */
  | { readonly kind: "hold"; readonly ms: number; readonly name: string; readonly repeats: number };

const TIMINGS: readonly Timing[] = [
  { kind: "at-409", name: "at-409", repeats: RAPID_REPEATS },
  ...[50, 150, 300, 600].map((ms) => ({ kind: "after-drawn" as const, ms, name: `v5+${ms}ms`, repeats: RAPID_REPEATS })),
  ...[1300, 3000].map((ms) => ({ kind: "after-drawn" as const, ms, name: `v5+${ms}ms`, repeats: SLOW_REPEATS })),
  { kind: "down-v4-up-v5", name: "down-v4-up-v5", repeats: RAPID_REPEATS },
  { kind: "meant-only", name: "meant-only", repeats: SLOW_REPEATS },
  ...[1300, 3000].map((ms) => ({ kind: "hold" as const, ms, name: `hold-up-v5all+${ms}ms`, repeats: RAPID_REPEATS })),
];
const INPUTS = ["old-place", "new-place", "enter", "space", "enter-repeat"] as const;
type Input = (typeof INPUTS)[number];
/** The key a keyboard input presses; null for a pointer input. */
const keyOf = (input: Input): "Enter" | "Space" | null =>
  input === "enter" || input === "enter-repeat" ? "Enter" : input === "space" ? "Space" : null;

/** Runs in the page before the app: capture listeners, a wrapped fetch and a frame loop, all on performance.now(). */
function instrument({
  artifact,
  askId,
  button,
  buttonScope,
  scope,
}: {
  artifact: string;
  askId: string;
  button: string;
  buttonScope: string;
  scope: string;
}): void {
  if (window.__wr !== undefined) return;
  const state: WrState = {
    answered: 0,
    askId,
    button,
    buttonScope,
    drawn: { all: {}, head: {}, picker: {}, question: {} },
    events: [],
    scope,
  };
  window.__wr = state;
  const now = () => Math.round(performance.now() * 10) / 10;
  const visible = (selector: string): HTMLElement | null => {
    for (const element of Array.from(document.querySelectorAll<HTMLElement>(selector))) {
      if (element.getClientRects().length > 0) return element;
    }
    return null;
  };
  /** The first visible match that draws a version; else the first visible match. */
  const visibleCard = (): HTMLElement | null => {
    const shown = Array.from(document.querySelectorAll<HTMLElement>(scope)).filter(
      (element) => element.getClientRects().length > 0
    );
    return shown.find((element) => /spec\.md\s+v\d/.test(element.innerText)) ?? shown[0] ?? null;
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
    const text = card.innerText.replace(/\s+/g, " ");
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
    const inCard = node.closest(scope) !== null ? " in scope" : node.closest(buttonScope) !== null ? " in button scope" : "";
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
  const note = (part: "head" | "picker" | "question", text: string, pattern: RegExp, t: number): string | undefined => {
    const found = pattern.exec(text);
    if (found !== null) state.drawn[part][found[1]] ??= t;
    return found?.[1];
  };
  for (const type of ["pointerdown", "pointerup", "pointercancel", "click", "submit", "keydown", "keyup", "contextmenu"]) {
    window.addEventListener(
      type,
      (event) => {
        const key = event instanceof KeyboardEvent ? event.key : "";
        if ((type === "keydown" || type === "keyup") && !["Enter", " ", "Tab", "Escape"].includes(key)) return;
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
  // The Inbox card answers the ask; production's head sends Request changes as a review of the document.
  const answerPath = new RegExp(`/api/v1/(asks/${askId}/answer|artifacts/${artifact}/reviews)$`);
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
    const head = note("head", drawn.head, /v(\d+)/, t);
    const picker = note("picker", drawn.picker, /Version\D*(\d+)/, t);
    const question = note("question", drawn.question, /version (\d+)/, t);
    // Wholly drawn: the head, the question and the picker (where the card has one) name the same version.
    const hasPicker = drawn.picker !== "-";
    if (head !== undefined && head === question && (!hasPicker || head === picker)) state.drawn.all[head] ??= t;
    if (drawn.refusal !== "") state.refusalAt ??= t;
    const atOld =
      state.oldSpot === undefined ? "" : describe(document.elementFromPoint(state.oldSpot.x, state.oldSpot.y));
    const buttonAt = buttonState(visible(buttonScope));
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

/** Waits until `ms` after head, question and picker first all showed version 5, by the page's clock. */
async function waitAllPlus(page: Page, ms: number, notes: string[]): Promise<void> {
  const left = await page.evaluate((after) => {
    const at = window.__wr?.drawn.all["5"];
    return at === undefined ? 0 : at + after - performance.now();
  }, ms);
  if (left > 40) await page.waitForTimeout(left - 30);
  await page
    .waitForFunction(
      (after) => {
        const at = window.__wr?.drawn.all["5"];
        return at === undefined || performance.now() >= at + after - 6;
      },
      ms,
      { polling: 2, timeout: 10_000 }
    )
    .catch(() => notes.push("the wait for the lift time ran out"));
}

/** Waits until `ms` after the head first drew version 5, by the page's clock. */
async function waitDrawnPlus(page: Page, ms: number, notes: string[]): Promise<void> {
  const left = await page.evaluate((after) => {
    const at = window.__wr?.drawn.head["5"];
    return at === undefined ? 0 : at + after - performance.now();
  }, ms);
  if (left > 40) await page.waitForTimeout(left - 30);
  await page
    .waitForFunction(
      (after) => {
        const at = window.__wr?.drawn.head["5"];
        return at === undefined || performance.now() >= at + after - 6;
      },
      ms,
      { polling: 2, timeout: 10_000 }
    )
    .catch(() => notes.push("the wait for the press time ran out"));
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

/** Waits in the page, checking each frame; a timeout or an error is written to notes with its first line. */
async function waitIn<T>(
  page: Page,
  check: (arg: T) => boolean,
  arg: T,
  timeout: number,
  notes: string[],
  what: string
): Promise<boolean> {
  try {
    await page.waitForFunction(check, arg, { polling: "raf", timeout });
    return true;
  } catch (error) {
    notes.push(`${what}: ${String(error).split("\n")[0]?.slice(0, 160)}`);
    return false;
  }
}

const drewHead = (version: string) => window.__wr?.drawn.head[version] !== undefined;
const drewAll = (version: string) => window.__wr?.drawn.all[version] !== undefined;
const refused = () => window.__wr?.refusalAt !== undefined;
const answeredAtLeast = (count: number) => (window.__wr?.answered ?? 0) >= count;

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
          // Space held and Enter held with auto-repeat are hold rows only.
          if ((input === "space" || input === "enter-repeat") && timing.kind !== "hold") continue;
          if (input === "new-place" && timing.kind === "meant-only") continue;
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
  const profile = ACTIONS[action];
  const name = profile.button;
  const writePaths = [`/api/v1/asks/${askId}/answer`, `/api/v1/artifacts/${artifact}/reviews`];
  let nodeAnswerPosts = 0;
  page.on("request", (request) => {
    if (request.method() === "POST" && writePaths.includes(new URL(request.url()).pathname)) nodeAnswerPosts += 1;
  });
  const key = keyOf(input);
  const cdp =
    (width === 390 && (timing.kind === "down-v4-up-v5" || timing.kind === "hold")) || input === "enter-repeat"
      ? await page.context().newCDPSession(page)
      : null;
  let keyRepeats = 0;
  let freshSpot: Spot | null = null;
  // For the hold case only: the ask and Inbox list reads wait from the first press until the pointer is down,
  // so the pointer goes down while head, question and picker still show version 4. Input is not changed.
  let readsHeld: Promise<void> | null = null;
  let releaseReads = () => undefined as void;
  if (timing.kind === "hold") {
    await page.route(new RegExp(`/api/(v1/inbox|v2/me/inbox|v1/asks/${askId})(\\?|$)`), async (route) => {
      if (route.request().method() === "GET" && readsHeld !== null) await readsHeld;
      await route.fallback().catch(() => undefined);
    });
  }
  await page.addInitScript(instrument, {
    artifact,
    askId,
    button: name,
    buttonScope: profile.buttonScope(askId),
    scope: profile.scope(askId),
  });
  await page.goto("/");
  await selectRow(page, askId);
  const card = page.locator(profile.scope(askId)).first();
  const button = await profile.prepare(page, card);
  await waitIn(page, drewHead, "4", 10_000, notes, "the head never drew v4");
  // The card holds its buttons until it has read the ask; a press before that is refused in the page.
  await expect(button).toBeVisible();
  await expect(button).not.toHaveAttribute("aria-disabled", "true");
  await expect(button).toBeEnabled();
  // A programmatic scroll so the button is on screen before the first press; no other input is programmatic.
  await button.scrollIntoViewIfNeeded();
  const firstSpot = await centreOf(button, 5_000);
  if (firstSpot === null) throw new Error(`no ${name} button before the first press`);
  await page.evaluate((spot) => {
    if (window.__wr !== undefined) window.__wr.oldSpot = spot;
  }, firstSpot);
  const tabs = key !== null ? await tabTo(page, name) : -1;
  if (key !== null && tabs < 0) throw new Error(`Tab never reached ${name}`);
  const stamp5 = await versionFive(artifact, askId);
  const drawnFive = (what: string) => waitIn(page, drewHead, "5", 10_000, notes, what);
  if (timing.kind === "meant-only") {
    await drawnFive("v5 not drawn in 10 s; the meant press was made anyway");
    await waitDrawnPlus(page, 1_500, notes);
  }
  // The meant press goes where the button stands once version 5 has been drawn for 1.5 s.
  const pressSpot =
    timing.kind === "meant-only" && key === null ? ((await centreOf(button, 1_000)) ?? firstSpot) : firstSpot;
  if (timing.kind === "hold") {
    readsHeld = new Promise<void>((resolve) => {
      releaseReads = () => resolve();
    });
  }
  await mark(page, "first press", { pressSpot, stamp5 });
  if (key !== null) await page.keyboard.press(key);
  else await pressAt(page, width, pressSpot);
  await waitIn(page, answeredAtLeast, 1, 10_000, notes, "the first press got no answer in 10 s");

  let secondSpot: Spot | null = null;
  const placeNow = async (): Promise<Spot | null> =>
    input === "old-place" ? firstSpot : await centreOf(button, 300);
  if (timing.kind === "after-drawn") {
    await drawnFive("v5 not drawn in 10 s; pressed anyway");
    await waitDrawnPlus(page, timing.ms, notes);
  }
  if (timing.kind === "meant-only") {
    // No second press.
  } else if (timing.kind === "hold") {
    await waitIn(page, refused, null, 5_000, notes, "no refusal drawn after the first press");
    secondSpot = key !== null ? null : await placeNow();
    let up: () => Promise<void>;
    const enterKey = (type: "keyDown" | "keyUp", autoRepeat: boolean) =>
      cdp?.send("Input.dispatchKeyEvent", {
        autoRepeat,
        code: "Enter",
        key: "Enter",
        nativeVirtualKeyCode: 13,
        type,
        windowsVirtualKeyCode: 13,
        ...(type === "keyDown" ? { text: "\r", unmodifiedText: "\r" } : {}),
      });
    if (input === "enter-repeat") {
      // A real keyboard: one keydown, then auto-repeat keydowns about every 30 ms after 500 ms, then keyup.
      await enterKey("keyDown", false);
      const keyDownAt = Date.now();
      up = async () => {
        const began = Date.now();
        // The first auto-repeat comes 500 ms after the keydown, as on a real keyboard.
        await page.waitForTimeout(Math.max(0, 500 - (Date.now() - keyDownAt)));
        for (;;) {
          const done = await page.evaluate((after) => {
            const at = window.__wr?.drawn.all["5"];
            return at !== undefined && performance.now() >= at + after;
          }, timing.ms);
          if (done || Date.now() - began > 15_000) break;
          await enterKey("keyDown", true);
          keyRepeats += 1;
          await page.waitForTimeout(30);
        }
        await enterKey("keyUp", false);
      };
    } else if (key !== null) {
      await page.keyboard.down(key);
      up = () => page.keyboard.up(key);
    } else if (secondSpot === null) {
      notes.push(`no ${name} button to press after the 409`);
      up = async () => undefined;
    } else {
      up = await pointerDown(page, width, cdp, secondSpot);
    }
    await mark(page, "held down");
    releaseReads();
    if (input === "enter-repeat") {
      await up();
    } else {
      await waitIn(page, drewAll, "5", 10_000, notes, "v5 not wholly drawn in 10 s; lifted anyway");
      await waitAllPlus(page, timing.ms, notes);
      await up();
    }
    // When the held press stored nothing: one fresh deliberate press, 1.5 s after the lift, where the button now is.
    await page.waitForTimeout(1_500);
    const heldStored = await page.evaluate(() => {
      const events = window.__wr?.events ?? [];
      const held = events.find((event) => event.k === "mark" && event.label === "held down")?.t ?? Infinity;
      const ids = new Set(events.filter((event) => event.k === "write" && event.answer === true && event.t >= held).map((event) => event.id));
      return events.some((event) => event.k === "answer" && ids.has(event.id) && event.status >= 200 && event.status < 300);
    });
    if (!heldStored) {
      freshSpot = key !== null ? null : await centreOf(button, 1_000);
      await mark(page, "fresh press", { freshSpot });
      if (key !== null) await page.keyboard.press(key);
      else if (freshSpot !== null) await pressAt(page, width, freshSpot);
      else notes.push(`no ${name} button for the fresh press`);
    }
  } else if (timing.kind === "down-v4-up-v5") {
    secondSpot = await placeNow();
    if (secondSpot === null) {
      notes.push(`no ${name} button to press after the 409`);
    } else {
      const up = await pointerDown(page, width, cdp, secondSpot);
      await drawnFive("v5 not drawn in 10 s; pointer lifted anyway");
      await up();
    }
  } else if (key !== null) {
    await page.keyboard.press(key);
  } else {
    secondSpot = await placeNow();
    if (secondSpot === null) notes.push(`no ${name} button where it then stands; no second press`);
    else await pressAt(page, width, secondSpot);
  }
  const posted = await page.evaluate(
    () => window.__wr?.events.filter((event) => event.k === "write" && event.answer === true).length ?? 0
  );
  if (posted >= 2) await waitIn(page, answeredAtLeast, posted, 10_000, notes, "a later write got no answer in 10 s");
  else await page.waitForTimeout(2_500);
  await page.waitForTimeout(1_200);
  const reviews = JSON.parse(
    (
      await sql(
        `select coalesce(json_agg(json_build_object('id', id, 'ask_id', ask_id, 'version', version, 'state', state, 'created_at', created_at) order by created_at)::text, '[]') from artifact_reviews where ask_id = '${askId}' or artifact_id = '${artifact}'`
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
      freshSpot,
      input,
      keyRepeats,
      nodeAnswerPosts,
      notes,
      probe: "version-moved",
      profile: PROFILE,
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
