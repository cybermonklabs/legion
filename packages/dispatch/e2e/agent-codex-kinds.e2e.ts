/** A Codex session's conversation in the live view, kind by kind. The frames are the ones the
 *  Codex host publishes for a rollout that holds one entry of each kind it reads
 *  (`packages/claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json`, which
 *  `packages/claude-envoy/tests/codex-conversation-kinds.test.ts` holds the host to), and every
 *  row the page must draw is read off those frames rather than written out here.
 *  `CODEX_BROWSER_HOST_FRAMES` names instead the evidence a run of that test wrote of what its
 *  host published (`CODEX_KIND_FRAME_EVIDENCE`), such as a merge base's host, and the row then
 *  hands the page those frames, still holding it to the committed file's rows (`hostFrames`).
 *  @stack real the row streams a session's frames to an open live view one at a time over the
 *  relay, then answers the view's replay with the same frames after a reload */
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { isAbsolute } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamPart,
  type AgentStreamToolResult,
  DELIVERY_CAPABILITIES,
} from "@legion/contracts";
import type { LiveClientFrame, LiveServerFrame } from "../web/src/api/types";

import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { isLiveSocket } from "./live-socket-watch";
import { frontLiveView } from "./live-views";
import { settledState, settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const FRAMES_FILE = new URL(
  "../../claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json",
  import.meta.url
);
/** The committed file's bytes, read once: the row parses them, and hashes the same bytes where it
 *  holds a host's evidence to them. */
const FRAMES_BYTES = readFileSync(FRAMES_FILE);
const FRAMES: readonly AgentStreamFrame[] = JSON.parse(FRAMES_BYTES.toString("utf8"));

/** A runtime event's id starts with this: `AGENT_STREAM_EVENT_ID_PREFIX` in
 *  `packages/contracts/src/agent-stream.ts`. Spelled out rather than imported, since the case's
 *  negative control runs this file in a checkout of main, whose contracts lack the constant. */
const EVENT_ID_PREFIX = "e:";

/** What a tool call's card says, word for word: `ToolCall` in
 *  `web/src/features/agent-view/AgentThread.tsx`. */
const TOOL_DONE = "done";
const TOOL_RUNNING = "running…";
const TOOL_FAILED = "failed";
const NO_ARGUMENTS = "(no arguments)";

/** A tool call's card, opened: its header (the tool's name and how the call stands), the
 *  arguments it shows, and the output of the result that names the call. */
interface ToolCard {
  readonly args: string | null;
  readonly header: string;
  readonly output: string | null;
}

/** A row of the thread, by the component that draws it (its `data-testid`). An event shows its
 *  source heading and its body as written, so both are read exactly. A person's turn and the
 *  model's render as Markdown, so their words are read as a reader sees them, each run of white
 *  space as one space. */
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

/** A row the page draws: one of `Row`'s kinds, or a row of any other kind, read for its words. */
type ShownRow = Row | { readonly id: string; readonly kind: string; readonly words: string };

/** A row the frames call for, and the name a failure gives it: its id and what sent it. */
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
  const failed = result?.isError === true ? [TOOL_FAILED] : [];
  const outcome = result === undefined ? TOOL_RUNNING : TOOL_DONE;
  return {
    args: call.argsText === "" ? NO_ARGUMENTS : call.argsText,
    header: [call.toolName, ...failed, outcome].join(" "),
    output: result === undefined || result.output === "" ? null : result.output,
  };
}

/** The row one message must draw as: the model's turn for an assistant message; for a user
 *  message, a runtime event (an `e:` id) under the source heading its first text part carries,
 *  with its later text parts as the body, or else a person's turn. A turn tagged with the
 *  Dispatch message it delivered is a person's turn too: this row stores no Dispatch message, and
 *  cannot, since the host's tags name messages this Dispatch never made, so the page has nothing
 *  to attribute the turn to and draws the streamed turn as it is. Its label names the tag. */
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
        source: heading.text,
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

/** The rows the thread must hold once `frames` are in, in order: one per message, where its
 *  first frame put it and as its last frame says, each tool call with the result naming it. */
function expectedRows(frames: readonly AgentStreamFrame[]): Expected[] {
  const messages = new Map<string, AgentStreamMessage>();
  const results = new Map<string, AgentStreamToolResult>();
  for (const frame of frames) {
    if (frame.kind === "message") messages.set(frame.message.id, frame.message);
    if (frame.kind === "tool-result") results.set(frame.result.toolCallId, frame.result);
  }
  return [...messages.values()].map((message) => expectedOf(message, results));
}

/** The id of the row `frame` changes: its message, or the turn holding the call its result
 *  names. A frame that changes no row (the session's settings) has none. */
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

/** What each of `rows` shows, read as `ShownRow`s. */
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
        // The turn's text parts are the row's children that are none of its marked parts.
        const words = [...row.children].filter((child) => !child.hasAttribute("data-testid"));
        return {
          id,
          kind,
          model: part("agent-message-model")?.textContent ?? null,
          // The words alone, without the reasoning's fold control.
          reasoning: parts("agent-reasoning").map((reasoning) =>
            collapse(reasoning.querySelector<HTMLElement>(".dispatch-markdown")?.innerText ?? "")
          ),
          tools: parts("agent-tool-call").map((card) => ({
            args: card.querySelector("pre:not([data-testid])")?.textContent ?? null,
            header: collapse(card.querySelector("button")?.innerText ?? ""),
            output: card.querySelector('[data-testid="agent-tool-result"]')?.textContent ?? null,
          })),
          words: collapse(words.map((child) => (child as HTMLElement).innerText).join("\n")),
        };
      }
      return { id, kind, words: collapse(row.innerText) };
    });
  });
}

/** The id of each of `rows`, in the order the page draws them. */
function rowIds(rows: Locator): Promise<string[]> {
  return rows.evaluateAll((elements) =>
    elements.map((element) => (element as HTMLElement).dataset.messageId ?? "")
  );
}

/** Opens what the rows in `rows` fold away, as a reader does: an event's body past its preview
 *  and each tool call's arguments and result. Called once the rows are drawn, since a row draws
 *  its controls in the render that draws it, and counted once two reads agree. `what` names the
 *  rows, for the failure. */
async function openFolds(rows: Locator, what: string): Promise<void> {
  const closed = rows.locator('button[aria-expanded="false"]');
  const folds = await settledValue(`${what}: its closed folds`, () => closed.count());
  for (let left = folds; left > 0; left -= 1) await closed.first().click();
}

const softly = expect.configure({ soft: true });

/** The row `expected` names, in the live view `view`, is drawn as the frames say. Each row is its
 *  own soft failure, so a page that draws several kinds wrongly names each one. */
async function expectRow(view: Locator, expected: Expected, when: string): Promise<void> {
  const label = `${when}: ${expected.label}`;
  const row = view.locator(`[data-message-id="${expected.row.id}"]`);
  await expect(row, `${label} is drawn`).toHaveCount(1);
  await openFolds(row, label);
  // A row of its own kind is read until it is drawn as the frames say, since a later frame, such
  // as a tool call's result, redraws it. A row of another kind never becomes one, so it is read
  // once two reads agree rather than for the whole wait.
  const own = view.locator(
    `[data-message-id="${expected.row.id}"][data-testid="${expected.row.kind}"]`
  );
  const drawn = await settledState(`${label}: its kind`, [
    ["its own kind", own],
    ["another kind", row],
  ]);
  if (drawn === "its own kind") {
    await softly.poll(() => readRows(row), { message: label }).toEqual([expected.row]);
  } else {
    const [shown] = await settledValue(`${label}: the row`, () => readRows(row));
    softly(shown, label).toEqual(expected.row);
  }
}

/** The variable that names the evidence a run of the host test wrote of what its host published
 *  for the committed rollout (`CODEX_KIND_FRAME_EVIDENCE` in
 *  `packages/claude-envoy/tests/codex-conversation-kinds.test.ts`). */
const HOST_FRAMES = "CODEX_BROWSER_HOST_FRAMES";

/** What a Codex host published for the committed rollout, as its run's evidence holds it: the
 *  frames it published live, in order, and those of the replay it answered after a restart, each
 *  as the host sent it, and which host that was. */
interface HostFrames {
  readonly file: string;
  readonly host: string;
  readonly live: readonly AgentStreamFrame[];
  readonly replay: readonly AgentStreamFrame[];
}

/** `value` as a JSON object, or undefined where it is none. */
function wireObject(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

/** `value` as frames where it is a list of frames, each of a kind and, for a message, of a
 *  message with an id, that holds a message at all; undefined for anything else. */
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

/** The evidence `CODEX_BROWSER_HOST_FRAMES` names, or undefined where it names none. Evidence
 *  that does not read, that names no host or no rollout, that holds no conversation live or in
 *  its replay, or whose host was held to other committed frames than the ones this row expects
 *  is no proof of what that host publishes, so the row refuses it before it starts. */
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

/** What the page's live sockets carried for its view of one session, in the order it came: each
 *  `agent` event by its name and its data, and each end or refusal of that view. */
interface AgentTransport {
  readonly events: { readonly data: unknown; readonly event: string }[];
  readonly ends: LiveServerFrame[];
}

/** Records what the page's live sockets carry for its view of `sessionId` from here on, which a
 *  row calls before the page opens one: a subscription is the session's by the subscribe frame
 *  the page sent for it. */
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

/** The data of each `event` the page's live sockets carried for its view from entry `from` of
 *  `transport` on, as the session published it: Dispatch stamps each frame of output with the
 *  time it relayed it (`relayedAt`), which this takes off again. */
function carried(transport: AgentTransport, event: string, from: number): unknown[] {
  return transport.events.slice(from).flatMap((taken) => {
    if (taken.event !== event) return [];
    if (event !== "frame") return [taken.data];
    const { relayedAt: _relayed, ...published } = taken.data as Record<string, unknown>;
    return [published];
  });
}

/** The id of each message `frames` carry, once each and sorted: what a page that took them draws
 *  a row of, whatever that row shows. */
function messageIds(frames: readonly AgentStreamFrame[]): string[] {
  const ids = frames.flatMap((frame) => (frame.kind === "message" ? [frame.message.id] : []));
  return [...new Set(ids)].sort();
}

/** What the thread `rows` show once the page has drawn what its live socket carried: one row of
 *  each of `carriedIds`, the messages the transport carried, and of no other, every fold open, no
 *  body still waiting for the parse worker, and two reads a poll apart agreeing. A body whose
 *  parse the view holds until its turn comes near the reader (`data-markdown-held`) already
 *  shows its words, so it is no wait. The ids are what the page took, never what it should show:
 *  a page that draws no row of a message it took, two rows of one, or a row of one no frame
 *  carried, leaves in doubt what it took, which is no proof and ends the row. */
async function settledThread(
  rows: Locator,
  carriedIds: readonly string[],
  when: string
): Promise<ShownRow[]> {
  // Every row's id as drawn, so a message drawn twice is two ids against its one.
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

/** How the page drew the row of the committed frames `expected`, of which it drew `drawn`:
 *  `shown` where it drew the row once as the frames say, and otherwise what it drew. A row it
 *  drew under no id the committed frames hold (`others`) that is otherwise the expected row is
 *  named as drawn under that id, since an older host can key the same row its own way; that
 *  verdict is only a report, and the row's soft check still fails. */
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

/** Holds `shown`, the thread as the page drew it once it settled, to `all`, the rows of the
 *  committed frames: each row is a soft failure of its own, so every row the host never sent
 *  fails by its own name beside every other, and then their order and the whole thread do. Each
 *  row's verdict, beside `facts` of what the transport carried, is attached to the report as
 *  `codex host frames, <when>`. */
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

/** The row on a host's own frames, `host`, rather than the committed file's: it publishes the
 *  frames the host published live, one at a time, then answers the reloaded view's replay with
 *  the frames of the host's own replay, each exactly as the host sent it, and holds the page to
 *  the committed file's rows both times. Before it reads a row, it shows that the page's live
 *  socket carried those frames and that replay unchanged and nothing that ended the view, and
 *  that the page drew what it took: a run that shows less is no proof, and fails saying so. */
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
// read as it lands, then the whole file is replayed into a reloaded page and read again.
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
  // A host's own frames are proved by what the page's live socket carries, so the socket is
  // watched before the page opens it.
  const hosted = host && { host, transport: watchAgentTransport(page, codex.session_id) };
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  try {
    await page.goto(`/agents/${codex.session_id}/live`);
    const view = frontLiveView(page);
    // The empty replay has reached the view, so the view is subscribed and a live frame reaches it.
    await expect(view.getByTestId("agent-thread-empty")).toBeVisible();
    if (hosted !== undefined) {
      await showHostFrames(page, view, hosted, codex.session_id, replay);
      expect(errors, "invalid proof: uncaught errors on the page").toEqual([]);
      return;
    }
    // The thread's rows, in the order the page draws them.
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

    // A reload asks the session for its replay, which now holds the same frames.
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
