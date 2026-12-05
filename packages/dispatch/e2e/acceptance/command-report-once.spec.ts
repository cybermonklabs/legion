// Start either local stack with scripts/e2e/envoy-session-delivery.sh --serve. Set SEND_ROW_ORIGIN
// and SEND_ROW_OMP from its printed Dispatch URL and Oh My Pi session ID. From packages/dispatch:
//   bunx playwright test e2e/acceptance/command-report-once.spec.ts --workers=1
import type { AgentConversationRead, AgentStreamFrame, AgentStreamReplay } from "@legion/contracts";
import { type Browser, expect, type Page, test } from "@playwright/test";

import type { LiveServerFrame } from "../../web/src/api/types";
import { isLiveSocketUrl } from "../live-socket-watch";

function input(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`Set ${name} from envoy-session-delivery.sh --serve`);
  return value;
}

const origin = new URL(input("SEND_ROW_ORIGIN"));
if (origin.protocol !== "http:" || origin.hostname !== "127.0.0.1") {
  throw new Error("SEND_ROW_ORIGIN must name the loopback Dispatch stack");
}
const session = input("SEND_ROW_OMP");
const liveURL = new URL(`/agents/${encodeURIComponent(session)}/live`, origin).href;
const messagesURL = new URL(`/api/v1/agents/${encodeURIComponent(session)}/messages`, origin).href;
const contextOptions = {
  extraHTTPHeaders: { "X-Dispatch-User": "live-delivery" },
  viewport: { height: 950, width: 1280 },
};
const replyLabel = "Reply via Dispatch";
const replayLoads = 10;
const timeout = 25_000;

interface ShellFixture {
  readonly command: string;
  readonly commandId: string;
  readonly exit: string;
  readonly ordinaryReplyId: string;
  readonly output: string;
  readonly report: string;
  readonly reportReplyId: string;
}

async function send(page: Page, body: string): Promise<string> {
  await page.getByTestId("agent-composer").locator("textarea").fill(body);
  const [posted] = await Promise.all([
    page.waitForResponse(
      (response) => response.url() === messagesURL && response.request().method() === "POST"
    ),
    page.getByRole("button", { exact: true, name: "Send" }).click(),
  ]);
  expect(posted.ok(), `POST ${body}: HTTP ${posted.status()}`).toBe(true);
  const { id } = (await posted.json()) as { id: string };
  expect(id, `stored root ID for ${body}`).toBeTruthy();
  return id;
}

async function storedReply(
  page: Page,
  rootId: string,
  matches: (body: string) => boolean,
  description: string
): Promise<string> {
  let id: string | undefined;
  await expect
    .poll(
      async () => {
        const response = await page.request.get(messagesURL);
        await expect(response).toBeOK();
        const rows: AgentConversationRead[] = await response.json();
        id = rows
          .find(({ message }) => message.id === rootId)
          ?.replies?.find(
            (reply) =>
              reply.author.kind === "session" && reply.author.id === session && matches(reply.body)
          )?.id;
        return id;
      },
      { message: `${description} is stored under root ${rootId}`, timeout }
    )
    .toBeTruthy();
  if (id === undefined) throw new Error(`No stored ${description} under root ${rootId}`);
  return id;
}

async function seed(browser: Browser): Promise<ShellFixture> {
  const context = await browser.newContext(contextOptions);
  try {
    const page = await context.newPage();
    await page.goto(liveURL);
    const ordinary = await send(page, "/model");
    const ordinaryReplyId = await storedReply(
      page,
      ordinary,
      (body) => body.trim() !== "",
      "/model reply"
    );
    const output = `command-report-once-${crypto.randomUUID()}`;
    const command = `! printf '%s' ${output}; exit 7`;
    const exit = "The command ended with exit status 7.";
    const report = `${command}\n\n\`\`\`\n${output}\n\`\`\`\n\n${exit}`;
    const commandId = await send(page, command);
    const reportReplyId = await storedReply(
      page,
      commandId,
      (body) => body === report,
      "shell report"
    );
    return { command, commandId, exit, ordinaryReplyId, output, report, reportReplyId };
  } finally {
    await context.close();
  }
}

/** Delay the conversation, not the connection. Forward the real bytes in order, through the
 * report replay first, then later frames once the replay's DOM effects have been measured. */
async function holdReplay(page: Page, fixture: ShellFixture) {
  const held: (() => void)[] = [];
  const earlierIds = new Set<string>();
  let marker: string | undefined;
  let replayEnd = 0;
  let released = false;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const server = route.connectToServer();
    server.onClose((code, reason) =>
      route.close({
        ...(code === undefined ? {} : { code }),
        ...(reason === undefined ? {} : { reason }),
      })
    );
    server.onMessage((message) => {
      const frame = JSON.parse(String(message)) as LiveServerFrame;
      if (released || frame.type !== "agent" || frame.event === "responder") {
        route.send(message);
        return;
      }
      held.push(() => route.send(message));
      if (marker !== undefined) return;
      if (frame.event === "frame") {
        const entry = frame.data as AgentStreamFrame;
        if (entry.kind === "message") earlierIds.add(entry.message.id);
        return;
      }
      const replay = frame.data as AgentStreamReplay;
      if (replay.session_id !== session) return;
      const messages = replay.frames.flatMap((entry) =>
        entry.kind === "message" ? [entry.message] : []
      );
      const hasReport = messages.some(
        (entry) =>
          entry.role === "user" &&
          entry.dispatchMessageId === fixture.commandId &&
          entry.parts.some((part) => part.type === "text" && part.text === fixture.report)
      );
      if (hasReport) {
        marker = messages.find(
          (entry) =>
            entry.role === "assistant" &&
            entry.dispatchMessageId === undefined &&
            !earlierIds.has(entry.id) &&
            entry.parts.some((part) => part.type === "text" && part.text.trim() !== "")
        )?.id;
        if (marker !== undefined) replayEnd = held.length;
      }
      for (const entry of messages) earlierIds.add(entry.id);
    });
  });
  return {
    marker: () => marker,
    releaseReplay() {
      for (const send of held.splice(0, replayEnd)) send();
    },
    releaseRest() {
      released = true;
      for (const send of held.splice(0)) send();
    },
  };
}

function afterPaint(page: Page): Promise<void> {
  return page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
}

type ReportPart = "line" | "fence" | "output" | "exit";
type ReportParts<T> = Record<ReportPart, T>;

interface ReportSnapshot {
  readonly commands: Element[];
  readonly parts: ReportParts<Element[]>;
}

interface ReportRows {
  readonly commandRows: string[];
  readonly exitRows: string[];
  readonly fenceRows: string[];
  readonly lineRows: string[];
  readonly outputRows: string[];
}

interface ReportVerdict {
  readonly added: ReportParts<number>;
  readonly after: ReportRows;
  readonly before: ReportRows;
  readonly removed: ReportParts<number>;
  readonly replyRows: string[];
  readonly sameCommandRow: boolean;
  readonly sameReportElements: boolean;
}

interface ReportProbe {
  captureBefore(): void;
  verdict(): ReportVerdict;
}

type ProbeWindow = Window & { commandReportProbe?: ReportProbe };

// Runs in the page before its scripts, so the observer can see even a row that disappears before
// the first assertion. Keep DOM references here, not HTML or text snapshots in the test process.
function installReportProbe({
  command,
  commandId,
  exit,
  output,
  reportReplyId,
}: ShellFixture): void {
  const rowSelector = "[data-message-id]";
  const replySelector = '[data-testid="agent-dispatch-reply"]';
  const partSelector = "p, pre, code";
  const commandKey = `dispatch:${commandId}`;
  const replyKey = `dispatch:${reportReplyId}`;
  const added = new Map<Element, ReportPart>();
  const removed = new Map<Element, ReportPart>();
  const replyRows = new Set<Element>();

  function rowFor(node: Node): Element | null {
    return (node instanceof Element ? node : node.parentElement)?.closest(rowSelector) ?? null;
  }

  function matches(root: Element, selector: string): Element[] {
    const descendants = [...root.querySelectorAll(selector)];
    return root.matches(selector) ? [root, ...descendants] : descendants;
  }

  function part(element: Element, row: Element | null): ReportPart | undefined {
    if (row === null) return undefined;
    const text = element.textContent?.trim();
    if (element.tagName === "PRE" && text === output) return "fence";
    if (element.tagName === "CODE" && text === output) return "output";
    if (element.tagName !== "P") return undefined;
    if (text === command) return "line";
    if (text === exit) {
      // Polling would miss an exit paragraph that replay removes between samples.
      const rowId = row.getAttribute("data-message-id");
      if (rowId === commandKey || rowId === replyKey || row.textContent?.includes(output)) {
        return "exit";
      }
    }
    return undefined;
  }

  function rememberReply(row: Element | null): void {
    if (!row?.matches(replySelector)) return;
    // Polling would miss a reply row that replay removes between samples.
    const rowId = row.getAttribute("data-message-id");
    if (rowId === replyKey || row.textContent?.includes(output)) {
      replyRows.add(row);
    }
  }

  function rememberNodes(nodes: NodeList, target: Node, seen: Map<Element, ReportPart>): void {
    const parentRow = rowFor(target);
    rememberReply(parentRow);
    for (const node of nodes) {
      if (!(node instanceof Element)) continue;
      for (const row of matches(node, replySelector)) rememberReply(row);
      for (const element of matches(node, partSelector)) {
        const kind = part(element, rowFor(element) ?? parentRow) ?? added.get(element);
        if (kind !== undefined) seen.set(element, kind);
      }
    }
  }

  function remember(records: MutationRecord[]): void {
    for (const record of records) {
      rememberNodes(record.removedNodes, record.target, removed);
      rememberNodes(record.addedNodes, record.target, added);
    }
  }

  const observer = new MutationObserver(remember);
  observer.observe(document, { childList: true, subtree: true });

  function snapshot(): ReportSnapshot {
    remember(observer.takeRecords());
    const parts: ReportParts<Element[]> = { exit: [], fence: [], line: [], output: [] };
    for (const element of document.querySelectorAll(partSelector)) {
      const kind = part(element, rowFor(element));
      if (kind !== undefined) parts[kind].push(element);
    }
    const commands = [...document.querySelectorAll(rowSelector)].filter(
      (row) => row.getAttribute("data-message-id") === commandKey
    );
    return { commands, parts };
  }

  function rowName(row: Element | null): string {
    return `${row?.getAttribute("data-testid")}/${row?.getAttribute("data-message-id")}`;
  }

  function describe({ commands, parts }: ReportSnapshot): ReportRows {
    return {
      commandRows: commands.map(rowName),
      exitRows: parts.exit.map((element) => rowName(rowFor(element))),
      fenceRows: parts.fence.map((element) => rowName(rowFor(element))),
      lineRows: parts.line.map((element) => rowName(rowFor(element))),
      outputRows: parts.output.map((element) => rowName(rowFor(element))),
    };
  }

  function counts(parts: ReadonlyMap<Element, ReportPart>): ReportParts<number> {
    const totals = { exit: 0, fence: 0, line: 0, output: 0 };
    for (const kind of parts.values()) totals[kind] += 1;
    return totals;
  }

  let before: { nodes: ReportSnapshot; rows: ReportRows } | undefined;
  (window as ProbeWindow).commandReportProbe = {
    captureBefore() {
      const nodes = snapshot();
      before = { nodes, rows: describe(nodes) };
    },
    verdict() {
      if (before === undefined) {
        throw new Error("Capture the first painted report before taking the verdict");
      }
      const after = snapshot();
      observer.disconnect();
      const sameNodes = (initial: Element[], final: Element[]) =>
        initial.length === final.length && initial.every((node, index) => node === final[index]);
      return {
        added: counts(added),
        after: describe(after),
        before: before.rows,
        removed: counts(removed),
        replyRows: [...replyRows].map(rowName),
        sameCommandRow: sameNodes(before.nodes.commands, after.commands),
        sameReportElements:
          sameNodes(before.nodes.parts.line, after.parts.line) &&
          sameNodes(before.nodes.parts.fence, after.parts.fence) &&
          sameNodes(before.nodes.parts.output, after.parts.output) &&
          sameNodes(before.nodes.parts.exit, after.parts.exit),
      };
    },
  };
}

async function coldLoad(browser: Browser, fixture: ShellFixture, load: number): Promise<void> {
  const release = load <= replayLoads;
  const context = await browser.newContext(contextOptions);
  try {
    const page = await context.newPage();
    const replay = await holdReplay(page, fixture);
    await page.addInitScript(installReportProbe, fixture);
    await page.goto(liveURL);
    const thread = page.getByTestId("agent-thread");
    const output = page.locator("pre code").filter({ hasText: fixture.output });
    const reportRow = thread.locator("[data-message-id]").filter({ has: output }).first();
    const ordinaryReply = thread
      .getByTestId("agent-dispatch-reply")
      .and(page.locator(`[data-message-id="dispatch:${fixture.ordinaryReplyId}"]`))
      .getByText(replyLabel, { exact: true });

    // On main the first report is in a reply. Capture it as-is and let the replay replace it
    // before asserting where it belongs or whether it was drawn twice.
    await expect(reportRow.locator(output).first()).toBeVisible({ timeout });
    await expect(reportRow.getByText(fixture.exit, { exact: true }).first()).toBeVisible({
      timeout,
    });
    await expect(ordinaryReply).toBeVisible({ timeout });
    await expect
      .poll(replay.marker, {
        message:
          "the held replay contains this shell report and an independent streamed assistant turn",
        timeout,
      })
      .toBeTruthy();
    const markerId = replay.marker();
    if (markerId === undefined) throw new Error("No assistant marker in the held replay");
    const marker = thread
      .getByTestId("agent-message-assistant")
      .and(page.locator(`[data-message-id=${JSON.stringify(markerId)}]`));
    await expect(marker).toHaveCount(0);
    const probe = await page.evaluateHandle((): ReportProbe => {
      const watch = (window as ProbeWindow).commandReportProbe;
      if (watch === undefined) throw new Error("No report observer before paint");
      return watch;
    });
    await afterPaint(page);
    await probe.evaluate((watch) => watch.captureBefore());

    if (release) {
      replay.releaseReplay();
      await expect(marker).toBeVisible({ timeout });
    }
    await afterPaint(page);
    const verdict = await probe.evaluate((watch) => watch.verdict());
    if (!release) await expect(marker).toHaveCount(0);

    const ownRow = [`agent-message-user/dispatch:${fixture.commandId}`];
    const inOwnRow: ReportRows = {
      commandRows: ownRow,
      exitRows: ownRow,
      fenceRows: ownRow,
      lineRows: ownRow,
      outputRows: ownRow,
    };
    expect(
      verdict,
      `cold load ${load}: ${release ? "report replay applied" : "report replay withheld"}`
    ).toEqual({
      added: { exit: 1, fence: 1, line: 1, output: 1 },
      after: inOwnRow,
      before: inOwnRow,
      removed: { exit: 0, fence: 0, line: 0, output: 0 },
      replyRows: [],
      sameCommandRow: true,
      sameReportElements: true,
    });
    await expect(ordinaryReply).toBeVisible();
    if (release) replay.releaseRest();
  } finally {
    await context.close();
  }
}

test("c-command-report-once: one painted command report across a cold replay", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const fixture = await seed(browser);
  for (let load = 1; load <= replayLoads + 1; load += 1) {
    await test.step(`cold load ${load}`, () => coldLoad(browser, fixture, load));
  }
  console.log(
    JSON.stringify({
      check: "c-command-report-once",
      replayApplied: replayLoads,
      replayWithheld: 1,
    })
  );
});
