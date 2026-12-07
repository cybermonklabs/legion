import {
  DISPATCH_WRITING_BOXES,
  type DispatchWriting,
  type DispatchWritingBox,
  type DispatchWritingBoxRow,
  dispatchWritingBox,
} from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";

import type { MessageDeliveryMode } from "../web/src/api/types";
import { BOX_PICKER_LINES, CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { REF_PICKER_WORDS } from "../web/src/features/refs/ref-picker";
import { type FakeSession, getBusEvents, getSentMessages, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getComment,
  listSessionAnswers,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { expectNoneOf } from "./none-of";
import {
  expectPickerArrowWalk,
  highlightedRow,
  openRefPicker,
  pickerRows,
  refPicker,
} from "./ref-picker";
import { sessionIds } from "./session-ids";

/**
 * The one world every writing box is driven over, and the checks each box is held to
 * (the check that every box has the picker).
 *
 * The claim is about the box, not about the surface that draws it: whichever box a person
 * writes in, the same three doors open over the same rows in the same order, the same words
 * stand where the list has none, and a pick lands at the caret and leaves the words around it.
 * One `test()` per covered box, driven from `DISPATCH_WRITING_BOXES`, so a box the list gains
 * with no row of its own, and a row for a box the list no longer holds, are both visible.
 *
 * A box whose write delivers is held to its delivery as well (the check that delivery is
 * unchanged): the party picked in it reaches the write, and the fake Envoy listener
 * takes one frame per distinct session mentioned, carrying the whole body of the write once the
 * box's own send control is pressed (`expectDeliveryClaim`). An answer's delivery is the outbox's
 * alone, so its test checks the copies the fake listener read off its stack's bus instead
 * (`BUS_WRITES`, `expectBusSend`) and runs in the one project whose stack has a bus (`BUS_BOXES`).
 *
 * The rows the picker finds are the world's own, and the query that finds them (`QUERY`) is a
 * word no party, person or component holds: so every box lists the same rows behind each door
 * whatever it knows about an issue, a project or the kinds it offers. A person on no issue is
 * found in every box as well, on a query of their own (`expectOffIssuePerson`).
 */

/** The word the world's three findable nodes hold, and nothing else does. */
export const QUERY = "zephyr";

/** A query nothing answers, which is how each box says it has no rows. */
export const NO_MATCH = "zzqqxx";

export const SCROLL_QUERY = "@release coordinator";
export const SCROLL_ROWS = 30;

/** The person who has signed in and is on no issue, whom the picker lists in every box. `bob` is
 *  one of the two logins the database reset re-creates. */
export const OFF_ISSUE_PERSON = "bob";

/** The paragraph the margin's boxes are anchored to, and the line a document pick is typed on. */
export const ANCHOR = "The anchor paragraph sits here.";

/** The title of the host, the issue every box that writes on an issue writes on. */
const HOST_TITLE = "Where a person writes";

/** The session the picker lists, which also writes on the host so its Agents row is in the open
 *  list rather than behind the quiet fold. It holds no role, so the picker draws no Roles row
 *  and the three rows below are the whole list. */
export const SESSION: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/zephyr",
  machine_id: "box-zephyr",
  roles: [],
  session_id: sessionIds.planner,
  title: "Zephyr bot",
};

/** What a pick of `SESSION` writes into a box: the link that names the session. */
export const SESSION_MENTION = `[@${SESSION.title}](dispatch://agent/${SESSION.session_id})`;

/** The agent writes of this world, which are never the reader's own. */
const AGENT = { actor: { id: SESSION.session_id, kind: "session" as const }, as: "agent" as const };

/** The person the issue's own people hold: they write on the host, which is what puts them
 *  among its people. A stored login is an email (`model.CanonicalLogin`). */
const ISSUE_PERSON = "dana@example.test";

export interface BoxWorld {
  /** CORE-1, where every box that writes on an issue writes. */
  readonly host: string;
  /** The host's spec, whose anchor paragraph the margin's boxes hang from. */
  readonly spec: string;
  /** CORE-2, the issue the picker finds, which owns the document it finds. */
  readonly target: string;
  /** The reader's own comment thread, which the session has answered: the Inbox's Reply row,
   *  and the card the Conversation draws a reply box under. */
  readonly comment: string;
  /** The reader's own message thread on the host, answered the same way. */
  readonly message: string;
  /** The message addressed to the session, which its Agents row shows and answers. */
  readonly targeted: string;
  /** The comment anchored to the spec's anchor paragraph, which is the margin's own thread.
   *  The reader wrote it, so the margin offers them its Edit. */
  readonly anchored: string;
  /** The session's open ask on the host, whose card the Inbox draws and whose thread the
   *  Conversation's ask turn opens. */
  readonly ask: string;
}

/** What a caller adds to the shared world: another asker or more live sessions. */
export type BoxWorldOptions = {
  readonly askedBy?: string;
  readonly extraSessions?: readonly FakeSession[];
};

/**
 * The world: the host every box writes on, the three nodes the one query finds (an issue, its
 * document and the live session), the person the host's people hold, and the comment and
 * message the reply boxes answer.
 *
 * `askedBy` is the session whose open ask the world holds, `SESSION` unless a caller names
 * another: a box whose answer goes by the bus (`BUS_BOXES`) is driven over an ask some other
 * session asked, so the copy of the answer `SESSION` gets is the one the answer's text names it
 * for, never the one the ask's follower route sends its asker. That other session is in no
 * listener's list and holds no word the query finds, so every box lists the same rows.
 */
export async function seedWritingBoxes(options: BoxWorldOptions = {}): Promise<BoxWorld> {
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({
    project: "CORE",
    spec: `${ANCHOR}\n`,
    title: HOST_TITLE,
  });
  const target = await createIssue({ project: "CORE", title: "Zephyr rollout" });
  const document = await createIssueArtifact(
    target.key,
    { content: "# Zephyr\n\nThe zephyr plan.\n", name: "zephyr.md" },
    AGENT
  );
  expect(document.artifact.slug).toBe("zephyr-md");
  await setLiveSessions([
    SESSION,
    ...Array.from({ length: SCROLL_ROWS }, (_, index) => ({
      session_id: `release-coordinator-${index}`,
      title: `Release coordinator ${String(index).padStart(2, "0")}`,
    })),
    ...(options.extraSessions ?? []),
  ]);
  // The session's own post on the host: it puts its Agents row in the open list, and it names
  // nothing the query finds.
  await createComment(host.key, { body: "Looking at it." }, AGENT);
  // The person of the host, who is on no other issue.
  await createComment(host.key, { body: "A person writes here." }, { login: ISSUE_PERSON });
  // The reader's own threads, which the session has answered since: that is what the Inbox
  // lists as a Reply row, and the card the Conversation draws a reply box under.
  const comment = await createComment(host.key, { body: "A thread to answer." });
  await createComment(host.key, { body: "The session answers.", reply_to: comment.id }, AGENT);
  const message = await createMessage(host.key, { body: "A message to answer." });
  await createMessage(
    host.key,
    { body: "The session answers it.", in_reply_to: message.id },
    AGENT
  );
  // The message addressed to the session, which its Agents row shows and offers a Reply under.
  const targeted = await createMessage(host.key, {
    body: "Can this ship?",
    delivery: "btw",
    target: `session:${SESSION.session_id}`,
  });
  // The margin's own thread, anchored to the spec's one paragraph and written by the reader,
  // so the card offers them both Reply and Edit.
  const anchored = await createComment(host.key, {
    anchor: { artifact: "spec", quote: ANCHOR },
    body: "A margin thread to answer.",
  });
  expect(anchored.anchor?.quote).toBe(ANCHOR);
  // The session's open ask: the Inbox draws its card, and the Conversation its thread.
  const ask = await createAsk(
    host.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which way does it go?" },
    options.askedBy === undefined
      ? AGENT
      : { actor: { id: options.askedBy, kind: "session" }, as: "agent" }
  );
  return {
    anchored: anchored.id,
    ask: ask.id,
    comment: comment.id,
    host: host.key,
    message: message.id,
    spec: host.primary_artifact_id,
    target: target.key,
    targeted: targeted.id,
  };
}

/** CORE's architecture, which the Not architectural box's own page needs: the fake GitHub
 *  serves the model and the source sync reads it in, as `e2e/architecture.e2e.ts` makes one.
 *  Its one component holds no word the picker's query finds. */
export async function seedArchitecture(): Promise<void> {
  const repo = "legion/writing-boxes-arch";
  await seedFakeGithub({
    [repo]: {
      contents: "read",
      files: { "web.md": "---\ntitle: Web\n---\nThe **SPA**.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo });
  const source = await syncArchitectureSource("CORE", repo);
  expect(source.last_error).toBeNull();
}

/** The rows every box lists for `QUERY`, in match order within each trigger. */
export const DOOR_ROWS: Record<"[[" | "@" | "#", readonly string[]> = {
  "[[": ["Documents: zephyr.md", "Issues: Zephyr rollout", `Agents: ${SESSION.title}`],
  "@": [`Agents: ${SESSION.title}`],
  "#": ["Issues: Zephyr rollout"],
};

/** The rows the document body's `[[` door may add after `DOOR_ROWS["[["]`, in this order: the body
 *  saves the trigger as it is typed, so the slower search made once the typing pauses also finds
 *  the host's own issue and its spec, which rank after the rows the query names. */
export const HOST_ROWS: readonly string[] = [`Issues: ${HOST_TITLE}`, "Documents: spec.md"];

/** The covered rows of one box, in the list's own order. */
export function rowsOfBox(box: DispatchWritingBox): DispatchWritingBoxRow[] {
  return DISPATCH_WRITING_BOXES.filter((row) => row.box === box && row.covered);
}

/** Every covered box id the list holds, which is the set this suite must have one `test()` for. */
export function coveredBoxes(): DispatchWritingBox[] {
  return [...new Set(DISPATCH_WRITING_BOXES.filter((row) => row.covered).map((row) => row.box))];
}

/** The writes whose delivery leaves by the outbox and by nothing else, so only a stack with a bus
 *  delivers them: an answer, which goes to each agent its text names on that agent's own subject
 *  (`addAnswerParties`, packages/envoy/internal/dispatch/outbox/publisher.go), where a comment's
 *  mention is a send through the listener that `expectSend` reads. A box that makes one is
 *  driven where its stack has a bus (`BUS_BOXES`), and its send is held to the frames the fake
 *  listener read off that bus (`expectBusSend`). */
const BUS_WRITES: readonly DispatchWriting[] = ["ask-answer"];

/** The covered boxes one of whose writes is a `BUS_WRITES` write: the ask card's box, today. Each
 *  one's test runs in `chromium-bus` (e2e/answer-parties.bus.e2e.ts), with the driver every other
 *  box's test runs with (e2e/writing-drivers.ts), and `e2e/writing-surfaces.e2e.ts` leaves it out,
 *  since on a stack with no bus its write's delivery reaches nobody and its row could only fail.
 *  Read from the list, so a box the list gives such a write moves with it. */
export const BUS_BOXES: readonly DispatchWritingBox[] = coveredBoxes().filter((box) =>
  rowsOfBox(box).some((row) => BUS_WRITES.includes(row.write))
);

/** The words a box says in place of the picker's and the field's own, where its page holds it to
 *  words of its own (decision 527): the issue page's box describes its field by what its keys do
 *  (`description`), reads the list of who its comment is delivered to by the page's name for it
 *  and each party in it by its name, never its address (`targets`), and says the page's own line
 *  where the picker has no rows (`empty`). Each is read from the page's lists. Every other box
 *  says `session:<id>` and `REF_PICKER_WORDS.empty`. */
interface OwnWords {
  readonly description: string;
  readonly empty: string;
  readonly targets: string;
}

const OWN_WORDS: Partial<Record<DispatchWritingBox, OwnWords>> = {
  "issue-page-composer": {
    description: CONTROL_LABELS.composer_keys,
    empty: BOX_PICKER_LINES.empty,
    targets: CONTROL_LABELS.composer_mentioned,
  },
};

/** The words of the box `field` is in, where its page holds it to words of its own
 *  (`OWN_WORDS`): a field inside the element that box's rows reach it by. */
async function ownWordsOf(field: Locator): Promise<OwnWords | undefined> {
  for (const [box, own] of Object.entries(OWN_WORDS)) {
    const reach = rowsOfBox(box as DispatchWritingBox)[0]?.reach;
    if (own === undefined || reach === undefined) continue;
    // Which box holds the field was fixed when the field was drawn, and no later frame changes it.
    if (await field.evaluate((node, selector) => node.closest(selector) !== null, reach)) {
      return own;
    }
  }
  return undefined;
}

/** The description of a box its page holds to words of its own (`OWN_WORDS`): the line the box
 *  points `aria-describedby` at says what the box's keys do. */
export async function expectDescription(
  page: Page,
  field: Locator,
  box: DispatchWritingBox,
  write: DispatchWriting
): Promise<void> {
  const own = OWN_WORDS[box];
  if (own === undefined) return;
  const ownIds = ((await field.getAttribute("aria-describedby")) ?? "")
    .split(/\s+/)
    .filter((id) => id !== "");
  expect(ownIds, `${box}: the box names no line under it`).not.toEqual([]);
  const ownLines = page.locator(ownIds.map((id) => `[id="${id}"]`).join(","));
  await expect(
    ownLines.filter({ hasText: own.description }),
    `${box} writing ${write}: its description`
  ).toHaveText([own.description]);
}

/** The three doors over the same rows, each in its own order, and the words the box shows when
 *  the query answers nothing. */
async function expectDoors(field: Locator): Promise<void> {
  await keyboardOnly(field);
  await openRefPicker(field, SCROLL_QUERY);
  await expectPickerArrowWalk(field, SCROLL_ROWS);
  for (const door of ["[[", "@", "#"] as const) {
    await field.fill("");
    const list = await openRefPicker(field, `${door}${QUERY}`);
    await expect
      .poll(() => pickerRows(list), { message: `the ${door} door's rows` })
      .toEqual(DOOR_ROWS[door]);
  }
  await field.fill("");
  const empty = await openRefPicker(field, `[[${NO_MATCH}`);
  const own = await ownWordsOf(field);
  if (own !== undefined) {
    await expect(empty.getByTestId("ref-picker-empty")).toHaveText(own.empty);
    await field.fill("");
    return;
  }
  await expect(empty.getByTestId("ref-picker-empty")).toHaveText(REF_PICKER_WORDS.empty);
  await field.fill("");
}

/** Every box finds a person who has signed in and is on no issue (`OFF_ISSUE_PERSON`), whether
 *  it writes on an issue, on a project or on neither. */
export async function expectOffIssuePerson(field: Locator): Promise<void> {
  const list = await openRefPicker(field, `@${OFF_ISSUE_PERSON}`);
  await expect(
    list.locator('[data-ref-kind="person"]').filter({ hasText: OFF_ISSUE_PERSON })
  ).toBeVisible();
  await field.fill("");
}

/** Takes the pointer off the list before a keyboard pick. The list is drawn under the caret,
 *  so a pointer left where the reader last clicked can come to rest over a row, and a row the
 *  pointer is over is the highlighted one (`RefPickerList`'s `onMouseEnter`) - which is a
 *  reader's own doing and no part of what these rows are about. */
export async function keyboardOnly(field: Locator): Promise<void> {
  await field.page().mouse.move(0, 0);
}

/** A pick lands where the reader is typing: the trigger it replaces and nothing else, with the
 *  words after the caret left where they were. Enter takes the row, in every box. */
async function expectCaretPick(field: Locator, world: BoxWorld): Promise<void> {
  await keyboardOnly(field);
  await field.fill(" then deploy");
  await field.press("Home");
  await field.pressSequentially(`Ship after #${QUERY}`);
  const list = refPicker(field.page());
  await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["#"]);
  await expect(highlightedRow(list)).toContainText(world.target);
  await field.press("Enter");
  await expect(field).toHaveValue(`Ship after dispatch://${world.target} then deploy`);
  await field.fill("");
}

/** The words a delivering box's draft holds after the party picked in it, so the frame its send
 *  makes is read against the whole body the box held, not the mention alone. */
const DELIVERED_WORDS = " can you take a look?";

/** Presses a box's own send control: the button the box draws, which its driver names. */
export type SendBox = () => Promise<void>;

/** Recipients the box adds to the comment's mentions, and the mode its control shows. */
export interface CommentRecipients {
  readonly sessionIds: readonly string[];
  readonly mode: MessageDeliveryMode;
}

/** The mode a plain write delivers in to the world's session: Send, since the session
 *  advertises it (`delivery.ts`'s `plainDelivery`, and the server's own default for a write that
 *  names none, `comment_create.go`). */
const PLAIN_MODE = "steer";

/** What the fake listener took, read as the three facts a delivery claim is about: who it went
 *  to, the body it carried, and the mode its frame names (`delivery.mode` of the payload the
 *  comment's delivery wrote, `comment_delivery.go`). */
async function framesSince(
  before: number
): Promise<{ message: unknown; mode: unknown; target_session: unknown }[]> {
  return (await getSentMessages()).slice(before).map((sent) => {
    const payload = typeof sent.payload === "string" ? JSON.parse(sent.payload) : undefined;
    return {
      message: sent.message,
      mode: payload?.delivery?.mode,
      target_session: sent.target_session,
    };
  });
}

/** The rows of the list the running test's driver has held: a row whose write delivers once its
 *  send made its expected frames (`expectSend`), every other row once its box was seen to tell nobody
 *  (`expectDeliveryClaim`) or, for a box that draws no party list, once its driver read what its
 *  write does (`heldRow`). Each box's test compares them with that box's covered rows of the list
 *  once its driver is done, so a row the list gains that no driver holds fails, and so does a
 *  delivering row whose driver never sends it. The set is the worker's, so each test starts it
 *  afresh (`startHolding`). */
const held = new Set<string>();

/** Empties the record of held rows, for a test about to drive a box. */
export function startHolding(): void {
  held.clear();
}

/** The rows held since `startHolding`, as `<box>/<write>`, sorted. */
export function heldRows(): string[] {
  return [...held].sort();
}

/** Holds a row of a box that draws no party list, whose driver reads what its write does itself:
 *  the document body, whose pick is read in the document's stored text. A row whose write
 *  delivers is held only by the frame its send makes, so this refuses one. */
export function heldRow(box: DispatchWritingBox, write: DispatchWriting): void {
  if (dispatchWritingBox(box, write).delivers) {
    throw new Error(`${box} writing ${write} delivers, so only the frame its send makes holds it`);
  }
  held.add(`${box}/${write}`);
}

/** The comment a frame of the fake listener's delivers, from the `delivery.comment_id` of its
 *  payload (`comment_delivery.go`). */
function commentOfFrame(sent: Record<string, unknown> | undefined): string {
  const payload = typeof sent?.payload === "string" ? JSON.parse(sent.payload) : undefined;
  const id = payload?.delivery?.comment_id;
  if (typeof id !== "string") throw new Error(`a frame names no comment: ${JSON.stringify(sent)}`);
  return id;
}

/** Sends a delivering box's write and holds its frame for the picked session to `body` and
 *  `PLAIN_MODE`. If the box adds recipients, each distinct session instead gets the stored
 *  comment's body and the mode shown by the composer. The frames are read again once the
 *  deliveries settle as `sent`, so a duplicate that lands after the first poll fails too. */
export async function expectSend(
  box: DispatchWritingBox,
  write: DispatchWriting,
  body: string,
  send: SendBox,
  recipients?: CommentRecipients
): Promise<void> {
  const one = [{ message: body, mode: PLAIN_MODE, target_session: SESSION.session_id }];
  const message = `${box} writing ${write}: the frames its send made`;
  const before = (await getSentMessages()).length;
  await send();
  if (recipients !== undefined) {
    const sessions = [...new Set([SESSION.session_id, ...recipients.sessionIds])];
    const bySession = (a: { target_session: unknown }, b: { target_session: unknown }) =>
      String(a.target_session).localeCompare(String(b.target_session));
    await expect
      .poll(async () => (await getSentMessages()).length, { message })
      .toBeGreaterThan(before);
    const comment = commentOfFrame((await getSentMessages())[before]);
    const stored = (await getComment(comment)).comment;
    expect(stored.body).toContain(body);
    const expected = sessions
      .map((session) => ({
        message: stored.body,
        mode: recipients.mode,
        target_session: session,
      }))
      .sort(bySession);
    await expect
      .poll(async () => (await framesSince(before)).sort(bySession), { message })
      .toEqual(expected);
    await expect
      .poll(
        async () =>
          ((await getComment(comment)).comment.deliveries ?? [])
            .map((sent) => ({ state: sent.state, target_session: sent.session_id }))
            .sort(bySession),
        { message: `${box} writing ${write}: how comment ${comment}'s deliveries settled` }
      )
      .toEqual(
        sessions.map((session) => ({ state: "sent", target_session: session })).sort(bySession)
      );
    expect(
      (await framesSince(before)).sort(bySession),
      `${message}, read again once its deliveries settled`
    ).toEqual(expected);
    held.add(`${box}/${write}`);
    return;
  }
  await expect.poll(() => framesSince(before), { message }).toEqual(one);
  const comment = commentOfFrame((await getSentMessages())[before]);
  const settled = async () =>
    ((await getComment(comment)).comment.deliveries ?? []).map((sent) => sent.state);
  await expect
    .poll(settled, {
      message: `${box} writing ${write}: how comment ${comment}'s delivery settled`,
    })
    .toEqual(["sent"]);
  expect(await framesSince(before), `${message}, read again once its delivery settled`).toEqual(
    one
  );
  held.add(`${box}/${write}`);
}

/** The copies of the answer carrying `body` that the fake listener read off the bus, for
 *  `session` alone when one is named: each `ask.answered` frame whose answer's text is that body,
 *  as the session it reached and whether its envelope names the event it carries. */
async function answerCopies(
  body: string,
  session?: string
): Promise<{ sameEvent: boolean; session: string }[]> {
  return (await getBusEvents(session))
    .filter(
      (event) =>
        event.type === "ask.answered" &&
        (event.payload?.answer as { text?: unknown } | null | undefined)?.text === body
    )
    .map((event) => ({
      sameEvent: event.envelopeEventId === `dispatch-${String(event.id)}`,
      session: event.session,
    }));
}

/** Whether `session`'s record of what people wrote to it (`listSessionAnswers`) holds the answer
 *  carrying `body`: the outbox's record of having published that answer on the session's own
 *  subject, written in the one statement that records its batch, once NATS acknowledged every
 *  publish of it (`recordBatch`, packages/envoy/internal/dispatch/outbox/publisher.go). */
async function answerRecordedFor(session: string, body: string): Promise<boolean> {
  return ((await listSessionAnswers(session)).items ?? []).some(
    (item) => item.kind === "answer" && item.text === body
  );
}

/** Sends a box's `BUS_WRITES` write with `send`, its own control, and holds what the list says of
 *  it (`delivers`) to the bus, as `expectSend` holds a comment to the listener's sends.
 *
 *  A write that delivers reaches the session picked in one copy, carrying `body`. The first poll
 *  waits for that copy; the session's record (`answerRecordedFor`) is then read until the outbox
 *  has recorded publishing it, and only then are the frames read once more, so a duplicate that
 *  lands after the first copy fails too.
 *
 *  A write the list says tells nobody it names is sent all the same, and held to that: the
 *  session picked gets no copy. That is read once the answer has reached the bus at all - a copy
 *  for some session, the asker's, which the world's ask follows - and the outbox has recorded the
 *  batch that copy went out in, so every copy of that batch was on the bus before the read. A list
 *  that says "tells nobody" of a write the server delivers to the party fails here, where a box
 *  that draws no party list would otherwise pass for one that tells nobody. */
async function expectBusSend(
  box: DispatchWritingBox,
  write: DispatchWriting,
  body: string,
  send: SendBox,
  delivers: boolean
): Promise<void> {
  const message = `${box} writing ${write}: the copies of its answer the bus carried`;
  await send();
  if (delivers) {
    const one = [{ sameEvent: true, session: SESSION.session_id }];
    await expect.poll(() => answerCopies(body, SESSION.session_id), { message }).toEqual(one);
    await expect
      .poll(() => answerRecordedFor(SESSION.session_id, body), {
        message: `${box} writing ${write}: the outbox's record of the copy ${SESSION.session_id} got`,
      })
      .toBe(true);
    expect(
      await answerCopies(body, SESSION.session_id),
      `${message} to ${SESSION.session_id}, read again once the outbox recorded it`
    ).toEqual(one);
  } else {
    await expect
      .poll(async () => (await answerCopies(body)).length, { message })
      .toBeGreaterThan(0);
    const [first] = await answerCopies(body);
    const reached = first?.session ?? "";
    await expect
      .poll(() => answerRecordedFor(reached, body), {
        message: `${box} writing ${write}: the outbox's record of the copy ${reached} got`,
      })
      .toBe(true);
    expectNoneOf(await answerCopies(body), {
      amongAtLeast: 1,
      are: (copy) => copy.session === SESSION.session_id,
      matched: `copies for ${SESSION.session_id}, the session picked in a box whose list says it tells nobody`,
      measured: `copies of the answer ${box} writing ${write} sent`,
    });
  }
  held.add(`${box}/${write}`);
}

/** What a box does with a picked party, which is its row's own `delivers`. A box that does not
 *  deliver lists nobody under the field. A box that delivers lists the party there, and its own
 *  send then reaches that party, plus any recipients the box adds to the comment. `expectSend`
 *  checks the listener's frames for those sessions, the whole body and the mode. The claim is
 *  driven rather than read, because a row that promises a delivery no reader of the write makes
 *  is exactly what misleads the writer: the suggestion Replacement box said a picked party was
 *  told while neither reader of a comment reads `suggestion.replace_with`. So a delivering row
 *  needs `send`, and a delivering row the list gains with a driver that hands none fails here
 *  rather than passing unsent. A delivering box's send may close it, so the box is left as the
 *  send leaves it, and its driver goes on from there. A row is held once its claim is checked
 *  (`heldRows`).
 *
 *  A write that goes by the bus (`BUS_WRITES`) is held to the bus whichever its list says, and
 *  needs `send` either way (`expectBusSend`): the copies of its answer are what say whether it
 *  told the party, where a party list drawn or left out says only what the box reads off the
 *  list. */
export async function expectDeliveryClaim(
  field: Locator,
  box: DispatchWritingBox,
  write: DispatchWriting,
  send?: SendBox,
  recipients?: CommentRecipients
): Promise<void> {
  const delivers = dispatchWritingBox(box, write).delivers;
  const sends = delivers ? send : null;
  if (sends === undefined) {
    throw new Error(`${box} writing ${write} delivers, and its driver passes no send to prove it`);
  }
  const bus = BUS_WRITES.includes(write);
  if (bus && send === undefined) {
    throw new Error(
      `${box} writing ${write} goes by the bus, and its driver passes no send to hold it there`
    );
  }
  // The steps before every send below: `DELIVERED_WORDS` typed after the mention the pick wrote,
  // and the whole body the box then holds, which is what the send is read against.
  const typeDeliveredWords = async (): Promise<string> => {
    await field.press("End");
    await field.pressSequentially(DELIVERED_WORDS);
    const body = `${SESSION_MENTION}${DELIVERED_WORDS}`;
    await expect(field).toHaveValue(body);
    return body;
  };
  // Sends `body` with `sender` and holds it where its write goes: to the bus for a `BUS_WRITES`
  // write, against what its list says (`delivers`), else to the listener's sends.
  const sendAndHold = (body: string, sender: SendBox): Promise<void> =>
    bus
      ? expectBusSend(box, write, body, sender, delivers)
      : expectSend(box, write, body, sender, recipients);
  const page = field.page();
  await keyboardOnly(field);
  await field.fill("");
  await field.pressSequentially(`@${QUERY}`);
  const list = refPicker(page);
  await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]);
  await field.press("Enter");
  // A box held to words of its own lists who its write is delivered to under its own name for
  // the list, and each party by its name, never its address.
  const own = OWN_WORDS[box];
  if (own !== undefined) {
    const named = page.getByRole("list", { name: own.targets });
    if (sends === null) {
      await expect(named).toHaveCount(0);
      if (bus && send !== undefined) {
        await sendAndHold(await typeDeliveredWords(), send);
        return;
      }
      await field.fill("");
      held.add(`${box}/${write}`);
      return;
    }
    await expect(named).toHaveText(SESSION.title);
    await sendAndHold(await typeDeliveredWords(), sends);
    return;
  }
  const targets = page.getByRole("list", { name: "Mention targets" });
  if (sends === null) {
    await expect(targets).toHaveCount(0);
    if (bus && send !== undefined) {
      await sendAndHold(await typeDeliveredWords(), send);
      return;
    }
    await field.fill("");
    held.add(`${box}/${write}`);
    return;
  }
  await expect(targets).toHaveText(`session:${SESSION.session_id}`);
  await sendAndHold(await typeDeliveredWords(), sends);
}

/** Everything the box itself is held to: the three doors, their rows and order, the words of the
 *  state with no rows, and the pick at the caret. */
export async function walkBox(field: Locator, world: BoxWorld): Promise<void> {
  await expectDoors(field);
  await expectCaretPick(field, world);
}
