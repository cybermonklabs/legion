/** A Codex session's conversation in the live view, kind by kind. The frames are the ones the
 *  Codex host publishes for a rollout that holds one entry of each kind it reads
 *  (`packages/claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json`, which
 *  `packages/claude-envoy/tests/codex-conversation-kinds.test.ts` holds the host to). What each
 *  case expects is written here, never read off the frames it hands the page: the first, every
 *  row those frames call for (`ROWS`); the second, a call with no title named by its tool and a
 *  turn tagged with a stored message under that message's author.
 *  `CODEX_BROWSER_HOST_FRAMES` names instead the evidence a run of that test wrote of what its
 *  host published (`CODEX_KIND_FRAME_EVIDENCE`), such as a merge base's host, and the first case
 *  then hands the page those frames, still holding it to the same rows (`hostFrames`).
 *  @stack real the first case streams a session's frames to an open live view one at a time over
 *  the relay, then answers the view's replay with the same frames after a reload; the second
 *  stores a message from another person and answers the view's replay with frames that name it */
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { isAbsolute } from "node:path";
import { isDeepStrictEqual } from "node:util";
import { type AgentStreamFrame, DELIVERY_CAPABILITIES } from "@legion/contracts";
import type { LiveClientFrame, LiveServerFrame } from "../web/src/api/types";

import { type FakeSession, setLiveSessions } from "./agents";
import { createAgentMessage, publishAgentStreamFrame } from "./api";
import { bringNear } from "./held-turns";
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

/** A call's run time, which its header ends with once the call ended (`formatDuration` in
 *  `web/src/features/agent-view/parts/duration.ts`, whose own test reads its values). A row below
 *  writes it as this mark, and a header is read with a time of that shape in its place, so the
 *  case holds no copy of the function. */
const RUN_TIME = "<run time>";
const RUN_TIME_SHAPE = / (?:\d+ms|\d+(?:\.\d)?s|\d+m \d{2}s|\d+h \d{2}m)$/;

/** A tool call, opened: its header (what kind of call it is, its title, its status in words and,
 *  once it ended, how long it ran), the raw arguments its toggle shows, the output of the result
 *  that names the call where its result box draws it, and what an execute call printed, which its
 *  terminal draws instead. */
interface ToolCard {
  readonly args: string | null;
  readonly header: string;
  readonly output: string | null;
  readonly printed: string | null;
}

/** A row of the thread, by the component that draws it (its `data-testid`). An event shows its
 *  source heading and its body as written, so both are read exactly. A person's turn and the
 *  model's render as Markdown, so their words are read as a reader sees them, each run of white
 *  space as one space. */
type Row =
  | {
      readonly body: string | null;
      /** How the row draws the event (`data-event-kind`): a notice, or a compaction's divider. */
      readonly eventKind: string | null;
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

/** A row the page must draw, and the name a failure gives it: its id and what sent it. */
interface Expected {
  readonly label: string;
  readonly row: Row;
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
async function readRows(rows: Locator): Promise<ShownRow[]> {
  const shown = await rows.evaluateAll((elements) => {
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
          eventKind: row.dataset.eventKind ?? null,
          id,
          kind,
          source: part("agent-event-source")?.textContent ?? "",
        };
      }
      if (kind === "agent-message-assistant") {
        // The turn's text parts are its parts (`data-turn-part`) whose content is none of its
        // marked parts and holds none of its calls: a call of a kind that runs together with
        // others sits in its run's box, which is marked only while it holds more than one.
        const words = [...row.querySelectorAll(":scope > [data-turn-part]")].filter(
          (part) =>
            ![...part.children].some((child) => child.hasAttribute("data-testid")) &&
            part.querySelector('[data-testid="agent-tool-call"]') === null
        );
        return {
          id,
          kind,
          model: part("agent-message-model")?.textContent ?? null,
          // The words alone, without the reasoning's fold control.
          reasoning: parts("agent-reasoning").map((reasoning) =>
            collapse(reasoning.querySelector<HTMLElement>(".dispatch-markdown")?.innerText ?? "")
          ),
          tools: parts("agent-tool-call").map((card) => ({
            args: card.querySelector('[data-slot="tool-fallback-args"] pre')?.textContent ?? null,
            // The kind is the header Row's own words, and the call's title and status its line.
            header: collapse(
              [':scope [data-row-part="words"]', ":scope > p"]
                .map(
                  (part) =>
                    card
                      .querySelector('[data-testid="agent-tool-header"]')
                      ?.querySelector<HTMLElement>(part)?.innerText ?? ""
                )
                .join(" ")
            ),
            output: card.querySelector('[data-testid="agent-tool-result"]')?.textContent ?? null,
            printed: card.querySelector('[data-testid="agent-terminal"] pre')?.textContent ?? null,
          })),
          words: collapse(words.map((child) => (child as HTMLElement).innerText).join("\n")),
        };
      }
      return { id, kind, words: collapse(row.innerText) };
    });
  });
  return shown.map((row) =>
    "tools" in row
      ? {
          ...row,
          tools: row.tools.map((tool) => ({
            ...tool,
            header: tool.header.replace(RUN_TIME_SHAPE, ` ${RUN_TIME}`),
          })),
        }
      : row
  );
}

/** The id of each of `rows`, in the order the page draws them. */
function rowIds(rows: Locator): Promise<string[]> {
  return rows.evaluateAll((elements) =>
    elements.map((element) => (element as HTMLElement).dataset.messageId ?? "")
  );
}

/** The most folds one inside another that a row holds: a run of calls, a call, and its raw
 *  arguments or its terminal's lines past the first twenty. */
const FOLD_DEPTH = 3;

/** Opens what the rows in `rows` fold away, as a reader does: an event's body past its preview, a
 *  compaction's summary, each run of calls and each call, and what an opened call folds in turn,
 *  its raw arguments and its terminal's lines. Called once the rows are drawn, since a row draws
 *  its controls in the render that draws it. Each pass presses the folds closed once two reads
 *  agree on how many there are, and the next pass presses those an opened fold drew. `what` names
 *  the rows, for the failure. */
async function openFolds(rows: Locator, what: string): Promise<void> {
  const closed = rows.locator('button[aria-expanded="false"]');
  for (let pass = 0; ; pass += 1) {
    const folds = await settledValue(`${what}: its closed folds`, () => closed.count());
    if (folds === 0) return;
    if (pass === FOLD_DEPTH) {
      throw new Error(`${what}: ${folds} folds are still closed after ${pass} passes`);
    }
    for (let left = folds; left > 0; left -= 1) await closed.first().click();
  }
}

const softly = expect.configure({ soft: true });

/** What each of `rows` shows, in the order the page draws them, each read once it is near the
 *  reader (`bringNear`); by its place, so a message drawn twice is read twice. */
async function readEachNear(rows: Locator, when: string): Promise<ShownRow[]> {
  const shown: ShownRow[] = [];
  for (const [index, id] of (await rowIds(rows)).entries()) {
    const row = rows.nth(index);
    await bringNear(row, `${when}: ${id}`);
    shown.push(...(await readRows(row)));
  }
  return shown;
}

/** The row `expected` names, in the live view `view`, is drawn as `expected` writes it. Each row
 *  is its own soft failure, so a page that draws several kinds wrongly names each one. */
async function expectRow(view: Locator, expected: Expected, when: string): Promise<void> {
  const label = `${when}: ${expected.label}`;
  const row = view.locator(`[data-message-id="${expected.row.id}"]`);
  await expect(row, `${label} is drawn`).toHaveCount(1);
  await bringNear(row, label);
  await openFolds(row, label);
  // A row of its own kind is read until it is drawn as expected, since a later frame, such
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
 *  each of `carriedIds`, the messages the transport carried, and of no other, each read near the
 *  reader with every fold open, no body still waiting for the parse worker, and two reads of it a
 *  poll apart agreeing. A turn far from the reader stands in its held form and a reasoning part
 *  far from them in its held block, each owing its full form and its formatting only once near,
 *  so each row is brought near before it is read (`bringNear`), and one still held or still owing
 *  a parse there is no proof. The ids are what the page took, never what it should show: a page
 *  that draws no row of a message it took, two rows of one, or a row of one no frame carried,
 *  leaves in doubt what it took, which is no proof and ends the row. */
async function settledThread(
  rows: Locator,
  carriedIds: readonly string[],
  when: string
): Promise<ShownRow[]> {
  // Every row's id as drawn, so a message drawn twice is two ids against its one.
  const drawnIds = async () => (await rowIds(rows)).sort();
  const undrawn = `invalid proof, ${when}: the rows are not one of each message the page took`;
  await expect.poll(drawnIds, { message: undrawn }).toEqual(carriedIds);
  const shown: ShownRow[] = [];
  for (const [index, id] of (await rowIds(rows)).entries()) {
    const row = rows.nth(index);
    await bringNear(row, `invalid proof, ${when}: ${id}`);
    await openFolds(row, `${when}: ${id}`);
    const parsing = `invalid proof, ${when}: ${id}: a body still waits for its parse`;
    await expect(row.locator("[data-markdown-pending]"), parsing).toHaveCount(0);
    shown.push(...(await settledValue(`${when}: ${id}`, () => readRows(row))));
  }
  return shown;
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
 *  `ROWS` both times. Before it reads a row, it shows that the page's live socket carried those
 *  frames and that replay unchanged and nothing that ended the view, and that the page drew what
 *  it took: a run that shows less is no proof, and fails saying so. */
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
  await expectThread(drawnLive, ROWS, "live", liveFacts);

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
  await expectThread(drawnReplay, ROWS, "after a reload", replayFacts);
}

/** A runtime event's row: the source heading it is drawn under, its body as written, and how the
 *  row draws it. */
function event(
  id: string,
  source: string,
  body: string | null,
  eventKind: "notice" | "compaction" = "notice"
): Expected {
  return {
    label: `${id} (an event from ${source})`,
    row: { body, eventKind, id, kind: "agent-message-event", source },
  };
}

/** A person's row, on the viewer's side: a turn typed at the session, or one it took of the
 *  Dispatch message `via`, which this row never stores, so no other sender is drawn for it. */
function person(id: string, words: string, via?: string): Expected {
  return {
    label: `${id} (a person${via === undefined ? "" : `, through Dispatch message ${via}`})`,
    row: { id, kind: "agent-message-user", words },
  };
}

/** The model's turn: its words, the model its host named, its reasoning and its calls. */
function turn(
  id: string,
  fields: {
    readonly model?: string;
    readonly reasoning?: readonly string[];
    readonly tools?: readonly ToolCard[];
    readonly words?: string;
  }
): Expected {
  return {
    label: `${id} (the model)`,
    row: {
      id,
      kind: "agent-message-assistant",
      model: fields.model ?? null,
      reasoning: fields.reasoning ?? [],
      tools: fields.tools ?? [],
      words: fields.words ?? "",
    },
  };
}

/** Every row the committed frames call for once all of them are in, in their order, as a reader
 *  must see it: each event under its source heading, each person's turn on the person's side, a
 *  turn tagged with a Dispatch message this row never stores among them, and each call headed by
 *  its kind's word, its title or its tool's name, its status and, once it ended, its run time.
 *  Written out rather than read off the frames, so a host that loses a call's name or gives a
 *  row another sender fails the row. */
const ROWS: readonly Expected[] = [
  event(
    "e:msg_01a1d759-e45d-7e00-b915-a27f84684ee4:0",
    "Codex instructions:",
    "<skills_instructions>\n## Skills\nA skill is a set of local instructions to follow that is stored in a `SKILL.md` file. Below is the list of skills that can be used. Each entry includes a name, description, and a short path that can be expanded into an absolute path using the skill roots table.\n### Sk…"
  ),
  event(
    "e:msg_01a1d759-e45d-7e00-b915-a27f84684ee4:1",
    "Codex instructions:",
    "<permissions instructions>\nFilesystem sandboxing defines which files can be read or written. `sandbox_mode` is `danger-full-access`: No filesystem sandboxing - all commands are permitted. Network access is enabled.\nApproval policy is currently never. Do not provide the `sandbox_permissions` for any …"
  ),
  event(
    "e:msg_01a1d759-e45d-7e00-b915-a27f84684ee4:2",
    "Codex instructions:",
    "<collaboration_mode># Collaboration Mode: Default\n\nYou are now in Default mode. Any previous instructions for other modes (e.g. Plan mode) are no longer active.\n\nYour active mode changes only when new developer instructions with a different `<collaboration_mode>...</collaboration_mode>` change it; u…"
  ),
  event(
    "e:msg_01a1d759-e45d-7e00-b915-a2868e26c863",
    "Codex environment:",
    '<environment_context>\n  <cwd>[local path]</cwd>\n  <shell>bash</shell>\n  <current_date>2026-11-13</current_date>\n  <timezone>Etc/UTC</timezone>\n  <filesystem><workspace_roots><root>[local path]</root><root>[local path]</root></workspace_roots><permission_profile type="disabled"><file_system type="unrestricted" /></permission_profile></fil…'
  ),
  event(
    "e:msg_01a1d759-e4cc-7ae2-a401-0be28b98a243",
    "senders not recorded: a hook, a person, another session, Dispatch or a notice:",
    "PROBE CONTEXT FROM HOOK"
  ),
  event(
    "e:session-start",
    "Codex hook:",
    "This Codex session reaches Dispatch through the `dispatch` tool of the `envoy` MCP server, not a shell command: Codex puts no plugin command on the shell's PATH, and its sandbox keeps shell commands off the network. Wherever a skill shows `dispatch <command> <flags>`, call the `dispatch` tool with `args` set to the words after `dispatch`, as a list, and `stdin` set to what the command would read on standard input (a here-document's text). It runs the same command, as this session, and answers with what the command prints and its exit code.\n\nDispatch authored-ask summary:\nThere are no unanswered asks for this session.\nScope: active open asks you authored on open issues and project documents."
  ),
  person("01a1d759-e543-7e92-aa9f-558cabe49b7b", "2"),
  event(
    "e:msg_01a1d759-e548-7ce2-a13e-af962b7523f8",
    "senders not recorded: a hook, a person, another session, Dispatch or a notice:",
    "PROBE UPS INJECT\n"
  ),
  turn("msg_18", { model: "openai/standin-model", words: "ECHO: 2" }),
  event("e:apps", "Codex instructions:", "Apps can read [local path] and [local path]."),
  event("e:plugins", "Codex instructions:", "Use the installed plugins."),
  event("e:plugins-usage", "Codex instructions:", "Plugin usage instructions."),
  event("e:environments", "Codex instructions:", "Environment tools are available."),
  event(
    "e:skills-catalog",
    "Codex instructions:",
    "<skills_instructions>Available skills</skills_instructions>"
  ),
  event("e:orchestrator-skills", "Codex instructions:", "Orchestrator skills are available."),
  event("e:model-switch:0", "Codex instructions changed:", null),
  event(
    "e:model-switch:1",
    "Codex instructions:",
    "<permissions instructions>\nApproval policy is currently on-request.\n</permissions instructions>"
  ),
  event(
    "e:model-switch:2",
    "Codex instructions:",
    "<collaboration_mode># Collaboration Mode: Plan\n\nYou are now in Plan mode.</collaboration_mode>"
  ),
  event(
    "e:personality:0",
    "Codex instructions:",
    "<skills_instructions>\n## Skills\nA skill is a set of local instructions to follow.\n</skills_instructions>"
  ),
  event(
    "e:personality:1",
    "Codex instructions:",
    "<permissions instructions>\nApproval policy is currently never.\n</permissions instructions>"
  ),
  event("e:personality:2", "Codex instructions changed:", null),
  event("e:multi-mode", "Codex instructions:", "Work in multi-agent mode."),
  event("e:multi-role", "Codex instructions:", "You are the explorer."),
  event("e:multi-hint", "Codex instructions:", "Ask a subagent for independent research."),
  event("e:budget-window", "Codex instructions:", "Context window: 258400 tokens."),
  event("e:budget-guidance", "Codex instructions:", "Keep relevant context."),
  event("e:budget-reminder", "Codex instructions:", "Token budget reminder."),
  event("e:auto-fallback", "Codex instructions:", "Summarize the context before continuing."),
  event("e:current-time", "Codex instructions:", "Current time: 2026-11-13T23:59:16Z."),
  event("e:rollout-budget", "Codex instructions:", "Rollout budget remaining: 10000."),
  event("e:realtime-start", "Codex instructions:", "Start realtime conversation."),
  event("e:realtime-custom", "Codex instructions:", "Custom realtime instructions."),
  event("e:realtime-end", "Codex instructions:", "End realtime conversation."),
  event("e:guardian-policy", "Codex instructions:", "Review risky actions."),
  event("e:guardian-node-policy", "Codex instructions:", "Node REPL review policy."),
  event("e:guardian-action", "Codex instructions:", "This action was approved."),
  event("e:guardian-followup", "Codex instructions:", "Review the follow-up action."),
  event("e:approved-prefix", "Codex instructions:", "Approved command prefix saved."),
  event("e:network-rule", "Codex instructions:", "Network proxy rule saved."),
  event("e:resize", "Codex instructions:", "Input image was resized."),
  event("e:persistent", "Codex instructions:", "Persistent mode instructions."),
  event("e:managed", "Codex instructions:", "Managed developer instructions."),
  event("e:generic", "Codex instructions:", "Generic developer instructions."),
  event(
    "e:external-developer",
    "Codex instructions:",
    "<client>Client developer context.</client>"
  ),
  event("e:deferred-tools", "Codex instructions:", "Deferred tool namespaces are available."),
  event(
    "e:agents-md",
    "Codex AGENTS.md instructions:",
    "# AGENTS.md instructions for [local path]\n\n<INSTRUCTIONS>\nFollow the project guide.\n</INSTRUCTIONS>"
  ),
  event(
    "e:idle-envoy",
    "Envoy message from peer-session:",
    "Idle Envoy words\n\nnote: sender note\n\nbody_note: body note"
  ),
  event(
    "e:hook-prompt",
    "Codex hook prompt:",
    '<hook_prompt hook_run_id="hook-run-1">Retry with tests in [local path].</hook_prompt>'
  ),
  event(
    "e:shell-command",
    "Codex shell command:",
    "<user_shell_command>\n<command>\npwd\n</command>\n<result>\nExit code: 0\nDuration: 0.0001 seconds\nOutput:\n[local path]\n</result>\n</user_shell_command>"
  ),
  event(
    "e:interrupted",
    "Codex turn interrupted:",
    "<turn_aborted>\nThe user interrupted the previous turn.\n</turn_aborted>"
  ),
  event(
    "e:subagent",
    "Codex agent message:",
    '<subagent_notification>\n{"agent_path":"explorer","status":{"completed":"Found the file"}}\n</subagent_notification>'
  ),
  event(
    "e:skill",
    "Codex context:",
    "<skill>\n<name>testing</name>\n<path>[local path]/skills/testing/SKILL.md</path>\nRun focused tests.\n</skill>"
  ),
  event("e:external-user", "Codex context:", "<external_client>Client context.</external_client>"),
  event(
    "e:internal-context",
    "Codex context:",
    '<codex_internal_context source="goal">\nKeep the goal in view.\n</codex_internal_context>'
  ),
  event(
    "e:recommendations",
    "Codex context:",
    "<recommended_plugins>\nUse the project plugin.\n</recommended_plugins>"
  ),
  event("e:codex-line-65", "Codex compaction:", null, "compaction"),
  event(
    "e:realtime-delegation",
    "sender not recorded: a realtime delegation or an app-server input:",
    "<realtime_delegation>\n  <input>Answer the delegated realtime question about [local path].</input>\n  <transcript_delta>user: What changed in [local path]?</transcript_delta>\n</realtime_delegation>"
  ),
  event(
    "e:inter-agent-fragment",
    "Codex agent message from /root/explorer:",
    "Message Type: MESSAGE\nTask name: /root\nSender: /root/explorer\nPayload:\nFound [local path]."
  ),
  event(
    "e:inter-agent-completion",
    "Codex agent message from /root/explorer:",
    "Message Type: FINAL_ANSWER\nTask name: /root\nSender: /root/explorer\nPayload:\nResearch complete."
  ),
  turn("context-remaining", {
    tools: [
      {
        args: "{}",
        header: "Tool get_context_remaining completed <run time>",
        output: "You have 10000 tokens left in this context window.",
        printed: null,
      },
    ],
  }),
  event(
    "e:communication",
    "Codex agent message from explorer:",
    "Inter-agent words about [local path]."
  ),
  event("e:agent-message", "Codex agent message from tester:", "Agent message about [local path]."),
  event(
    "e:dispatch-environment",
    "Codex environment:",
    '<environment_context>\n  <cwd>[local path]</cwd>\n  <shell>bash</shell>\n  <current_date>2026-11-13</current_date>\n  <timezone>Etc/UTC</timezone>\n  <filesystem><workspace_roots><root>[local path]</root><root>[local path]</root></workspace_roots><permission_profile type="disabled"><file_system type="unrestricted" /></permission_profile></filesystem>\n</environment_context>'
  ),
  person("idle-dispatch", "Idle Dispatch words", "dispatch-idle"),
  turn("fc_20", {
    tools: [
      {
        args: '{\n  "cmd": "echo step"\n}',
        header: "Run echo step completed <run time>",
        output: null,
        printed: "step",
      },
    ],
  }),
  person(
    "inbox-wrapper:0",
    "Mid-turn Dispatch words A person wrote to you from Dispatch (message quoted): Not an item boundary envoy: is a word here The sentence envoy: is not a card.",
    "dispatch-hook"
  ),
  event(
    "e:inbox-wrapper:1",
    "Envoy message from dispatch:",
    "envoy:\n  from: dispatch\n  dispatch:\n    type: issue.updated\n    payload:\n      issue_key: EXAMPLE-1\n      body: Mid-turn card about /work/new-project"
  ),
  turn("custom", {
    tools: [
      {
        args: '"*** Begin Patch\\n*** End Patch"',
        header: "Edit apply_patch completed <run time>",
        output: "No files changed.",
        printed: null,
      },
    ],
  }),
  turn("local-shell", {
    tools: [
      {
        args: '{\n  "type": "exec",\n  "command": [\n    "/bin/sh",\n    "-lc",\n    "printf shell"\n  ],\n  "timeout_ms": 1000,\n  "working_directory": "/work/new-project",\n  "env": {},\n  "user": null\n}',
        header: "Run printf shell completed <run time>",
        output: null,
        printed: "shell",
      },
    ],
  }),
  turn("tool-search", {
    tools: [
      {
        args: '{\n  "execution": "client",\n  "arguments": {\n    "query": "find the project tool"\n  }\n}',
        header: "Search find the project tool completed <run time>",
        output:
          '{"status":"completed","execution":"client","tools":[{"type":"function","name":"project_lookup","description":"Look up a project.","parameters":{"type":"object","properties":{}}}]}',
        printed: null,
      },
    ],
  }),
  turn("web-search", {
    tools: [
      {
        args: '{\n  "type": "search",\n  "query": "Codex rollout format"\n}',
        header: "Fetch Codex rollout format completed <run time>",
        output: "completed",
        printed: null,
      },
    ],
  }),
  turn("image-generation", {
    tools: [
      {
        args: '{\n  "revised_prompt": "A tiny blue square"\n}',
        header: "Tool A tiny blue square completed <run time>",
        output: "[image]",
        printed: null,
      },
    ],
  }),
  turn("reasoning-summary", { reasoning: ["Check the result before replying."] }),
  event(
    "e:codex-line-95",
    "Codex compaction:",
    "Compacted the work in [local path] and [local path].",
    "compaction"
  ),
  event("e:compaction", "Codex compaction:", null, "compaction"),
  event("e:context-compaction", "Codex compaction:", null, "compaction"),
  event(
    "e:codex-2026-11-13T23:59:18.872Z-9f2cc0104ab3cd95",
    "Codex configuration update:",
    "Reasoning effort: high"
  ),
  turn("final", { model: "openai/standin-model", words: "Finished the three turns." }),
  event(
    "e:user-bundle:0",
    "Codex AGENTS.md instructions:",
    "# AGENTS.md instructions for [local path]\n\n<INSTRUCTIONS>\nRun the focused tests before you finish.\n</INSTRUCTIONS>"
  ),
  event(
    "e:user-bundle:1",
    "Codex environment:",
    '<environment_context>\n  <cwd>[local path]</cwd>\n  <shell>bash</shell>\n  <current_date>2026-11-13</current_date>\n  <timezone>Etc/UTC</timezone>\n  <filesystem><workspace_roots><root>[local path]</root><root>[local path]</root></workspace_roots><permission_profile type="disabled"><file_system type="unrestricted" /></permission_profile></filesystem>\n</environment_context>'
  ),
  event(
    "e:image-error-input:1",
    "Codex context:",
    "image content omitted because remote image URLs are not supported"
  ),
  person("image-error", "Describe this picture."),
  event(
    "e:audio-error-input:1",
    "Codex context:",
    "audio content omitted because its format is not supported; use wav, mp3, m4a, webm, or ogg"
  ),
  person("audio-error", "Transcribe this recording."),
  event(
    "e:local-image-unread-input:1",
    "Codex context:",
    "Codex could not read the local image at `[local path]`: No such file or directory (os error 2)"
  ),
  person("local-image-unread", "What is in this picture?"),
  event(
    "e:local-audio-unread-input:1",
    "Codex context:",
    "Codex could not read the local audio at `[local path]`: No such file or directory (os error 2)"
  ),
  person("local-audio-unread", "Transcribe this voice note."),
  event(
    "e:local-audio-format-input:1",
    "Codex context:",
    "Codex cannot attach audio at `[local path]`: unsupported audio format; use wav, mp3, m4a, webm, or ogg."
  ),
  person("local-audio-format", "Transcribe this FLAC recording."),
  person(
    "01a28853-92c9-7170-a813-77e4ccba9404",
    "Write a to-do list of three items with your plan tool: read a.txt, count its letters, report. Mark each item as you go. Then start one subagent with your subagent tool and ask it to print the date with a shell command; wait for it. Reply DONE."
  ),
  turn("fc_0eac7406cc65c6c4016b24f29c588c87d290af681cce8c422d", {
    tools: [
      {
        args: '{\n  "objective": "To-do: 1. read a.txt; 2. count its letters; 3. report the result."\n}',
        header:
          "Tool To-do: 1. read a.txt; 2. count its letters; 3. report the result. completed <run time>",
        output:
          '{"goal":{"threadId":"01a1d759-d095-7453-9f17-07e18e58c9be","objective":"To-do: 1. read a.txt; 2. count its letters; 3. report the result.","status":"active","tokensUsed":0,"timeUsedSeconds":0,"createdAt":1794614362,"updatedAt":1794614362},"remainingTokens":null,"completionBudgetReport":null}',
        printed: null,
      },
    ],
  }),
  event(
    "e:fco_01a28853-b463-7010-8651-6be8fe1bbeea",
    "Codex goal:",
    "To-do: 1. read a.txt; 2. count its letters; 3. report the result."
  ),
  turn("fc_0eac7406cc65c6c4016b24f29eebfc87d29ad06e466c7678fe", {
    tools: [
      {
        args: '{\n  "cmd": "sed -n \'1,200p\' a.txt",\n  "workdir": "/work/new-project",\n  "yield_time_ms": 10000,\n  "max_output_tokens": 20000\n}',
        header: "Run sed -n '1,200p' a.txt completed <run time>",
        output: null,
        printed: "alpha",
      },
    ],
  }),
  turn("fc_0eac7406cc65c6c4016b24f29eec0c87d2aa9fc3cae28774cf", {
    tools: [
      {
        args: '{\n  "message": "Run a shell command to print the current date, then report the command output briefly. Do not edit files.",\n  "fork_context": false\n}',
        // A call that started one subagent is drawn as that subagent's row, with no header.
        header: "",
        output: '{"agent_id":"01a28853-bd72-7e81-abef-00f93d2243c0","nickname":"Aquinas"}',
        printed: null,
      },
    ],
  }),
  turn("fc_0eac7406cc65c6c4016b24f2a1629c87d2bb21cdf9b7193ae0", {
    tools: [
      {
        args: '{\n  "targets": [\n    "01a28853-bd72-7e81-abef-00f93d2243c0"\n  ],\n  "timeout_ms": 120000\n}',
        header: "Subagent wait_agent completed <run time>",
        output:
          '{"status":{"01a28853-bd72-7e81-abef-00f93d2243c0":{"completed":"`date` output:\\n\\n```text\\nFri Dec 18 08:45:20 UTC 2026\\n```"}},"timed_out":false}',
        printed: null,
      },
    ],
  }),
  turn("fc_09817813a7b9076c016b24f235884487d0a98243d4b7cd43a2", {
    tools: [
      {
        args: '{\n  "target": "01a28853-bd72-7e81-abef-00f93d2243c0"\n}',
        header: "Subagent 01a28853-bd72-7e81-abef-00f93d2243c0 completed <run time>",
        output:
          '{"previous_status":{"completed":"`date` output:\\n\\n```text\\nFri Dec 18 08:45:20 UTC 2026\\n```"}}',
        printed: null,
      },
    ],
  }),
  turn("ctc_02e116ec3b49f5cb016b160f8e778c87d2b55c1f8df931e278", {
    tools: [
      {
        args: '"text(await tools.exec_command({cmd:\\"printf \'tool-%s-0.171.0\' 42\\"}))\\n"',
        header: "Tool exec completed <run time>",
        output:
          'Script completed\nWall time 0.1 seconds\nOutput:\n\n{"chunk_id":"061626","wall_time_seconds":0.000021742,"exit_code":0,"original_token_count":4,"output":"tool-42-0.171.0"}',
        printed: null,
      },
    ],
  }),
  turn("exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034", {
    tools: [
      {
        args: '{\n  "command": "printf \'tool-%s-0.171.0\' 42",\n  "cwd": "/work"\n}',
        header: "Run printf 'tool-%s-0.171.0' 42 completed <run time>",
        output: null,
        printed: "tool-42-0.171.0",
      },
    ],
  }),
  turn("fc_pinned_ask", {
    tools: [
      {
        args: '{\n  "questions": [\n    {\n      "id": "report_format",\n      "header": "Report",\n      "question": "How should I report the letter count?",\n      "options": [\n        {\n          "label": "One line (Recommended)",\n          "description": "Reply with the count alone."\n        },\n        {\n          "label": "Table",\n          "description": "Show each letter and its count."\n        }\n      ]\n    }\n  ]\n}',
        header:
          "Question from the agent How should I report the letter count? completed <run time>",
        output: '{"answers":{"report_format":{"answers":["One line (Recommended)"]}}}',
        printed: null,
      },
    ],
  }),
  turn("fc_pinned_view", {
    tools: [
      {
        args: '{\n  "path": "/work/new-project/dot.png"\n}',
        header: "Read /work/new-project/dot.png completed <run time>",
        output: null,
        printed: null,
      },
    ],
  }),
  turn("ctc_02795eeaf0b47d42016b2510de582c87d0954c8ad8d4e2df0e", {
    tools: [
      {
        args: '"*** Begin Patch\\n*** Update File: a.txt\\n@@\\n-alpha\\n+beta\\n*** End Patch\\n"',
        header: "Edit a.txt completed <run time>",
        output: null,
        printed: null,
      },
    ],
  }),
  turn("msg_pinned_done", { model: "openai/standin-model", words: "DONE" }),
  event(
    "e:msg_01a2895a-97e1-71f1-a7a1-9da9781523ce",
    "A person's Codex goal:",
    'User set the goal: "Count the letters of a.txt"\nUser set goal status: "active".'
  ),
  event(
    "e:at_01a24e2c-9594-7013-a50a-6b05cc69879e",
    "Codex tools:",
    "Added tools: exec, wait, request_user_input, request_user_input_async, send_message_to_user_async, sleep, followup_task, interrupt_agent, list_agents, send_message, spawn_agent, wait_agent."
  ),
  event(
    "e:msg_01a2895a-9b79-7303-b57a-cd71fce346f5",
    "Codex model:",
    "The current model is gpt-5.6-terra."
  ),
  event(
    "e:msg_01a2895a-9e36-7be3-893f-66c487b0a36f",
    "Codex instructions changed:",
    "The current model is gpt-5.6-luna."
  ),
  event(
    "e:msg_01a2895a-9988-7e03-bf0e-d586466b2586",
    "A person's Codex goal:",
    "User set the goal: [objective omitted; exceeds the evidence limit]."
  ),
  event(
    "e:msg_01a2895a-9abd-7800-a8ec-fc9769d5a506",
    "A person's Codex goal:",
    "User cleared the goal."
  ),
  event(
    "e:compaction-summary",
    "Codex compaction:",
    "Summary of the work so far: a.txt was read and its letters counted; the report is next.",
    "compaction"
  ),
  event(
    "e:world-state-0171:0",
    "Codex instructions:",
    "<model_catalog>gpt-6.2-astra: the default model.</model_catalog>"
  ),
  event(
    "e:world-state-0171:1",
    "Codex instructions:",
    "<tool_updates>Added tools: wait_agent.</tool_updates>"
  ),
  event(
    "e:world-state-0171:2",
    "Codex instructions:",
    "<removed_tools>Removed tools: list_agents.</removed_tools>"
  ),
  event(
    "e:world-state-0171:3",
    "Codex instructions:",
    "<command_sessions>No command sessions are open.</command_sessions>"
  ),
  event("e:world-state-0171:4", "Codex instructions:", "Keep answers within the content policy."),
  event(
    "e:world-state-0171:5",
    "Codex instructions:",
    "<side_conversation>Answer side questions briefly.</side_conversation>"
  ),
];

// SLOW(>=2s): every frame of the committed file is published live one at a time, each row drawn
// in its place as it lands and every row read once the last is in, then the whole file is
// replayed into a reloaded page and read again.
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
    const published = new Set<string>();
    for (const [index, frame] of FRAMES.entries()) {
      await publishAgentStreamFrame(codex.session_id, { ...frame });
      const changed = changedRow(frame, FRAMES.slice(0, index));
      if (changed === null) continue;
      published.add(changed);
      const when = `live, frame ${index + 1}`;
      const row = view.locator(`[data-message-id="${changed}"]`);
      await expect(row, `${when}: ${changed} is drawn`).toHaveCount(1);
      softly(await rowIds(rows), `${when}: the rows, in order`).toEqual(
        ROWS.flatMap((expected) => (published.has(expected.row.id) ? [expected.row.id] : []))
      );
    }
    for (const expected of ROWS) await expectRow(view, expected, "live, every frame in");
    softly(
      await readEachNear(rows, "live, every frame in"),
      "live: every row once the last frame is in"
    ).toEqual(ROWS.map((expected) => expected.row));

    // A reload asks the session for its replay, which now holds the same frames.
    await publishAgentStreamFrame(codex.session_id, replay(FRAMES), "replay");
    await page.reload();
    await expect(rows, "after a reload: every row is drawn").toHaveCount(ROWS.length);
    softly(await rowIds(rows), "after a reload: the rows, in order").toEqual(
      ROWS.map((expected) => expected.row.id)
    );
    for (const expected of ROWS) await expectRow(view, expected, "after a reload");
    expect(errors, "uncaught errors on the page").toEqual([]);
  } finally {
    await context.close();
  }
});

/** The committed frame of `id`'s message, from the host's frames this file reads: its last. */
function committedMessage(id: string): Extract<AgentStreamFrame, { kind: "message" }> {
  const frame = [...FRAMES]
    .reverse()
    .find((each) => each.kind === "message" && each.message.id === id);
  if (frame?.kind !== "message") throw new Error(`the committed frames hold no message ${id}`);
  return frame;
}

/** The committed frame of the result of the call `toolCallId`: its last. */
function committedResult(toolCallId: string): Extract<AgentStreamFrame, { kind: "tool-result" }> {
  const frame = [...FRAMES]
    .reverse()
    .find((each) => each.kind === "tool-result" && each.result.toolCallId === toolCallId);
  if (frame?.kind !== "tool-result") throw new Error(`no committed result of ${toolCallId}`);
  return frame;
}

// What this row expects is written here, not read off the frames it hands the page: a call whose
// frame carries no title, as an older publisher's does, is named by its tool after its kind's word,
// and a turn the session took of a Dispatch message bob wrote stands under bob as its sender.
// SLOW(>=2s): a message stored and delivered through the API, then a page load that reads the
// stored thread and draws the replay.
test("a Codex call with no title shows its tool's name, and a Codex turn tagged with a stored message shows that message's author", async ({
  browser,
}) => {
  const codex: FakeSession = {
    capabilities: [...DELIVERY_CAPABILITIES],
    dir: "/workspaces/codex",
    last_seen: Date.now() - 5_000,
    machine_id: "codex-host",
    roles: [],
    session_id: "01a0e0c1-0000-7000-8000-00000000c0df",
    title: "Codex",
  };
  await setLiveSessions([codex]);
  const words = "Idle Dispatch words";
  const stored = await createAgentMessage(
    codex.session_id,
    { body: words, delivery: "steer" },
    { login: "bob" }
  );
  const asked = committedMessage("context-remaining");
  const untitled: AgentStreamFrame = {
    ...asked,
    message: {
      ...asked.message,
      parts: asked.message.parts.map((part) => {
        if (part.type !== "tool-call" || part.toolCallId !== "context-remaining-call") return part;
        const { title: _title, ...older } = part;
        return older;
      }),
    },
  };
  const tagged = committedMessage("idle-dispatch");
  const frames: AgentStreamFrame[] = [
    untitled,
    committedResult("context-remaining-call"),
    { ...tagged, message: { ...tagged.message, dispatchMessageId: stored.id } },
  ];
  await publishAgentStreamFrame(
    codex.session_id,
    { frames, session_id: codex.session_id, v: 1 },
    "replay"
  );

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${codex.session_id}/live`);
    const view = frontLiveView(page);
    const header = view
      .locator('[data-tool-call-id="context-remaining-call"]')
      .getByTestId("agent-tool-header");
    await expect(header.locator('[data-row-part="words"]')).toHaveText("Tool");
    await expect(header.locator(":scope > p > .truncate")).toHaveText("get_context_remaining");

    const row = view.locator(`[data-message-id="dispatch:${stored.id}"]`);
    await expect(row).toHaveAttribute("data-testid", "agent-message-other");
    await expect(row.getByTestId("agent-event-source")).toContainText("bob");
    await expect(row).toContainText(words);
    await expect(view.getByText(words, { exact: true })).toHaveCount(1);
  } finally {
    await context.close();
  }
});
