/** @stack real the person's acts in the Conversation outline keep their place: after Answer the
 *  focus stays on the answer while a session's proposals arrive under it, keys alone choose an
 *  option and send it, Ctrl+Z takes back the person's own post, Delete and Ctrl+Z open the
 *  person's own question and post again as they stood, no state word is cut seven levels down at
 *  800 and 390 px, a session's own title names its rows, the tree mode's views carry no margin,
 *  and a row's open menu is drawn whole and takes a real pointer */

import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  requestApproval,
  userHeaders,
} from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "ACTS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const PERSON = "a-person-with-a-long-login-name";

const OPTIONS = ["The first way", "The second way", "The third way"] as const;

interface Written {
  readonly address: string;
  readonly revision: string;
}

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly author?: readonly {
    readonly kind: string;
    readonly id: string;
    readonly origin?: { readonly session_title?: string };
  }[];
  readonly answer?: { readonly selected?: readonly string[]; readonly text?: string } | null;
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function ensureMadeProject(): Promise<void> {
  if (!made) {
    await createProject({ key: PROJECT, name: "Acts that keep their place" });
    made = true;
  }
}

async function newIssue(title: string): Promise<string> {
  await ensureMadeProject();
  return (await createIssue({ project: PROJECT, title })).key;
}

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as = "alice"): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(
  key: string,
  under: string,
  question: string,
  options: readonly string[]
): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: options.map((label) => ({ label })), question, under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

async function operate(key: string, op: object, as: "session" | string): Promise<Written> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, as);
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written;
}

function propose(key: string, under: string, text: string): Promise<Written> {
  return operate(key, { kind: "requirement", op: "create", text, under }, "session");
}

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly nodes: readonly ReadNode[] }).nodes;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function nodeRow(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

async function topOf(row: Locator): Promise<number> {
  return row.evaluate((element) => element.getBoundingClientRect().top);
}

async function cutWords(row: Locator): Promise<readonly string[]> {
  return row.evaluate((element) => {
    const fields = element.querySelector("[data-tree-fields]");
    if (fields === null) return ["the row draws no fields"];
    const right = Math.min(
      fields.getBoundingClientRect().right,
      element.getBoundingClientRect().right,
      document.documentElement.clientWidth
    );
    const unseen = (from: Element | null): boolean => {
      for (let each = from; each !== null && each !== element; each = each.parentElement) {
        const style = getComputedStyle(each);
        if (style.display === "none" || style.visibility === "hidden") return true;
        if (style.textOverflow === "ellipsis") return true;
        const tiny = Number.parseFloat(style.width) <= 1 && style.overflow === "hidden";
        if (style.position === "absolute" && tiny) return true;
      }
      return false;
    };
    const cut: string[] = [];
    const walker = document.createTreeWalker(fields, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const words = node.textContent?.trim() ?? "";
      if (words === "" || unseen(node.parentElement)) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      if ([...range.getClientRects()].some((box) => box.width > 0 && box.right > right + 0.5)) {
        cut.push(words);
      }
    }
    return cut;
  });
}

// SLOW(>=2s): one page load; a person answers by mouse while a session writes two proposals.
test("tree-answer-focus: after Answer the focus stays on the answer row, and the session's proposals arriving under it move nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Answer and keep the place");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const id = await ask(key, `dispatch://${key}/comment/${post}`, "Which way first?", OPTIONS);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await question.locator("label:has(> [data-ask-option])").filter({ hasText: OPTIONS[0] }).click();
  await expect(question.getByRole("radio", { name: OPTIONS[0] })).toBeChecked();
  const field = question.locator("[data-ask-answer]");
  await field.fill("The first, for now.");
  await question.locator("[data-ask-action]").click();
  const answer = rowOf(page, `ask/${id}/answer`);
  await expect(answer).toBeVisible();
  await expect(answer, "the answer row has the focus after Answer").toBeFocused();
  await expect(answer).toHaveAttribute("aria-selected", "true");
  const before = await topOf(answer);
  const under = `dispatch://${key}/ask/${id}`;
  const first = await propose(key, under, "Readers agree on the first way.");
  const second = await propose(key, under, "A reader that lags says so.");
  await expect(rowOf(page, nodeRow(first.address))).toBeVisible();
  await expect(rowOf(page, nodeRow(second.address))).toBeVisible();
  await page.waitForTimeout(300);
  expect(Math.abs((await topOf(answer)) - before), "the answer row did not move").toBeLessThan(1);
  await expect(answer, "the focus stays on the answer row").toBeFocused();
  const proposal = rowOf(page, nodeRow(first.address));
  await proposal.getByRole("button", { exact: true, name: "Accept" }).click();
  await expect(proposal).toHaveAttribute("data-tree-state", "settled");
  await expect(proposal, "Accept by mouse leaves the focus on its row").toBeFocused();
});

const DESCRIBED = [
  { description: "09:00 in my time zone, before the first build of the day", label: "Morning" },
  { description: "17:00 in my time zone, after the last build of the day", label: "Evening" },
] as const;

const SHAPES = [
  { option: DESCRIBED[1].label, shape: "an option only", words: "" },
  { option: undefined, shape: "words only", words: "Neither; at noon." },
  { option: DESCRIBED[0].label, shape: "an option and words", words: "The first, for now." },
] as const;

// SLOW(>=2s): one page load; three answers sent, one of each shape, while every frame is measured.
for (const copy of [1, 2, 3, 4, 5, 6]) test(`tree-answer-still #${copy}: an open question draws its answer field at load, so pressing an option moves nothing, and its answer row takes the field's place at the same height, for an option only, words only, and both`, async ({
  page,
}) => {
  await page.addInitScript(() => {
    const log: string[] = [];
    const w = window as unknown as Record<string, unknown>;
    w.timeline = log;
    const now = () => Math.round(performance.now());
    const plain = (url: string) => url.replace(location.origin, "").slice(0, 90);
    const fetched = window.fetch.bind(window);
    window.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = plain(input instanceof Request ? input.url : String(input));
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      log.push(`${now()} FETCH> ${method} ${url}`);
      try {
        const response = await fetched(input, init);
        log.push(`${now()} FETCH< ${response.status} ${method} ${url}`);
        return response;
      } catch (error) {
        log.push(`${now()} FETCH! ${method} ${url} ${String(error).slice(0, 60)}`);
        throw error;
      }
    };
    const Socket = window.WebSocket;
    window.WebSocket = class extends Socket {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        this.addEventListener("message", (event) => {
          let kind = "";
          try {
            const data = JSON.parse(String(event.data));
            const one = (item: Record<string, unknown>) => String(item.type ?? item.kind ?? Object.keys(item).join(","));
            kind = Array.isArray(data) ? data.map(one).join("|") : one(data);
            if (data?.payload?.id) kind += ` id=${String(data.payload.id).slice(0, 8)}`;
          } catch {
            kind = String(event.data).slice(0, 80);
          }
          log.push(`${now()} WS ${kind.slice(0, 160)}`);
        });
      }
    } as typeof WebSocket;
    addEventListener("scroll", () => log.push(`${now()} SCROLL sy=${scrollY} sh=${document.documentElement.scrollHeight}`), true);
    const named = (element: EventTarget | null) => element instanceof Element ? `${element.tagName}[${element.getAttribute("data-tree-row") ?? element.getAttribute("aria-label") ?? element.getAttribute("data-ask-action") ?? ""}]` : String(element);
    addEventListener("focusin", (event) => log.push(`${now()} FOCUSIN ${named(event.target)}`), true);
    addEventListener("focusout", (event) => log.push(`${now()} FOCUSOUT ${named(event.target)} -> ${named((event as FocusEvent).relatedTarget)}`), true);
    const heights = () => {
      const map = new Map<Element, string>();
      for (const element of document.body.querySelectorAll("*")) {
        const box = element.getBoundingClientRect();
        map.set(element, `${Math.round(box.height)}@${Math.round(box.top + scrollY)}`);
      }
      return map;
    };
    const describe = (element: Element) => `${element.tagName.toLowerCase()}${element.id ? "#" + element.id : ""}[${[...element.attributes].filter((a) => a.name.startsWith("data-") || a.name === "role" || a.name === "aria-live").map((a) => a.name + (a.value ? "=" + a.value.slice(0, 30) : "")).join(" ")}] cls=${(element.getAttribute("class") ?? "").slice(0, 70)} txt=${(element.textContent ?? "").trim().slice(0, 50)}`;
    addEventListener("keydown", (event) => {
      log.push(`${now()} KEYDOWN ${event.key} ctrl=${event.ctrlKey} on ${named(event.target)}`);
      if (event.key !== "Enter" || !event.ctrlKey) return;
      const was = heights();
      const compare = (label: string) => {
        const is = heights();
        let shown = 0;
        for (const [element, value] of is) {
          const old = was.get(element);
          if (old === value) continue;
          if (shown++ > 14) break;
          log.push(`${now()} ${label} ${old ?? "NEW"} -> ${value} ${describe(element)}`);
        }
        for (const [element, value] of was) if (!is.has(element) && element.isConnected === false && shown++ <= 20) log.push(`${now()} ${label} GONE ${value} ${describe(element)}`);
      };
      requestAnimationFrame(() => setTimeout(() => compare("DIFF1"), 0));
      requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(() => compare("DIFF2"), 0)));
    }, true);
    const caller = () => (new Error().stack ?? "").split(String.fromCharCode(10)).slice(2, 6).map((line) => line.trim().replace(/https?:[^ )]*\/assets\//, "")).join(" < ");
    const topSetter = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
    Object.defineProperty(Element.prototype, "scrollTop", {
      configurable: true,
      get() { return topSetter?.get?.call(this); },
      set(value: number) {
        log.push(`${now()} SET scrollTop ${(this as Element).tagName} ${topSetter?.get?.call(this)} -> ${value} @ ${caller()}`);
        topSetter?.set?.call(this, value);
      },
    });
    const into = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function (this: Element, arg?: boolean | ScrollIntoViewOptions) {
      const before = scrollY;
      into.call(this, arg);
      log.push(`${now()} INTO ${this.tagName}[${this.getAttribute("data-tree-row") ?? this.getAttribute("data-ask-answer") ?? ""}] ${JSON.stringify(arg)} sy ${before}->${scrollY} @ ${caller()}`);
    };
    const focus = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
      const before = scrollY;
      focus.call(this, options);
      log.push(`${now()} FOCUS ${this.tagName}[${this.getAttribute("data-tree-row") ?? this.getAttribute("aria-label") ?? ""}] ${JSON.stringify(options ?? null)} sy ${before}->${scrollY} @ ${caller()}`);
    };
    for (const name of ["scrollTo", "scrollBy", "scroll"] as const) {
      const original = window[name].bind(window) as (...args: unknown[]) => void;
      (window as unknown as Record<string, unknown>)[name] = (...args: unknown[]) => {
        log.push(`${now()} WIN ${name} ${JSON.stringify(args)} @ ${caller()}`);
        original(...args);
      };
    }
    const docTop = (selector: string) => {
      const element = document.querySelector(selector);
      return element === null ? "-" : Math.round(element.getBoundingClientRect().top + scrollY);
    };
    let last = "";
    const frame = () => {
      const qs = w.watchSel as string | undefined;
      const q = qs === undefined ? null : document.querySelector(qs);
      const answer = qs === undefined ? null : document.querySelector(qs.replace('"]', '/answer"]'));
      const held = q?.querySelector("div[aria-hidden].flow-root");
      const below = w.belowSel === undefined ? null : document.querySelector(w.belowSel as string);
      const line = `top=${below === null ? "-" : Math.round(below.getBoundingClientRect().top)} sy=${scrollY} sh=${document.documentElement.scrollHeight} tabs=${docTop('[role="tablist"]')} tree=${docTop('[role="tree"]')} form=${q?.querySelector("[data-ask-answer]") != null} held=${held ? Math.round(held.getBoundingClientRect().height) : "-"} qh=${q === null ? "-" : Math.round(q.getBoundingClientRect().height)} ans=${answer === null ? "-" : Math.round(answer.getBoundingClientRect().height)}`;
      const boxes = q === null ? "" : [...q.querySelectorAll("[data-ask-answer], [data-ask-action], [data-control=split-button], form")].map((element) => `${element.tagName.toLowerCase()}:${Math.round(element.getBoundingClientRect().height)}`).join(",");
      const full = `${line} boxes=${boxes}`;
      if (full !== last) log.push(`${now()} FRAME ${full}`);
      last = `${line} boxes=${q === null ? "" : [...q.querySelectorAll("[data-ask-answer], [data-ask-action], [data-control=split-button], form")].map((element) => `${element.tagName.toLowerCase()}:${Math.round(element.getBoundingClientRect().height)}`).join(",")}`;
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  });
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("An answer that keeps its place");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const ids: string[] = [];
  for (const { shape } of SHAPES) {
    const response = await send(
      `/api/v2/issues/${key}/asks`,
      {
        options: DESCRIBED,
        question: `When do we meet, for ${shape}?`,
        under: `dispatch://${key}/comment/${post}`,
      },
      "session"
    );
    expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
    ids.push(((await response.json()) as { readonly id: string }).id);
  }
  const after = await comment(key, `dispatch://${key}`, "A post after the questions.");
  let landed = false;
  let stale: { body: Buffer; headers: Record<string, string>; status: number } | undefined;
  if (process.env.HOLD === "stale") {
    await page.route("**/api/**", async (route) => {
      const request = route.request();
      const url = request.url();
      if (request.method() === "POST" && url.includes("/answer")) {
        const response = await route.fetch();
        await route.fulfill({ response });
        landed = true;
        return;
      }
      if (request.method() === "GET" && url.includes("/tree?view=conversation")) {
        if (landed && stale !== undefined) {
          landed = false;
          console.log("PROBE served a stale tree read");
          await route.fulfill(stale);
          return;
        }
        const response = await route.fetch();
        const body = await response.body();
        if (!landed) stale = { body, headers: response.headers(), status: response.status() };
        await route.fulfill({ body, headers: response.headers(), status: response.status() });
        return;
      }
      await route.continue();
    });
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const below = rowOf(page, `comment/${after}`);
  await expect(below).toBeVisible();
  if (process.env.PROBE_NOANCHOR) await page.addStyleTag({ content: "html { overflow-anchor: none; }" });
  await page.evaluate((selector) => Object.assign(window, { belowSel: selector }), `[data-tree-row="comment/${after}"]`);
  for (const id of ids) {
    const field = rowOf(page, `ask/${id}`).locator("[data-ask-answer]");
    await expect(field, "the field is drawn before any press").toBeVisible();
    await expect(field, "the field takes no focus at load").not.toBeFocused();
  }
  await page.evaluate((selector) => {
    const row = document.querySelector(selector);
    const tops: number[] = [];
    const read = () => {
      if (row !== null) tops.push(row.getBoundingClientRect().top);
      requestAnimationFrame(() => setTimeout(read, 0));
    };
    read();
    Object.assign(window, { belowTops: tops });
  }, `[data-tree-row="comment/${after}"]`);
  for (const [index, { option, shape, words }] of SHAPES.entries()) {
    const id = ids[index] ?? "";
    const question = rowOf(page, `ask/${id}`);
    const field = question.locator("[data-ask-answer]");
    await question.evaluate((element) => element.scrollIntoView({ block: "nearest" }));
    await page.waitForTimeout(100);
    const before = await topOf(below);
    await page.evaluate(() => {
      const seen = (window as unknown as { belowTops: number[] }).belowTops;
      seen.splice(0, seen.length);
    });
    if (option !== undefined) {
      const line = question.locator("label:has(> [data-ask-option])").filter({ hasText: option });
      await expect(line, "the option's description stands on its line").toContainText(
        DESCRIBED.find((each) => each.label === option)?.description ?? ""
      );
      const label = line.locator("[data-ask-option-label]");
      const width = await label.evaluate((element) => element.getBoundingClientRect().width);
      await line.click();
      await expect(question.getByRole("radio", { name: option })).toBeChecked();
      expect(
        await label.evaluate((element) => element.getBoundingClientRect().width),
        `the chosen label keeps its width (${shape})`
      ).toBe(width);
      await page.keyboard.press("Enter");
    } else {
      await question.getByRole("radio", { name: "Other" }).click();
    }
    await expect(field).toBeFocused();
    await page.waitForTimeout(200);
    expect(
      Math.abs((await topOf(below)) - before),
      `starting the answer moved nothing (${shape})`
    ).toBeLessThan(1);
    await page.evaluate((selector) => Object.assign(window, { watchSel: selector }), `[data-tree-row="ask/${id}"]`);
    const from = await page.evaluate(() => performance.now() - 400);
    if (words !== "") await field.fill(words);
    await field.press("Control+Enter");
    const answer = rowOf(page, `ask/${id}/answer`);
    await expect(answer).toBeVisible();
    const answerLine = answer.locator("[data-tree-answer-line]");
    for (const part of [option ?? "", words]) {
      if (part !== "") await expect(answerLine).toContainText(part);
    }
    await expect(field).toHaveCount(0);
    await page.waitForTimeout(300);
    const tops = await page.evaluate(() => {
      const seen = (window as unknown as { belowTops: number[] }).belowTops;
      return seen.splice(0, seen.length);
    });
    const moved = tops.filter((top) => Math.abs(top - before) >= 1).map((top) => top - before);
    if (process.env.PROBE_SHOT) await page.screenshot({ path: `${process.env.PROBE_SHOT}/${copy}-${index}.png` });
    console.log(`PROBE TABS #${copy} ${shape}: ${await page.evaluate(() => {
      const bar = document.querySelector('[data-testid="issue-tabs"] [role="tablist"]') ?? document.querySelector('[data-testid="issue-tabs"]');
      if (bar === null) return "no bar";
      const box = bar.getBoundingClientRect();
      const tabs = [...document.querySelectorAll('[data-testid="issue-tabs"] [role="tab"]')].map((tab) => { const r = tab.getBoundingClientRect(); return `${(tab.textContent ?? "").trim()}@${r.left.toFixed(2)}-${r.right.toFixed(2)},${(r.top + scrollY).toFixed(1)}`; });
      return `bar ${box.left.toFixed(2)}-${box.right.toFixed(2)} | ${tabs.join(" ")}`;
    })}`);
    if (process.env.PROBE_SHOT) {
      await page.screenshot({ fullPage: true, path: `${process.env.PROBE_SHOT}/${copy}-${index}-full.png` });
      console.log(`PROBE MAP ${await page.evaluate(() => {
        const out: string[] = [];
        const walk = (element: Element, depth: number) => {
          const box = element.getBoundingClientRect();
          if (box.top + scrollY > 300 || depth > 7) return;
          out.push(`${" ".repeat(depth)}${element.tagName.toLowerCase()}${element.id ? "#" + element.id : ""} ${Math.round(box.top + scrollY)}+${Math.round(box.height)} pos=${getComputedStyle(element).position} ${(element.getAttribute("data-testid") ?? "")} ${(element.getAttribute("class") ?? "").slice(0, 60)} | ${(element.textContent ?? "").trim().slice(0, 40)}`);
          for (const child of element.children) walk(child, depth + 1);
        };
        walk(document.body, 0);
        return out.join(String.fromCharCode(10));
      })}`);
    }
    console.log(`PROBE #${copy} ${shape}: ${moved.length} moved frames, before=${before}`);
    if (moved.length > 0 || process.env.PROBE_ALL) {
      const lines = await page.evaluate((start) => (window as unknown as { timeline: string[] }).timeline.filter((line) => Number(line.split(" ")[0]) >= start), from);
      console.log(lines.map((line) => `PROBE #${copy} | ${line}`).join(String.fromCharCode(10)));
    }
    expect(moved, `no painted frame drew the row below anywhere else (${shape})`).toEqual([]);
  }
});

// SLOW(>=2s): one page load, answered with keys only.
test("tree-keys-option: keys alone answer as in the Inbox: a digit chooses an option, the arrows move the choice, Enter puts the caret in the field and Ctrl+Enter sends; the views in tree mode carry no margin", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Choose by keys alone");
  const post = await comment(key, `dispatch://${key}`, "A queue that keeps its order.");
  const id = await ask(
    key,
    `dispatch://${key}/comment/${post}`,
    "Which way should it keep?",
    OPTIONS
  );
  for (const view of ["spec", "verification", "decisions"]) {
    await page.goto(`/issues/${key}/${view}?conversation=tree`);
    await expect(page.locator(`#issue-${view}-panel`)).toBeVisible();
    await expect(
      page.getByText(/^Review \(\d+\)$/),
      `the ${view} view in tree mode has no margin drawer`
    ).toHaveCount(0);
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await expect(question).toBeFocused();
  const radio = (name: string) => question.getByRole("radio", { name });
  await page.keyboard.press("2");
  await expect(radio(OPTIONS[1]), "2 chooses the second option").toBeFocused();
  await expect(radio(OPTIONS[1])).toBeChecked();
  await page.keyboard.press("ArrowUp");
  await expect(radio(OPTIONS[0])).toBeFocused();
  await expect(radio(OPTIONS[0])).toBeChecked();
  await expect(question, "the arrows stay in the question").toHaveAttribute(
    "aria-selected",
    "true"
  );
  await page.keyboard.press("Enter");
  const field = question.locator("[data-ask-answer]");
  await expect(field, "Enter on the chosen option puts the caret in the field").toBeFocused();
  await page.keyboard.press("Control+Enter");
  await expect
    .poll(
      async () =>
        (await readNodes(key)).find((node) => node.kind === "ask" && node.id === id)?.answer
          ?.selected ?? [],
      { message: "the stored answer chose the first option" }
    )
    .toEqual([OPTIONS[0]]);
});

// SLOW(>=2s): one page load; the person writes a post, a session writes under it, Ctrl+Z.
test("tree-undo-post: Ctrl+Z takes back the person's own post even with a session's proposals under it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Take back a post");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const words = "A post the person takes back.";
  await expect(page.getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");
  let post = "";
  await expect
    .poll(async () => {
      post = (await readNodes(key)).find((node) => node.kind === "comment")?.id ?? "";
      return post;
    })
    .not.toBe("");
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeVisible();
  const under = `dispatch://${key}/comment/${post}`;
  const first = await propose(key, under, "The post holds a first requirement.");
  const second = await propose(key, under, "The post holds a second requirement.");
  await expect(rowOf(page, nodeRow(second.address))).toBeVisible();
  await expect(postRow, "the saved post keeps the focus while proposals arrive").toBeFocused();
  await page.keyboard.press("Control+z");
  await expect(postRow, "the post is taken back").toHaveAttribute("data-tree-state", "deleted");
  await expect(rowOf(page, nodeRow(first.address))).toBeVisible();
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === post)?.state)
    .toBe("deleted");
});

// SLOW(>=2s): one page load; the person writes a post after another, then takes it back by Ctrl+Z.
test("tree-undo-focus: after Ctrl+Z takes back a post with nothing under it, the focus stays in the tree and the keys still work", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Keys after a take back");
  const kept = await comment(key, `dispatch://${key}`, "A post that stays.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const keptRow = rowOf(page, `comment/${kept}`);
  await expect(keptRow).toBeFocused();
  await page.keyboard.press("Enter");
  const field = page.getByRole("textbox", { name: "Row words" });
  await expect(field).toBeFocused();
  await page.keyboard.type("A post taken back at once.");
  await page.keyboard.press("Escape");
  let post = "";
  await expect
    .poll(async () => {
      post =
        (await readNodes(key)).find((node) => node.id !== kept && node.kind === "comment")?.id ??
        "";
      return post;
    })
    .not.toBe("");
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeFocused();
  await page.keyboard.press("Control+z");
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === post)?.state ?? "gone")
    .not.toBe("live");
  const focused = () =>
    page.evaluate(() => {
      const active = document.activeElement;
      return active?.getAttribute("data-tree-row") ?? active?.tagName ?? "";
    });
  await expect.poll(focused, { message: "the focus stays on a row of the tree" }).not.toBe("BODY");
  await expect.poll(focused).toMatch(/^comment\//);
  await page.keyboard.press("Home");
  await expect(keptRow, "the keys still move in the tree").toBeFocused();
});

interface StoredAsk {
  readonly id: string;
  readonly state: string;
  readonly [field: string]: unknown;
}

async function storedAsks(key: string): Promise<readonly StoredAsk[]> {
  const response = await fetch(new URL(`/api/v1/issues/${key}/asks`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the asks of ${key}: ${await response.clone().text()}`).toBe(200);
  return (await response.json()) as readonly StoredAsk[];
}

async function storedComment(id: string): Promise<Record<string, unknown>> {
  const response = await fetch(new URL(`/api/v1/comments/${id}`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the comment ${id}: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly comment: Record<string, unknown> }).comment;
}

const asked = (ask: StoredAsk) => ({
  asked_of: ask.asked_of,
  author: ask.author,
  kind: ask.kind,
  multiple: ask.multiple,
  options: (
    ask.options as readonly { readonly label: string; readonly description?: string }[]
  ).map(({ description, label }) => ({ description, label })),
  question: ask.question,
  urgency: ask.urgency,
});

const posted = (comment: Record<string, unknown>) => ({
  author: comment.author,
  body: comment.body,
  mentions: (
    comment.mentions as readonly { readonly delivery: string; readonly target: string }[]
  ).map(({ delivery, target }) => ({ delivery, target })),
});

async function deleteThenUndo(page: Page, row: Locator): Promise<void> {
  await row.locator("[data-tree-bullet]").click();
  await page.locator('[data-tree-menu-act="delete"]').click();
  await expect
    .poll(async () =>
      (await row.count()) === 0 ? "gone" : await row.getAttribute("data-tree-state")
    )
    .toMatch(/^(deleted|gone)$/);
  await page.keyboard.press("Control+z");
}

// SLOW(>=2s): one page load; the person deletes their own question and post from the menu, then Ctrl+Z each.
test("tree-remake: Delete and Ctrl+Z open the person's own question and post again with every field they held, at their place", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1200 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Delete and put back");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a question.");
  const under = `dispatch://${key}/comment/${post}`;
  const askResponse = await send(
    `/api/v2/issues/${key}/asks`,
    {
      asked_of: "bob",
      kind: "question",
      multiple: true,
      options: [
        { description: "Leaves the outline room.", label: "A narrow column" },
        { label: "A quarter of the screen" },
      ],
      question: "How wide should the map be?",
      under,
      urgency: "high",
    },
    "alice"
  );
  expect(askResponse.status, `the person's ask: ${await askResponse.clone().text()}`).toBe(201);
  const question = ((await askResponse.json()) as { readonly id: string }).id;
  const replyResponse = await send(
    `/api/v2/issues/${key}/comments`,
    {
      after: `dispatch://${key}/ask/${question}`,
      body: "The planner should read this before the morning run.",
      delivery: "btw",
      mentions: [{ target: `session:${sessionIds.planner}` }],
      under,
    },
    "alice"
  );
  expect(replyResponse.status, `the person's reply: ${await replyResponse.clone().text()}`).toBe(
    201
  );
  const reply = ((await replyResponse.json()) as { readonly id: string }).id;
  const before = asked((await storedAsks(key)).find((each) => each.id === question) as StoredAsk);
  const beforeReply = posted(await storedComment(reply));
  expect(beforeReply.mentions, "the post holds its mention with its delivery").toEqual([
    { delivery: "btw", target: `session:${sessionIds.planner}` },
  ]);

  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${reply}`)).toBeVisible();

  await deleteThenUndo(page, rowOf(page, `ask/${question}`));
  let again: StoredAsk | undefined;
  await expect
    .poll(
      async () => {
        again = (await storedAsks(key)).find(
          (each) => each.id !== question && each.state === "open"
        );
        return again === undefined ? undefined : asked(again);
      },
      { message: "the question opened again holds every field it held" }
    )
    .toEqual(before);

  await deleteThenUndo(page, rowOf(page, `comment/${reply}`));
  let replyAgain = "";
  await expect
    .poll(async () => {
      replyAgain =
        (await readNodes(key)).find(
          (node) =>
            node.kind === "comment" &&
            node.id !== post &&
            node.id !== reply &&
            node.state === "live"
        )?.id ?? "";
      return replyAgain;
    })
    .not.toBe("");
  await expect
    .poll(async () => posted(await storedComment(replyAgain)), {
      message: "the post written again holds its mention",
    })
    .toEqual(beforeReply);

  const order = (await readNodes(key))
    .filter((node) => node.id !== question && node.id !== reply)
    .map((node) => `${node.kind}/${node.id}`);
  expect(order, "each stands where the deleted one stood").toEqual([
    `comment/${post}`,
    `ask/${again?.id}`,
    `comment/${replyAgain}`,
  ]);
});

// SLOW(>=2s): fourteen questions five levels deep on a held clock, moved three minutes on.
test("tree-time-height: a question's row keeps its height when its time reads minutes ago, whatever the length of its by line", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("A time that ages");
  let under = `dispatch://${key}`;
  for (let level = 1; level <= 4; level += 1) {
    under = `dispatch://${key}/comment/${await comment(key, under, `Level ${level}.`)}`;
  }
  const ids: string[] = [];
  for (let length = 1; length <= 14; length += 1) {
    const actor = { ...SESSION, origin: { session_title: `Session ${"title ".repeat(length)}` } };
    const response = await send(
      `/api/v2/issues/${key}/asks`,
      { actor, options: [], question: `Question ${length}?`, under },
      "session"
    );
    expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
    ids.push(((await response.json()) as { readonly id: string }).id);
  }
  await page.clock.install({ time: new Date() });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const rows = ids.map((id) => rowOf(page, `ask/${id}`));
  for (const row of rows) await expect(row).toHaveAttribute("aria-level", "5");
  const heights = () =>
    Promise.all(
      rows.map((row) => row.evaluate((element) => element.getBoundingClientRect().height))
    );
  const before = await heights();
  await page.clock.fastForward("03:00");
  for (const row of rows) {
    await expect(row.locator('[data-tree-field="by"]')).toContainText("3 minutes ago");
  }
  await page.waitForTimeout(300);
  expect(await heights(), "no row's height changed with its time").toEqual(before);
  for (const row of rows) expect(await cutWords(row), "nothing in its lines is cut").toEqual([]);
});

const HEADER_SHAPES = [
  { login: PERSON, shape: "the status line already wraps" },
  { login: "a-person-with-a-name", shape: "the approval actions just fill the status line" },
] as const;

for (const { login, shape } of HEADER_SHAPES) {
  test.describe(`assigned to ${login}`, () => {
    test.use({ signedIn: login });

    // SLOW(>=2s): thirty posts so the page can scroll, one page load at 800 px, a session's approval request, then Approve.
    test(`tree-header-still: at 800 px the tree stays where it is when ${shape}, both when an approval request arrives and when the person approves`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width: 800 });
      await page.goto("/");
      await ensureMadeProject();
      const issue = await createIssue({
        assignee: login,
        project: PROJECT,
        spec: "The plan.",
        title: "Approve while open",
      });
      const posts: string[] = [];
      for (let index = 1; index <= 30; index += 1) {
        posts.push(await comment(issue.key, `dispatch://${issue.key}`, `Post number ${index}.`));
      }
      await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
      const row = rowOf(page, `comment/${posts[0]}`);
      await expect(row).toBeVisible();
      await page.evaluate(() => window.scrollTo(0, 0));
      await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
      await page.waitForTimeout(300);
      const state = page.getByTestId("issue-state");
      const heights = () =>
        page.evaluate(() =>
          [...document.querySelectorAll('[data-testid^="issue-state"]')]
            .map(
              (each) =>
                `${each.getAttribute("data-testid")}:${Math.round(each.getBoundingClientRect().height)}`
            )
            .join(" ")
        );
      const before = await topOf(row);
      const first = await heights();
      await requestApproval(
        issue.primary_artifact_id,
        {},
        {
          actor: {
            id: sessionIds.planner,
            kind: "session",
            origin: { session_title: "Architect" },
          },
          as: "agent",
        }
      );
      await expect(page.getByTestId("issue-whose-turn")).toBeVisible();
      await expect(
        state.getByRole("button", { exact: true, name: "Request changes" })
      ).toBeVisible();
      await page.waitForTimeout(300);
      const asked = await heights();
      expect(
        Math.abs((await topOf(row)) - before),
        `the request moved nothing under the header (${first} -> ${asked})`
      ).toBeLessThan(1);
      await state.getByRole("button", { exact: true, name: "Approve" }).click();
      await expect(state.getByRole("button", { name: "Approved v1" })).toBeVisible();
      await expect(page.getByTestId("issue-whose-turn")).toHaveCount(0);
      await page.waitForTimeout(300);
      expect(
        Math.abs((await topOf(row)) - before),
        `Approve moved nothing under the header (${asked} -> ${await heights()})`
      ).toBeLessThan(1);
    });
  });
}

const DEPTHS = [
  { height: 900, title: "Seven levels at a desk", width: 800 },
  { height: 844, title: "Seven levels on a phone", width: 390 },
] as const;

test.describe("signed in with a long login", () => {
  test.use({ signedIn: PERSON });

  // SLOW(>=2s): two widths, each an issue seven levels deep and a page load.
  test("tree-depth-words: seven levels down, no state word and no kind word is cut, at 800 and 390 px", async ({
    page,
  }) => {
    await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect of the deep log" }]);
    for (const size of DEPTHS) {
      await test.step(`${size.width} px`, async () => {
        await page.setViewportSize({ height: size.height, width: size.width });
        const key = await newIssue(size.title);
        let under = `dispatch://${key}`;
        for (let level = 1; level <= 6; level += 1) {
          under = `dispatch://${key}/comment/${await comment(key, under, `Level ${level}.`)}`;
        }
        const proposed = await propose(key, under, "This one waits.");
        const accepted = await propose(key, under, "This one is accepted.");
        await operate(key, { node: accepted.address, op: "settle" }, PERSON);
        const rejected = await propose(key, under, "This one is rejected by a long name.");
        await operate(key, { node: rejected.address, op: "delete" }, PERSON);
        const onPage = await propose(key, under, "This one is rejected on the page.");
        const open = await ask(key, under, "Is this one open?", []);
        const closed = await ask(key, under, "Is this one closed?", []);
        const resolved = await send(
          `/api/v1/asks/${closed}/resolve`,
          { kind: "resolved", reason: "Answered elsewhere." },
          "session"
        );
        expect(resolved.ok, `the session closes its ask: ${await resolved.clone().text()}`).toBe(
          true
        );
        const gone = await comment(key, under, "A post deleted at once.");
        await comment(key, `dispatch://${key}/comment/${gone}`, "A reply that keeps it drawn.");
        const deleted = await fetch(new URL(`/api/v2/comments/${gone}`, baseUrl), {
          body: "{}",
          headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
          method: "DELETE",
        });
        expect(deleted.ok, `the person deletes the post: ${await deleted.clone().text()}`).toBe(
          true
        );
        await page.goto(`/issues/${key}/conversation?conversation=tree`);
        const pageRow = rowOf(page, nodeRow(onPage.address));
        await pageRow.getByRole("button", { exact: true, name: "Reject" }).click();
        await expect(pageRow).toHaveAttribute("data-tree-state", "rejected");
        await expect(pageRow.locator('[data-tree-state="rejected"]')).toContainText(PERSON);
        const rows: Record<string, Locator> = {
          accepted: rowOf(page, nodeRow(accepted.address)),
          closed: rowOf(page, `ask/${closed}`),
          deleted: rowOf(page, `comment/${gone}`),
          open: rowOf(page, `ask/${open}`),
          "page-rejected": pageRow,
          proposed: rowOf(page, nodeRow(proposed.address)),
          rejected: rowOf(page, nodeRow(rejected.address)),
        };
        await expect(rows.deleted ?? pageRow).toHaveAttribute("data-tree-state", "deleted");
        const soft = expect.configure({ soft: true });
        for (const [name, row] of Object.entries(rows)) {
          await expect(row, `${name} is drawn`).toBeVisible();
          await soft(row, `${name} stands seven levels down`).toHaveAttribute("aria-level", "7");
          await soft
            .poll(() => cutWords(row), { message: `${name}: nothing in its lines is cut` })
            .toEqual([]);
        }
      });
    }
  });
});

// SLOW(>=2s): one page load with no agent registry.
test("tree-origin-title: a session's own title on its write names its row when no registry knows it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1280 });
  await setLiveSessions([]);
  const key = await newIssue("A title the writer brings");
  const title = "Architect who names itself";
  const post = await comment(key, `dispatch://${key}`, "A post for the session to answer.");
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({
      actor: { ...SESSION, origin: { session_title: title } },
      body: "A reply that carries its writer's title.",
      under: `dispatch://${key}/comment/${post}`,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `the session's reply: ${await response.clone().text()}`).toBe(true);
  const reply = ((await response.json()) as { readonly id: string }).id;
  const stored = (await readNodes(key)).find((node) => node.id === reply);
  expect(stored?.author?.[0]?.origin?.session_title, "the read keeps the writer's title").toBe(
    title
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const by = rowOf(page, `comment/${reply}`).locator('[data-tree-field="by"]');
  await expect(by, "the page names the session by the title its write carried").toContainText(
    title
  );
  await expect(by).not.toContainText("An agent");
});

// SLOW(>=2s): one page load at 1440 px with a mouse; the bullet menu of a post that holds a proposal.
test("tree-menu-whole: a row's open menu is drawn whole over the rows below it, and a real pointer reaches each item", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("A menu drawn whole");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a proposal.");
  const proposal = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "The store keeps one order."
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, nodeRow(proposal.address))).toBeVisible();
  const row = rowOf(page, `comment/${post}`);
  await row.locator("[data-tree-bullet]").click();
  const menu = page.locator("[data-tree-menu]");
  await expect(menu).toBeVisible();
  const items = menu.getByRole("menuitem");
  expect(await items.count(), "the menu offers its acts").toBeGreaterThanOrEqual(3);
  const hidden = await menu.evaluate((element) =>
    [...element.querySelectorAll<HTMLElement>('[role="menuitem"]')].flatMap((item) => {
      const box = item.getBoundingClientRect();
      const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      return hit !== null && item.contains(hit) ? [] : [item.textContent ?? ""];
    })
  );
  expect(hidden, "no item of the open menu is covered or cut").toEqual([]);
  await items.last().hover();
  await items.last().click();
  await expect(menu).toHaveCount(0);
  await expect(page.locator("[data-tree-crumbs]"), "Zoom in, the last item, ran").toBeVisible();
});

const MANY = ["Waiting on me first", "Waiting on the reader", "Waiting on the build"] as const;

async function brokenWords(line: Locator): Promise<readonly string[]> {
  return line.evaluate((element) => {
    const walk = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    const broken: string[] = [];
    while (walk.nextNode() !== null) {
      const node = walk.currentNode;
      const words = node.textContent ?? "";
      const owner = node.parentElement;
      const where =
        owner === null
          ? "?"
          : `${owner.tagName.toLowerCase()}${owner.className === "" ? "" : `.${String(owner.className).split(" ").join(".")}`}`;
      for (const found of words.matchAll(/\S+/gu)) {
        const at = found.index;
        const range = document.createRange();
        range.setStart(node, at);
        range.setEnd(node, at + found[0].length);
        const tops = new Set(
          [...range.getClientRects()]
            .filter((box) => box.width > 0.5)
            .map((box) => Math.round(box.top))
        );
        if (tops.size > 1) broken.push(`${found[0]} in ${where}`);
      }
    }
    return broken;
  });
}

// SLOW(>=2s): two widths, each a page load with an answer that chose three options and wrote a note.
test("tree-answer-words: no word of an answer that chose three options and wrote a note is drawn in two pieces", async ({
  page,
}) => {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("An answer whose words stay whole");
  const post = await comment(key, `dispatch://${key}`, "A queue that keeps its order.");
  const asked = await send(
    `/api/v2/issues/${key}/asks`,
    {
      multiple: true,
      options: MANY.map((label) => ({ label })),
      question: "What are we waiting for?",
      under: `dispatch://${key}/comment/${post}`,
    },
    "session"
  );
  expect(asked.status, `the ask: ${await asked.clone().text()}`).toBe(201);
  const id = ((await asked.json()) as { readonly id: string }).id;
  const answered = await send(
    `/api/v1/asks/${id}/answer`,
    {
      expected_edited_at: null,
      selected: [...MANY],
      text: "Waiting on me first, then the reader.",
    },
    "alice"
  );
  expect(answered.status, `the answer: ${await answered.clone().text()}`).toBe(200);
  for (const width of [800, 390]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const answer = rowOf(page, `ask/${id}/answer`);
    await expect(answer).toBeVisible();
    const line = answer.locator("[data-tree-answer-line]");
    await expect(line).toContainText("Waiting on me first");
    expect(await brokenWords(line), `${width} px: words drawn in two pieces`).toEqual([]);
  }
  const answer = rowOf(page, `ask/${id}/answer`).locator("[data-tree-answer-line]");
  const broken: string[] = [];
  for (let width = 380; width <= 1440; width += 6) {
    await page.setViewportSize({ height: 900, width });
    const words = await brokenWords(answer);
    if (words.length > 0) broken.push(`${width} px: ${words.join(" ")}`);
  }
  expect(broken, "widths where a word of the note is drawn in two pieces").toEqual([]);
});
