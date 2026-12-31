/** @stack real the row streams a session's frames to an open live view one at a time over the
 *  relay, then answers the view's replay with the same frames after a reload; a second row drops
 *  the live socket, and the reconnected view reads a page of earlier turns through the relay */
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { isAbsolute } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamPart,
  type AgentStreamToolResult,
  DELIVERY_CAPABILITIES,
} from "@legion/contracts";
import type { LiveClientFrame, LiveServerFrame } from "../web/src/api/types";

import { type FakeSession, setLiveSessions } from "./agents";
import { disconnectLiveSockets, publishAgentStreamFrame, publishAgentStreamHistory } from "./api";
import { connect, isLiveSocket, isLiveSocketUrl } from "./live-socket-watch";
import { frontLiveView } from "./live-views";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const FRAMES_FILE = new URL(
  "../../claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json",
  import.meta.url
);
const FRAMES_BYTES = readFileSync(FRAMES_FILE);
const FRAMES: readonly AgentStreamFrame[] = JSON.parse(FRAMES_BYTES.toString("utf8"));

const EVENT_ID_PREFIX = "e:";

interface ToolHeaders {
  readonly ended: string;
  readonly running: string;
}

const TOOL_HEADERS: Readonly<Record<string, ToolHeaders>> = {
  call_20: {
    ended: "echo step done",
    running: "echo step running",
  },
  "context-remaining-call": {
    ended: "get_context_remaining done",
    running: "get_context_remaining running",
  },
  "custom-call": {
    ended: "apply_patch done",
    running: "apply_patch running",
  },
  "image-generation": {
    ended: "image_generation done",
    running: "image_generation running",
  },
  "search-call": {
    ended: "find the project tool done",
    running: "find the project tool running",
  },
  "shell-call": {
    ended: "printf shell done",
    running: "printf shell running",
  },
  "web-search": {
    ended: "Codex rollout format done",
    running: "Codex rollout format running",
  },
};
const NO_ARGUMENTS = "(no arguments)";

interface ToolCard {
  readonly args: string | null;
  readonly header: string;
  readonly output: string | null;
}

type Row =
  | {
      readonly body: string | null;
      readonly id: string;
      readonly kind: "agent-message-event";
      readonly source: string;
    }
  | { readonly id: string; readonly kind: "agent-message-user"; readonly words: string }
  | {
      readonly id: string;
      readonly kind: "agent-message-assistant";
      readonly model: string | null;
      readonly reasoning: readonly string[];
      readonly tools: readonly ToolCard[];
      readonly words: string;
    };

type ShownRow = Row | { readonly id: string; readonly kind: string; readonly words: string };

interface Expected {
  readonly label: string;
  readonly row: Row;
}

function collapse(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

function texts(parts: readonly AgentStreamPart[]): string[] {
  return parts.flatMap((part) => (part.type === "text" ? [part.text] : []));
}

function toolCard(
  call: Extract<AgentStreamPart, { type: "tool-call" }>,
  result: AgentStreamToolResult | undefined
): ToolCard {
  const headers = TOOL_HEADERS[call.toolCallId];
  if (headers === undefined) {
    throw new Error(`no header is written for tool call ${call.toolCallId}`);
  }
  return {
    args: call.argsText === "" ? NO_ARGUMENTS : call.argsText,
    header: result === undefined ? headers.running : headers.ended,
    output: result === undefined || result.output === "" ? null : result.output,
  };
}

function expectedOf(
  message: AgentStreamMessage,
  results: ReadonlyMap<string, AgentStreamToolResult>
): Expected {
  if (message.role === "assistant") {
    const calls = message.parts.flatMap((part) => (part.type === "tool-call" ? [part] : []));
    const reasoning = message.parts.flatMap((part) =>
      part.type === "reasoning" ? [collapse(part.text)] : []
    );
    const what = [
      ...(reasoning.length > 0 ? ["reasoning"] : []),
      ...calls.map((call) => `a ${call.toolName} call`),
    ];
    return {
      label: `${message.id} (the model${what.length > 0 ? `: ${what.join(", ")}` : ""})`,
      row: {
        id: message.id,
        kind: "agent-message-assistant",
        model: message.model ?? null,
        reasoning,
        tools: calls.map((call) => toolCard(call, results.get(call.toolCallId))),
        words: collapse(texts(message.parts).join("\n")),
      },
    };
  }
  if (message.id.startsWith(EVENT_ID_PREFIX)) {
    const [heading, ...rest] = message.parts;
    if (heading?.type !== "text") {
      throw new Error(`${message.id}: an event's first part must be its source heading`);
    }
    const body = texts(rest).join("\n");
    return {
      label: `${message.id} (an event from ${heading.text})`,
      row: {
        body: body === "" ? null : body,
        id: message.id,
        kind: "agent-message-event",
        source:
          message.eventKind === "compaction"
            ? heading.text.slice(0, -AGENT_STREAM_SOURCE_HEADING_SUFFIX.length)
            : heading.text,
      },
    };
  }
  const sender =
    message.dispatchMessageId === undefined
      ? "a person"
      : `a person, through Dispatch message ${message.dispatchMessageId}`;
  return {
    label: `${message.id} (${sender})`,
    row: {
      id: message.id,
      kind: "agent-message-user",
      words: collapse(texts(message.parts).join("\n")),
    },
  };
}

function expectedRows(frames: readonly AgentStreamFrame[]): Expected[] {
  const messages = new Map<string, AgentStreamMessage>();
  const results = new Map<string, AgentStreamToolResult>();
  for (const frame of frames) {
    if (frame.kind === "message") messages.set(frame.message.id, frame.message);
    if (frame.kind === "tool-result") results.set(frame.result.toolCallId, frame.result);
  }
  return [...messages.values()].map((message) => expectedOf(message, results));
}

function changedRow(frame: AgentStreamFrame, before: readonly AgentStreamFrame[]): string | null {
  if (frame.kind === "message") return frame.message.id;
  if (frame.kind !== "tool-result") return null;
  for (const earlier of before) {
    if (
      earlier.kind === "message" &&
      earlier.message.parts.some(
        (part) => part.type === "tool-call" && part.toolCallId === frame.result.toolCallId
      )
    ) {
      return earlier.message.id;
    }
  }
  throw new Error(`the result of ${frame.result.toolCallId} names no call published before it`);
}

function readRows(rows: Locator): Promise<ShownRow[]> {
  return rows.evaluateAll((elements) => {
    const collapse = (text: string) => text.replace(/\s+/g, " ").trim();
    return elements.map((element): ShownRow => {
      const row = element as HTMLElement;
      const id = row.dataset.messageId ?? "";
      const kind = row.dataset.testid ?? "";
      const part = (testid: string) => row.querySelector(`[data-testid="${testid}"]`);
      const parts = (testid: string) => [
        ...row.querySelectorAll<HTMLElement>(`[data-testid="${testid}"]`),
      ];
      if (kind === "agent-message-event") {
        return {
          body: part("agent-event-body")?.textContent ?? null,
          id,
          kind,
          source: part("agent-event-source")?.textContent ?? "",
        };
      }
      if (kind === "agent-message-assistant") {
        const words = [...row.children].filter((child) => !child.hasAttribute("data-testid"));
        return {
          id,
          kind,
          model: part("agent-message-model")?.textContent ?? null,
          reasoning: parts("agent-reasoning").map((reasoning) =>
            collapse(reasoning.querySelector<HTMLElement>(".dispatch-markdown")?.innerText ?? "")
          ),
          tools: parts("agent-tool-call").map((card) => ({
            args: card.querySelector("pre:not([data-testid])")?.textContent ?? null,
            header: collapse(card.querySelector("button")?.innerText ?? ""),
            output:
              card.querySelector(
                '[data-testid="agent-tool-result"], [data-testid="agent-terminal-output"]'
              )?.textContent ?? null,
          })),
          words: collapse(words.map((child) => (child as HTMLElement).innerText).join("\n")),
        };
      }
      return { id, kind, words: collapse(row.innerText) };
    });
  });
}

function rowIds(rows: Locator): Promise<string[]> {
  return rows.evaluateAll((elements) =>
    elements.map((element) => (element as HTMLElement).dataset.messageId ?? "")
  );
}

const CLOSED_FOLDS = 'button[aria-expanded="false"]';

async function openFolds(rows: Locator, what: string, initialCount?: number): Promise<void> {
  const closed = rows.locator(CLOSED_FOLDS);
  let folds =
    initialCount ?? (await settledValue(`${what}: its closed folds`, () => closed.count()));
  for (let presses = 0; folds > 0 && presses < 100; presses += 1) {
    await closed.first().click();
    folds = await closed.count();
  }
}

const softly = expect.configure({ soft: true });

async function expectRow(view: Locator, expected: Expected, when: string): Promise<void> {
  const label = `${when}: ${expected.label}`;
  const row = view.locator(`[data-message-id="${expected.row.id}"]`);
  // A visible match alone can hide a duplicate. Check the whole row locator first.
  const uniqueRow = row
    .page()
    .locator(":root")
    .filter({ hasNot: row.nth(1) })
    .locator(row);
  const visibleRow = uniqueRow.filter({ visible: true });
  const readBeforeOpen = () => {
    const visibleRowAndFolds = visibleRow.or(uniqueRow.locator(CLOSED_FOLDS));
    return visibleRowAndFolds.evaluateAll((elements, id) => {
      const visible = elements.find((element) => element.getAttribute("data-message-id") === id);
      if (visible === undefined) return undefined;
      return { kind: visible.getAttribute("data-testid"), closedFolds: elements.length - 1 };
    }, expected.row.id);
  };
  let beforeOpen = await readBeforeOpen();
  if (beforeOpen === undefined) {
    await expect(row, `${label} is drawn`).toHaveCount(1);
    await expect
      .poll(
        async () => {
          beforeOpen = await readBeforeOpen();
          return beforeOpen !== undefined;
        },
        { intervals: [20, 50, 100, 100, 500], message: `${label}: its row never became visible` }
      )
      .toBe(true);
  }
  if (beforeOpen === undefined) throw new Error(`${label}: no visible row`);
  const matchedKind = beforeOpen.kind === expected.row.kind;
  await openFolds(row, label, matchedKind ? beforeOpen.closedFolds : undefined);
  let firstRead = matchedKind ? await readRows(visibleRow) : [];
  if (firstRead.length !== 1) {
    await expect(row, label).toBeVisible();
    firstRead = [];
  }
  if (matchedKind) {
    await softly
      .poll(
        () => {
          if (firstRead.length === 0) return readRows(row);
          const shown = firstRead;
          firstRead = [];
          return shown;
        },
        { message: label }
      )
      .toEqual([expected.row]);
  } else {
    const [shown] = await settledValue(`${label}: the row`, () => readRows(row));
    softly(shown, label).toEqual(expected.row);
  }
}

const HOST_FRAMES = "CODEX_BROWSER_HOST_FRAMES";

interface HostFrames {
  readonly file: string;
  readonly host: string;
  readonly live: readonly AgentStreamFrame[];
  readonly replay: readonly AgentStreamFrame[];
}

function wireObject(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function conversationFrames(value: unknown): readonly AgentStreamFrame[] | undefined {
  if (!Array.isArray(value)) return undefined;
  let messages = 0;
  for (const frame of value.map(wireObject)) {
    if (typeof frame?.kind !== "string") return undefined;
    if (frame.kind !== "message") continue;
    if (typeof wireObject(frame.message)?.id !== "string") return undefined;
    messages += 1;
  }
  return messages > 0 ? (value as AgentStreamFrame[]) : undefined;
}

function hostFrames(): HostFrames | undefined {
  const file = process.env[HOST_FRAMES];
  if (file === undefined) return undefined;
  const invalid = (why: string) =>
    new Error(`invalid proof: ${HOST_FRAMES} is ${JSON.stringify(file)}, ${why}`);
  if (!isAbsolute(file)) throw invalid("not an absolute path");
  let evidence: Record<string, unknown> | undefined;
  try {
    evidence = wireObject(JSON.parse(readFileSync(file, "utf8")));
  } catch (error) {
    throw invalid(`which cannot be read as JSON: ${String(error)}`);
  }
  const producer = wireObject(evidence?.producer);
  const rollout = wireObject(evidence?.rollout)?.sha256;
  if (typeof producer?.root !== "string" || typeof producer.reader !== "string") {
    throw invalid("which names no host");
  }
  if (typeof rollout !== "string") throw invalid("which names no rollout");
  const committed = createHash("sha256").update(FRAMES_BYTES).digest("hex");
  if (wireObject(evidence?.committedFrames)?.sha256 !== committed) {
    throw invalid(`whose host was held to other committed frames than ${FRAMES_FILE.pathname}`);
  }
  const live = conversationFrames(evidence?.live);
  if (live === undefined) throw invalid("which holds no conversation its host published live");
  const replay = conversationFrames(wireObject(evidence?.replay)?.frames);
  if (replay === undefined) throw invalid("which holds no replay of a conversation");
  return {
    file,
    host: `${producer.root}'s host, its reader ${producer.reader}, of the rollout ${rollout}`,
    live,
    replay,
  };
}

interface AgentTransport {
  readonly events: { readonly data: unknown; readonly event: string }[];
  readonly ends: LiveServerFrame[];
}

function watchAgentTransport(page: Page, sessionId: string): AgentTransport {
  const transport: AgentTransport = { ends: [], events: [] };
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    const subscriptions = new Set<string>();
    socket.on("framesent", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as LiveClientFrame;
      if (
        frame.type === "subscribe" &&
        frame.view.kind === "agent" &&
        frame.view.session_id === sessionId
      ) {
        subscriptions.add(frame.sub);
      }
    });
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as LiveServerFrame;
      if (!("sub" in frame) || frame.sub === undefined || !subscriptions.has(frame.sub)) return;
      if (frame.type === "agent") transport.events.push({ data: frame.data, event: frame.event });
      else if (frame.type === "ended" || frame.type === "error") transport.ends.push(frame);
    });
  });
  return transport;
}

function carried(transport: AgentTransport, event: string, from: number): unknown[] {
  return transport.events.slice(from).flatMap((taken) => {
    if (taken.event !== event) return [];
    if (event !== "frame") return [taken.data];
    const { relayedAt: _relayed, ...published } = taken.data as Record<string, unknown>;
    return [published];
  });
}

function messageIds(frames: readonly AgentStreamFrame[]): string[] {
  const ids = frames.flatMap((frame) => (frame.kind === "message" ? [frame.message.id] : []));
  return [...new Set(ids)].sort();
}

async function settledThread(
  rows: Locator,
  carriedIds: readonly string[],
  when: string
): Promise<ShownRow[]> {
  const drawnIds = async () => (await rowIds(rows)).sort();
  const undrawn = `invalid proof, ${when}: the rows are not one of each message the page took`;
  await expect.poll(drawnIds, { message: undrawn }).toEqual(carriedIds);
  await openFolds(rows, `${when}: the thread`);
  const parsing = `invalid proof, ${when}: a body still waits for its parse`;
  await expect(
    rows.locator("[data-markdown-pending]:not([data-markdown-held])"),
    parsing
  ).toHaveCount(0);
  return settledValue(`${when}: the thread`, () => readRows(rows));
}

function verdictOf(drawn: readonly ShownRow[], expected: Row, others: readonly ShownRow[]): string {
  const [row, ...more] = drawn;
  if (row === undefined) {
    const elsewhere = others.find((other) =>
      isDeepStrictEqual({ ...other, id: expected.id }, expected)
    );
    return elsewhere === undefined ? "absent" : `drawn under another id, ${elsewhere.id}`;
  }
  if (more.length > 0) return `drawn ${drawn.length} times`;
  if (row.kind !== expected.kind) return `drawn as ${row.kind}`;
  return isDeepStrictEqual(row, expected) ? "shown" : "drawn otherwise";
}

async function expectThread(
  shown: readonly ShownRow[],
  all: readonly Expected[],
  when: string,
  facts: Record<string, unknown>
): Promise<void> {
  const ids = all.map((expected) => expected.row.id);
  const others = shown.filter((row) => !ids.includes(row.id));
  const rows = all.map((expected) => {
    const drawn = shown.filter((row) => row.id === expected.row.id);
    softly(drawn, `${when}: ${expected.label}`).toEqual([expected.row]);
    return { label: expected.label, verdict: verdictOf(drawn, expected.row, others) };
  });
  const order = shown.map((row) => row.id);
  softly(order, `${when}: the rows, in order`).toEqual(ids);
  softly(shown, `${when}: every row`).toEqual(all.map((expected) => expected.row));
  const verdicts = {
    ...facts,
    order: isDeepStrictEqual(order, ids) ? "the committed frames'" : "another",
    rows,
    unexpected: order.filter((id) => !ids.includes(id)),
  };
  await test.info().attach(`codex host frames, ${when}`, {
    body: JSON.stringify(verdicts, null, 2),
    contentType: "application/json",
  });
}

async function showHostFrames(
  page: Page,
  view: Locator,
  { host, transport }: { readonly host: HostFrames; readonly transport: AgentTransport },
  sessionId: string,
  replay: (frames: readonly AgentStreamFrame[]) => Record<string, unknown>
): Promise<void> {
  test.info().annotations.push({
    description: `${host.file}: ${host.host}`,
    type: "codex host frames",
  });
  const rows = view.locator("[data-message-id]");
  const all = expectedRows(FRAMES);
  const ended = "invalid proof: Dispatch ended or refused the page's view";

  const live = transport.events.length;
  for (const frame of host.live) await publishAgentStreamFrame(sessionId, { ...frame });
  const frames = () => carried(transport, "frame", live);
  const count = host.live.length;
  const short = `invalid proof, live: the page's live socket carried fewer than ${count} frames`;
  await expect.poll(() => frames().length, { message: short }).toBeGreaterThanOrEqual(count);
  const other = "invalid proof, live: the page's live socket carried other frames than the host's";
  expect(frames(), other).toEqual(host.live);
  expect(transport.ends, ended).toEqual([]);
  const liveIds = messageIds(host.live);
  const drawnLive = await settledThread(rows, liveIds, "live");
  const liveFacts = { frames: host.live.length, host: host.host, messages: liveIds.length };
  await expectThread(drawnLive, all, "live", liveFacts);

  const reloaded = transport.events.length;
  const answer = replay(host.replay);
  await publishAgentStreamFrame(sessionId, answer, "replay");
  await page.reload();
  const replays = () => carried(transport, "replay", reloaded);
  const none = "invalid proof, after a reload: the page's live socket carried no replay";
  await expect.poll(() => replays().length, { message: none }).toBeGreaterThan(0);
  const another = "invalid proof, after a reload: the page's live socket carried another replay";
  for (const taken of replays()) expect(taken, another).toEqual(answer);
  expect(transport.ends, ended).toEqual([]);
  const replayIds = messageIds(host.replay);
  const drawnReplay = await settledThread(rows, replayIds, "after a reload");
  const replayFacts = { frames: host.replay.length, host: host.host, messages: replayIds.length };
  await expectThread(drawnReplay, all, "after a reload", replayFacts);
}

// SLOW(>=2s): every frame of the committed file is published live one at a time and its row
test("a Codex session's live view shows each kind of its conversation under its sender, in the host's order, live and after a reload", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const host = hostFrames();
  const codex: FakeSession = {
    capabilities: [...DELIVERY_CAPABILITIES],
    dir: "/workspaces/codex",
    last_seen: Date.now() - 5_000,
    machine_id: "codex-host",
    roles: [],
    session_id: "01a0e0c1-0000-7000-8000-00000000c0de",
    title: "Codex",
  };
  await setLiveSessions([codex]);
  const replay = (frames: readonly AgentStreamFrame[]) => ({
    frames,
    session_id: codex.session_id,
    v: 1,
  });
  await publishAgentStreamFrame(codex.session_id, replay([]), "replay");

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const hosted = host && { host, transport: watchAgentTransport(page, codex.session_id) };
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${codex.session_id}/live`);
    const view = frontLiveView(page);
    await expect(view.getByTestId("agent-thread-empty")).toBeVisible();
    if (hosted !== undefined) {
      await showHostFrames(page, view, hosted, codex.session_id, replay);
      expect(errors, "invalid proof: uncaught errors on the page").toEqual([]);
      return;
    }
    const rows = view.locator("[data-message-id]");

    for (const [index, frame] of FRAMES.entries()) {
      await publishAgentStreamFrame(codex.session_id, { ...frame });
      const changed = changedRow(frame, FRAMES.slice(0, index));
      if (changed === null) continue;
      const expected = expectedRows(FRAMES.slice(0, index + 1));
      const row = expected.find((candidate) => candidate.row.id === changed);
      if (row === undefined) throw new Error(`frame ${index + 1} changes ${changed}, no row`);
      await expectRow(view, row, `live, frame ${index + 1}`);
      softly(await rowIds(rows), `live, frame ${index + 1}: the rows, in order`).toEqual(
        expected.map((candidate) => candidate.row.id)
      );
    }
    const all = expectedRows(FRAMES);
    softly(await readRows(rows), "live: every row once the last frame is in").toEqual(
      all.map((expected) => expected.row)
    );

    await publishAgentStreamFrame(codex.session_id, replay(FRAMES), "replay");
    await page.reload();
    await expect(rows, "after a reload: every row is drawn").toHaveCount(all.length);
    softly(await rowIds(rows), "after a reload: the rows, in order").toEqual(
      all.map((expected) => expected.row.id)
    );
    for (const expected of all) await expectRow(view, expected, "after a reload");
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the view reconnects within the live socket's spread of up to 2 s, then reads a page.
test("a Codex call that failed while the live socket was down says failed once the view reads the page that fills the gap", async ({
  browser,
}) => {
  const id = crypto.randomUUID();
  await setLiveSessions([
    {
      capabilities: [...DELIVERY_CAPABILITIES],
      dir: "/workspaces/codex",
      last_seen: Date.now() - 5_000,
      machine_id: "codex-host",
      roles: [],
      session_id: id,
      title: "Codex",
    },
  ]);
  const callId = "call_late";
  const call = {
    kind: "message",
    message: {
      at: 1_000,
      id: "turn-call",
      parts: [
        {
          argsText: '{"cmd":"make test"}',
          toolCallId: callId,
          toolName: "exec_command",
          type: "tool-call",
        },
      ],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
    v: 1,
  } satisfies AgentStreamFrame;
  const result = (isError: boolean, seq: number) =>
    ({
      kind: "tool-result",
      result: {
        at: 1_100,
        isError,
        output: "Process exited with code 1",
        toolCallId: callId,
        toolName: "exec_command",
      },
      seq,
      v: 1,
    }) satisfies AgentStreamFrame;
  const said = (index: number, text: string, seq: number) =>
    ({
      kind: "message",
      message: {
        at: 1_000 + index * 100,
        id: `turn-${index}`,
        parts: [{ text, type: "text" }],
        role: "assistant",
        streaming: false,
      },
      seq,
      v: 1,
    }) satisfies AgentStreamFrame;
  const keptText = "The last turn before the socket dropped.";
  const missedText = "A turn written while the socket was down.";
  const laterText = "The first turn of the replay after the reconnect.";
  const kept = said(2, keptText, 3);
  const missed = said(3, missedText, 5);
  const later = said(5, laterText, 6);
  const gapCursor = "before turn 5";
  await publishAgentStreamFrame(
    id,
    { earlier: null, frames: [call, result(false, 2), kept], session_id: id, v: 1 },
    "replay"
  );

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    let holding = false;
    const held = Promise.withResolvers<void>();
    const released = Promise.withResolvers<void>();
    await page.routeWebSocket(isLiveSocketUrl, async (route) => {
      if (holding) {
        held.resolve();
        await released.promise;
      }
      connect(route);
    });
    await page.goto(`/agents/${id}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    const tool = thread.getByTestId("agent-tool-call");
    await expect(thread.getByText(keptText)).toBeVisible();
    await expect(tool.getByText("done", { exact: true })).toBeVisible();

    holding = true;
    await disconnectLiveSockets();
    await held.promise;
    await publishAgentStreamFrame(id, result(true, 4));
    await publishAgentStreamFrame(id, missed);
    await publishAgentStreamFrame(id, later);
    await publishAgentStreamFrame(
      id,
      { earlier: gapCursor, frames: [later], session_id: id, v: 1 },
      "replay"
    );
    await publishAgentStreamHistory(
      id,
      gapCursor,
      [call, result(true, 4), kept, missed].map((frame) => ({ ...frame, seq: 1 }))
    );
    const read = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return (
        url.pathname === `/api/v1/agents/${id}/stream/history` &&
        url.searchParams.get("before") === gapCursor
      );
    });
    holding = false;
    released.resolve();
    expect((await read).status()).toBe(200);
    await expect(thread.getByText(laterText)).toBeVisible();
    await expect(thread.getByText(missedText)).toBeVisible();
    await expect(thread.getByTestId("agent-history-gap")).toHaveCount(0);
    await expect(tool).toHaveCount(1);
    await expect(tool.getByText("failed", { exact: true })).toBeVisible();
    await expect(tool.getByText("done", { exact: true })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a notice is one quiet line that opens to its words, a compaction is a divider whose summary is one press away, and an event with no kind stays a card", async ({
  browser,
}) => {
  const id = crypto.randomUUID();
  await setLiveSessions([
    {
      capabilities: [...DELIVERY_CAPABILITIES],
      dir: "/workspaces/codex",
      last_seen: Date.now() - 5_000,
      machine_id: "codex-host",
      roles: [],
      session_id: id,
      title: "Codex",
    },
  ]);
  const event = (
    seq: number,
    eventId: string,
    eventKind: AgentStreamMessage["eventKind"],
    ...words: string[]
  ) =>
    ({
      kind: "message",
      message: {
        at: 1_000 + seq * 100,
        id: eventId,
        parts: words.map((text) => ({ text, type: "text" as const })),
        role: "user",
        streaming: false,
        ...(eventKind === undefined ? {} : { eventKind }),
      },
      seq,
      v: 1,
    }) satisfies AgentStreamFrame;
  const noticeWords = "The hook ran.\nIts second line.";
  const summary = "What came before.\nThe next step.";
  await publishAgentStreamFrame(
    id,
    {
      earlier: null,
      frames: [
        event(1, "e:notice", "notice", "Codex hook prompt:", noticeWords),
        event(2, "e:cut", "compaction", "Codex compaction:", summary),
        event(3, "e:bare", "compaction", "Codex compaction:"),
        event(4, "e:card", undefined, "Codex agent message from explorer:", "Words of an agent."),
      ],
      session_id: id,
      v: 1,
    },
    "replay"
  );

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/agents/${id}/live`);
    const view = frontLiveView(page);
    const row = (eventId: string) =>
      view.locator(`[data-testid="agent-message-event"][data-message-id="${eventId}"]`);

    const notice = row("e:notice");
    const line = notice.getByRole("button", { name: "Codex hook prompt: The hook ran." });
    await expect(line).toHaveAttribute("aria-expanded", "false");
    await expect(notice.getByTestId("agent-event-body")).toBeHidden();
    await expect(notice.locator('[hidden="until-found"]')).toContainText("Its second line.");
    const height = await notice.evaluate((element) => element.getBoundingClientRect().height);
    expect(height, "a notice is one line").toBeLessThan(48);
    await line.click();
    await expect(line).toHaveAttribute("aria-expanded", "true");
    await expect(notice.getByTestId("agent-event-body")).toContainText("Its second line.");

    const cut = row("e:cut");
    const divider = cut.getByRole("button", { name: "Codex compaction" });
    await expect(divider).toHaveAttribute("aria-expanded", "false");
    await expect(cut.getByTestId("agent-event-body")).toBeHidden();
    await expect(cut.locator('[hidden="until-found"]')).toContainText("What came before.");
    await divider.click();
    await expect(cut.getByTestId("agent-event-body")).toContainText("What came before.");

    const bare = row("e:bare");
    await expect(bare.getByRole("separator", { name: "Codex compaction" })).toBeVisible();
    await expect(bare.getByRole("button")).toHaveCount(0);
    await expect(bare.getByTestId("agent-event-body")).toHaveCount(0);

    const card = row("e:card");
    await expect(card.getByTestId("agent-event-body")).toHaveText("Words of an agent.");
    await expect(card.getByRole("button")).toHaveCount(0);
    expect(await card.getAttribute("data-event-kind")).toBeNull();
  } finally {
    await context.close();
  }
});

test("a failed reply shows the notice line with its runtime's words after its own words, a press opens them whole, and a later reply stands after it", async ({
  browser,
}) => {
  const id = crypto.randomUUID();
  await setLiveSessions([
    {
      capabilities: [...DELIVERY_CAPABILITIES],
      dir: "/workspaces/omp",
      last_seen: Date.now() - 5_000,
      machine_id: "omp-host",
      roles: [],
      session_id: id,
      title: "Oh My Pi",
    },
  ]);
  const reply = (seq: number, text: string, failure?: AgentStreamMessage["failure"]) =>
    ({
      kind: "message",
      message: {
        at: 1_000 + seq * 100,
        id: `a${seq}`,
        parts: [{ text, type: "text" as const }],
        role: "assistant",
        streaming: false,
        ...(failure === undefined ? {} : { failure }),
      },
      seq,
      v: 1,
    }) satisfies AgentStreamFrame;
  const words = "429 Too Many Requests\nRetry after 30 seconds.";
  await publishAgentStreamFrame(
    id,
    {
      earlier: null,
      frames: [
        reply(1, "Reading the relay.", { title: "Oh My Pi reply failed", words }),
        reply(2, "Read it."),
      ],
      session_id: id,
      v: 1,
    },
    "replay"
  );

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/agents/${id}/live`);
    const view = frontLiveView(page);
    const row = (messageId: string) =>
      view.locator(`[data-testid="agent-message-assistant"][data-message-id="${messageId}"]`);

    const failed = row("a1");
    const notice = failed.getByTestId("agent-reply-failure");
    const line = notice.getByRole("button", {
      name: "Oh My Pi reply failed: 429 Too Many Requests",
    });
    await expect(line).toHaveAttribute("aria-expanded", "false");
    await expect(notice.getByTestId("agent-event-body")).toBeHidden();
    const said = await failed.getByText("Reading the relay.").boundingBox();
    const shown = await notice.boundingBox();
    if (said === null || shown === null) throw new Error("the failed reply is not laid out");
    expect(shown.y, "the notice follows the reply's words").toBeGreaterThan(said.y);
    expect(shown.height, "a notice is one line").toBeLessThan(48);
    await line.click();
    await expect(line).toHaveAttribute("aria-expanded", "true");
    await expect(notice.getByTestId("agent-event-body")).toContainText("Retry after 30 seconds.");

    const later = row("a2");
    await expect(later.getByTestId("agent-reply-failure")).toHaveCount(0);
    const after = await later.boundingBox();
    const opened = await notice.boundingBox();
    if (after === null || opened === null) throw new Error("the later reply is not laid out");
    expect(after.y, "the later reply stands after the notice").toBeGreaterThan(opened.y);
  } finally {
    await context.close();
  }
});
