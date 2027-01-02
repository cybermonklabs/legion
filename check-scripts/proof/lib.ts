import pw from "/legion/workspaces/cybermonklabs/legion/infra-10588/packages/dispatch/node_modules/@playwright/test/index.js";
const { chromium } = pw as any;
type Browser = any; type BrowserContext = any; type Page = any;

export const open = ["triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro"];

export async function launch(): Promise<Browser> {
  return chromium.launch({
    executablePath: "/usr/local/bin/chromium",
    args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });
}

export async function signedIn(browser: Browser, base: string, login = "ada@example.com"): Promise<BrowserContext> {
  const context = await browser.newContext({ baseURL: base, viewport: { width: 1440, height: 1000 } });
  const answer = await context.request.get(`${base}/auth/_dev/signin?login=${encodeURIComponent(login)}`, { maxRedirects: 0 });
  if (answer.status() >= 400) throw new Error(`sign-in ${answer.status()}`);
  return context;
}

export interface Marks { first?: number; all?: number }

export async function watchRows(context: BrowserContext, row = "[data-issue-row]", rows?: number, board = false): Promise<void> {
  await context.addInitScript(({ row, rows, board }) => {
    if (board) for (const login of ["ada@example.com", "ada"]) try { localStorage.setItem(`dispatch.project.issue-view:${login}`, "board"); } catch {}
    const marks: { first?: number; all?: number } = {};
    (window as any).__marks = marks;
    const look = () => {
      if (marks.first === undefined && document.querySelector(row)) marks.first = performance.now();
      if (marks.all !== undefined || marks.first === undefined) return;
      if (rows !== undefined) { if (document.querySelectorAll(row).length >= rows) marks.all = performance.now(); return; }
      if (board) { const column = document.querySelector('[data-board-column="backlog"]'); if (column?.querySelector(row) && !document.querySelector("[aria-label^='Loading'][aria-label$='cards']")) marks.all = performance.now(); return; }
      const text = (document.querySelector("main") ?? document.body).textContent ?? "";
      if (/Loading (the rest|closed)/.test(text)) return;
      if (/\b\d[\d,]* of \d[\d,]* issues?\b/.test(text) || /Page \d+ of \d+/.test(text)) marks.all = performance.now();
    };
    let asked = false;
    new MutationObserver(() => { if (asked) return; asked = true; requestAnimationFrame(() => { asked = false; look(); }); }).observe(document, { childList: true, subtree: true, characterData: true });
  }, { row, rows, board });
}

export const marksOf = (page: Page): Promise<Marks> => page.evaluate(() => ({ ...(window as any).__marks }));

export async function whenAll(page: Page, timeout = 60_000): Promise<Marks> {
  await page.waitForFunction(() => (window as any).__marks?.all !== undefined, undefined, { timeout });
  return marksOf(page);
}

export async function tableKeys(page: Page, scope = "body"): Promise<string[]> {
  return page.evaluate(async (scope) => {
    const keys: string[] = [];
    const seen = new Set<string>();
    const root = document.querySelector(scope)!;
    const frame = () => new Promise<void>((done) => requestAnimationFrame(() => requestAnimationFrame(() => done())));
    const box = (root.querySelector("[data-testid='issues-table-scroll']") ?? root) as HTMLElement;
    const inner = box.scrollHeight > box.clientHeight + 4 && getComputedStyle(box).overflowY !== "visible";
    const scroller = (inner ? box : document.scrollingElement) as HTMLElement;
    scroller.scrollTop = 0;
    await frame();
    const take = () => {
      const rows = [...root.querySelectorAll<HTMLElement>("[data-issue-row]")]
        .map((row) => ({ key: row.dataset.issueRow!, top: row.getBoundingClientRect().top }))
        .sort((a, b) => a.top - b.top);
      for (const { key } of rows) if (!seen.has(key)) { seen.add(key); keys.push(key); }
    };
    for (;;) {
      take();
      const before = scroller.scrollTop;
      scroller.scrollTop = before + Math.max(200, scroller.clientHeight * 0.7);
      await frame();
      if (scroller.scrollTop <= before + 1) { await frame(); take(); return keys; }
    }
  }, scope);
}

export const median = (values: number[]): number => [...values].sort((a, b) => a - b)[Math.floor(values.length / 2)]!;
